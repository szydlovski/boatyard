package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"boatyard/internal/secret"
	"boatyard/internal/spec"
)

// Apps files (boatyard apply) describe named groups of services, which can
// be in any project. Which file and app a service belongs to is kept here,
// with what the file said about it when it was last applied. Every preview
// of a file gets a number; applying one is recorded on it.
const appsSchema = `
CREATE TABLE IF NOT EXISTS managed_services (
  service_id TEXT PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
  file TEXT NOT NULL, app TEXT NOT NULL, sealed TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS managed_services_file ON managed_services(file);
CREATE TABLE IF NOT EXISTS app_runs (
  number INTEGER PRIMARY KEY AUTOINCREMENT, file TEXT NOT NULL, hash TEXT NOT NULL,
  sealed TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
  actor TEXT NOT NULL, sha TEXT NOT NULL DEFAULT '', dirty INTEGER NOT NULL DEFAULT 0, url TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, applied_by TEXT NOT NULL DEFAULT '', applied_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS app_runs_file ON app_runs(file, number);
`

// Managed says which apps file manages a service, and as part of which app.
type Managed struct {
	File string `json:"file"`
	App  string `json:"app"`
}

// Declared is a managed service with what the file said about it when it
// was last applied.
type Declared struct {
	ServiceID string
	Managed
	Said json.RawMessage
}

// Declarations lists the services an apps file manages.
func (s *Store) Declarations(ctx context.Context, file string) ([]Declared, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT service_id,file,app,sealed FROM managed_services WHERE file=? ORDER BY app,service_id`, file)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Declared
	for rows.Next() {
		d, err := s.scanDeclared(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Declaration is what an apps file says about one service, or ErrNotFound.
func (s *Store) Declaration(ctx context.Context, serviceID string) (Declared, error) {
	d, err := s.scanDeclared(s.db.QueryRowContext(ctx, `SELECT service_id,file,app,sealed FROM managed_services WHERE service_id=?`, serviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) scanDeclared(r interface{ Scan(...any) error }) (Declared, error) {
	var d Declared
	var sealed string
	if err := r.Scan(&d.ServiceID, &d.File, &d.App, &sealed); err != nil {
		return d, err
	}
	raw, err := s.box.Unseal(sealed)
	d.Said = raw
	return d, err
}

// AppEnv is one environment an apps file has services in. It is created,
// with its project, when it is missing.
type AppEnv struct {
	Project, Environment string
	// Inputs are the shared variables the file declares, with their
	// descriptions. Generate makes the values of one that has none yet; it
	// may return more than one name.
	Inputs   map[string]string
	Generate map[string]func() (map[string]string, error)
}

// AppService is what an apply saves about one service.
type AppService struct {
	ServiceID            string // "" creates it
	Project, Environment string
	Name                 string // a new name renames it
	Revision             int    // the one it was planned on
	Spec                 *spec.Service
	Changed              bool // Spec is another than the saved one
	App                  string
	Said                 json.RawMessage
}

// AppsChange is one apply of an apps file.
type AppsChange struct {
	File, Actor string
	Envs        []AppEnv
	Services    []AppService
	Release     []string // services the file no longer names: they stay, unmanaged
}

// SaveApps saves an apply as a whole or not at all, and returns the
// services in the order given. A service that changed since it was planned
// is ErrStale.
func (s *Store) SaveApps(ctx context.Context, c AppsChange) ([]Service, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	envs := map[string]string{}
	for _, e := range c.Envs {
		id, err := s.appEnv(ctx, tx, e, c.Actor)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", e.Project, e.Environment, err)
		}
		envs[e.Project+"."+e.Environment] = id
	}
	ts := now()
	for _, id := range c.Release {
		res, err := tx.ExecContext(ctx, `DELETE FROM managed_services WHERE service_id=? AND file=?`, id, c.File)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("%w: a service to let go is gone", ErrStale)
		}
	}
	// Two services may trade names: first out of the way, then to the new one.
	var renamed []AppService
	for _, v := range c.Services {
		if v.ServiceID == "" {
			continue
		}
		var name, file string
		var rev int
		err := tx.QueryRowContext(ctx, `SELECT s.name,s.revision,COALESCE(m.file,'') FROM services s LEFT JOIN managed_services m ON m.service_id=s.id WHERE s.id=?`, v.ServiceID).Scan(&name, &rev, &file)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s was deleted", ErrStale, v.Name)
		}
		if err != nil {
			return nil, err
		}
		if rev != v.Revision || file != "" && file != c.File {
			return nil, fmt.Errorf("%w: %s was changed", ErrStale, v.Name)
		}
		if name == v.Name {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET name=? WHERE id=?`, "renaming "+v.ServiceID, v.ServiceID); err != nil {
			return nil, err
		}
		renamed = append(renamed, v)
	}
	for _, v := range renamed {
		if _, err := tx.ExecContext(ctx, `UPDATE services SET name=?, updated_at=? WHERE id=?`, v.Name, ts, v.ServiceID); err != nil {
			if isUnique(err) {
				return nil, fmt.Errorf("%w: %s exists by now", ErrStale, v.Name)
			}
			return nil, err
		}
	}
	ids := make([]string, len(c.Services))
	for i, v := range c.Services {
		id := v.ServiceID
		switch {
		case id == "":
			id = NewID("svc")
			env, ok := envs[v.Project+"."+v.Environment]
			if !ok {
				return nil, fmt.Errorf("%s: no environment %s.%s", v.Name, v.Project, v.Environment)
			}
			if err := s.insertService(ctx, tx, id, env, v.Name, c.Actor, v.Spec); err != nil {
				if errors.Is(err, ErrConflict) {
					return nil, fmt.Errorf("%w: %s exists by now", ErrStale, v.Name)
				}
				return nil, err
			}
		case v.Changed:
			if err := s.putSpec(tx, id, v.Revision+1, c.Actor, v.Spec); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE services SET revision=?, updated_at=? WHERE id=?`, v.Revision+1, ts, id); err != nil {
				return nil, err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO managed_services(service_id,file,app,sealed,updated_at) VALUES(?,?,?,?,?)
			ON CONFLICT(service_id) DO UPDATE SET file=excluded.file, app=excluded.app, sealed=excluded.sealed, updated_at=excluded.updated_at`,
			id, c.File, v.App, s.box.Seal(v.Said), ts); err != nil {
			return nil, err
		}
		ids[i] = id
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := make([]Service, len(ids))
	for i, id := range ids {
		if out[i], err = s.Service(ctx, id); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// appEnv finds or makes an environment, and declares its inputs.
func (s *Store) appEnv(ctx context.Context, tx *sql.Tx, e AppEnv, actor string) (string, error) {
	var project, env string
	err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE name=?`, e.Project).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		project = NewID("prj")
		_, err = tx.ExecContext(ctx, `INSERT INTO projects(id,name,created_at) VALUES(?,?,?)`, project, e.Project, now())
		if err == nil && e.Environment != "production" { // every project has one
			_, err = tx.ExecContext(ctx, `INSERT INTO environments(id,project_id,name,created_at) VALUES(?,?,'production',?)`, NewID("env"), project, now())
		}
	}
	if err != nil {
		return "", err
	}
	err = tx.QueryRowContext(ctx, `SELECT id FROM environments WHERE project_id=? AND name=?`, project, e.Environment).Scan(&env)
	if errors.Is(err, sql.ErrNoRows) {
		env = NewID("env")
		_, err = tx.ExecContext(ctx, `INSERT INTO environments(id,project_id,name,created_at) VALUES(?,?,?,?)`, env, project, e.Environment, now())
	}
	if err != nil {
		return "", err
	}
	for _, name := range slices.Sorted(maps.Keys(e.Inputs)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO var_inputs(project_id,name,description,actor,created_at) VALUES(?,?,?,?,?)
			ON CONFLICT(project_id,name) DO UPDATE SET description=excluded.description`, project, name, e.Inputs[name], actor, now()); err != nil {
			return "", err
		}
	}
	if len(e.Generate) == 0 {
		return env, nil
	}
	rev, sealed, vars := 0, "", map[string]string{}
	err = tx.QueryRowContext(ctx, `SELECT revision,sealed FROM env_vars WHERE env_id=? ORDER BY revision DESC LIMIT 1`, env).Scan(&rev, &sealed)
	if err == nil {
		err = s.openVars(sealed, &vars)
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err != nil {
		return "", err
	}
	made := false
	for _, name := range slices.Sorted(maps.Keys(e.Generate)) {
		if _, ok := vars[name]; ok {
			continue
		}
		vals, err := e.Generate[name]()
		if err != nil {
			return "", err
		}
		maps.Copy(vars, vals)
		made = true
	}
	if !made {
		return env, nil
	}
	raw, _ := json.Marshal(vars)
	_, err = tx.ExecContext(ctx, `INSERT INTO env_vars(env_id,revision,sealed,actor,created_at) VALUES(?,?,?,?,?)`, env, rev+1, s.box.Seal(raw), actor, now())
	return env, err
}

// insertService adds a service with its first revision.
func (s *Store) insertService(ctx context.Context, tx *sql.Tx, id, envID, name, actor string, sp *spec.Service) error {
	if sp.IsShared() {
		// A shared database's name and login are unique on the shared
		// server, whatever the spec was copied from.
		cp := *sp
		db := *sp.Database
		db.Database = spec.SharedName(name, id)
		db.User = db.Database
		cp.Database = &db
		sp = &cp
	}
	if sp.IsSharedBucket() {
		// So are a shared bucket's name and key.
		cp, b := *sp, *sp.Bucket
		b.Name = spec.SharedBucketName(name, id)
		b.AccessKey, b.SecretKey = "GK"+secret.Hex(12), secret.Hex(32)
		cp.Bucket, sp = &b, &cp
	}
	ts := now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO services(id,env_id,name,kind,created_at,updated_at) VALUES(?,?,?,?,?,?)`,
		id, envID, name, sp.Kind, ts, ts); err != nil {
		if isUnique(err) {
			return ErrConflict
		}
		return err
	}
	return s.putSpec(tx, id, 1, actor, sp)
}

// ---- numbered previews ----

// States of an AppRun.
const (
	RunPreview   = "preview"   // not applied
	RunDeploying = "deploying" // saved, and its deploys run
	RunDone      = "done"
	RunFailed    = "failed" // saved, but not everything could be deployed
)

// AppRun is a preview of an apps file, and what applying it did.
type AppRun struct {
	Number int    `json:"number"`
	File   string `json:"file"`
	State  string `json:"state"`
	Actor  string `json:"actor"`
	// SHA is the commit the file was read at; Dirty: it had changes that
	// weren't committed.
	SHA        string `json:"sha,omitempty"`
	Dirty      bool   `json:"dirty,omitempty"`
	URL        string `json:"url,omitempty"` // the CI run that made it
	CreatedAt  string `json:"createdAt"`
	AppliedBy  string `json:"appliedBy,omitempty"`
	AppliedAt  string `json:"appliedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
	// Result is what the apply did, per service.
	Result json.RawMessage `json:"result,omitempty"`
	Hash   string          `json:"-"`
	// Content is what was previewed: the file and the plan.
	Content []byte `json:"-"`
}

const runCols = `number,file,hash,result,state,actor,sha,dirty,url,created_at,applied_by,applied_at,finished_at`

func scanRun(r interface{ Scan(...any) error }, more ...any) (AppRun, error) {
	var v AppRun
	var result string
	err := r.Scan(append([]any{&v.Number, &v.File, &v.Hash, &result, &v.State, &v.Actor, &v.SHA, &v.Dirty, &v.URL, &v.CreatedAt, &v.AppliedBy, &v.AppliedAt, &v.FinishedAt}, more...)...)
	if result != "" {
		v.Result = json.RawMessage(result)
	}
	return v, err
}

// Previews that nobody applied are kept for a week, and at most this many
// of them.
const (
	keepPreviews    = 500
	keepPreviewsFor = 7 * 24 * time.Hour
)

// AddAppRun saves a preview and gives it its number.
func (s *Store) AddAppRun(ctx context.Context, v AppRun) (AppRun, error) {
	v.CreatedAt, v.State = now(), RunPreview
	res, err := s.db.ExecContext(ctx, `INSERT INTO app_runs(file,hash,sealed,state,actor,sha,dirty,url,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		v.File, v.Hash, s.box.Seal(v.Content), v.State, v.Actor, v.SHA, v.Dirty, v.URL, v.CreatedAt)
	if err != nil {
		return v, err
	}
	n, err := res.LastInsertId()
	if err != nil {
		return v, err
	}
	v.Number = int(n)
	_, err = s.db.ExecContext(ctx, `DELETE FROM app_runs WHERE state=? AND number<>? AND (created_at<? OR number NOT IN (SELECT number FROM app_runs WHERE state=? ORDER BY number DESC LIMIT ?))`,
		RunPreview, v.Number, time.Now().Add(-keepPreviewsFor).UTC().Format(time.RFC3339Nano), RunPreview, keepPreviews)
	return v, err
}

// AppRun is one preview with its content.
func (s *Store) AppRun(ctx context.Context, number int) (AppRun, error) {
	var sealed string
	v, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+`,sealed FROM app_runs WHERE number=?`, number), &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	v.Content, err = s.box.Unseal(sealed)
	return v, err
}

// AppRuns lists runs, newest first, without their content: of one file
// (or "" for all), and only the applied ones if asked.
func (s *Store) AppRuns(ctx context.Context, file string, applied bool, limit int) ([]AppRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM app_runs WHERE (?='' OR file=?) AND (NOT ? OR state<>?) ORDER BY CASE WHEN applied_at='' THEN created_at ELSE applied_at END DESC LIMIT ?`,
		file, file, applied, RunPreview, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppRun{}
	for rows.Next() {
		v, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SetAppRun saves how far applying a run is.
func (s *Store) SetAppRun(ctx context.Context, v AppRun) error {
	_, err := s.db.ExecContext(ctx, `UPDATE app_runs SET state=?,result=?,applied_by=?,applied_at=?,finished_at=? WHERE number=?`,
		v.State, string(v.Result), v.AppliedBy, v.AppliedAt, v.FinishedAt, v.Number)
	return err
}

// AppFiles are the apps files that manage something or were applied.
func (s *Store) AppFiles(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT file FROM managed_services UNION SELECT file FROM app_runs WHERE state<>? ORDER BY 1`, RunPreview)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
