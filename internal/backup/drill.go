package backup

import (
	"boatyard/internal/sqlitefile"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"boatyard/internal/engine"
	"boatyard/internal/load"
	"boatyard/internal/s3"
	"boatyard/internal/secret"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// Restore drills: a backup is only as good as its last restore. A drill
// takes the newest of every backed-up file (Boatyard's own data and each
// service's databases and volumes), decrypts it and restores it somewhere
// harmless:
//
//   - Boatyard's data: unpacked to a temporary folder; the database must
//     pass SQLite's integrity check and every stored secret must open with
//     the restored master key.
//   - Database dumps: loaded into a throwaway server of the same engine and
//     version, with no network; tables and rows are counted.
//   - Volume archives: unpacked in a throwaway container; files counted.
//
// It reads the file on this server when its checksum still matches, and
// downloads it otherwise. The copies in storage locations, which matter when
// this server is gone, are then checked against that: all of them must be
// there in the right size, and from each location one file a week, taking
// turns, is downloaded and must match its checksum.
//
// Drills run weekly (DrillConfig) and on demand. A failed drill alerts,
// and automatic updates wait until the last drill passed.

// DrillConfig says when drills run.
type DrillConfig struct {
	Enabled bool `json:"enabled"`
	Weekday int  `json:"weekday"` // 0 = Sunday
	Hour    int  `json:"hour"`    // local hour
}

// DefaultDrillConfig drills every Sunday at 05:00, after the night's
// backups.
func DefaultDrillConfig() DrillConfig { return DrillConfig{Enabled: true, Weekday: 0, Hour: 5} }

const (
	drillConfigKey = "backup.drill.config"
	drillRunsKey   = "backup.drill.runs"
	maxDrills      = 30
	// DrillValidFor is how long a passed drill counts (the update gate).
	DrillValidFor = 8 * 24 * time.Hour
)

// Check is one file a drill restored.
type Check struct {
	Kind    string  `json:"kind"`   // data, postgres, mysql, mariadb, mongo, volume
	Backup  string  `json:"backup"` // system/<run> or apps/<run>
	File    string  `json:"file"`
	Service string  `json:"service,omitempty"`
	Source  string  `json:"source,omitempty"` // which copy was restored: "local", or a type of storage location
	From    string  `json:"from,omitempty"`   // that location's name
	State   string  `json:"state"`            // passed, failed, skipped
	Result  string  `json:"result,omitempty"` // "12 tables, about 3,400 rows"
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error,omitempty"`
	// BackedUpAt is when the restored copy was made.
	BackedUpAt time.Time `json:"backedUpAt"`
	noMemory   bool      // the server had too little for it
	noRoom     bool      // the same, or too little disk
}

// CopyCheck is what a drill found in one storage location.
type CopyCheck struct {
	Storage string `json:"storage"`
	Name    string `json:"name"`
	// State: passed, failed (copies are missing or damaged), or unreachable,
	// which is not a failed drill: backups raise their own alert for that.
	State string `json:"state"`
	Files int    `json:"files"` // how many copies should be there
	// Missing are copies that are gone or damaged (at most ten are named).
	Missing []string `json:"missing,omitempty"`
	Sample  string   `json:"sample,omitempty"` // the file that was downloaded
	Error   string   `json:"error,omitempty"`
}

// Drill is one restore drill.
type Drill struct {
	ID         string    `json:"id"`
	Trigger    string    `json:"trigger"`
	State      string    `json:"state"` // running, passed, failed
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Checks     []Check   `json:"checks"`
	// Untried counts the files that this server hadn't the disk or the memory
	// for. The drill proves nothing about them.
	Untried int `json:"untried,omitempty"`
	// Copies are the checks of the storage locations.
	Copies []CopyCheck `json:"copies,omitempty"`
	Error  string      `json:"error,omitempty"`
}

// DrillEngine restores into throwaway containers (the engine).
type DrillEngine interface {
	DrillDatabase(ctx context.Context, d *spec.DB, r io.Reader, log io.Writer) (engine.DrillResult, error)
	DrillVolume(ctx context.Context, r io.Reader) (engine.DrillResult, error)
}

func (m *Manager) DrillConfig(ctx context.Context) (DrillConfig, error) {
	c := DefaultDrillConfig()
	_, err := m.load(ctx, drillConfigKey, &c)
	if c.Weekday < 0 || c.Weekday > 6 {
		c.Weekday = 0
	}
	if c.Hour < 0 || c.Hour > 23 {
		c.Hour = 5
	}
	return c, err
}

func (m *Manager) SetDrillConfig(ctx context.Context, c DrillConfig) (DrillConfig, error) {
	if c.Weekday < 0 || c.Weekday > 6 || c.Hour < 0 || c.Hour > 23 {
		return c, errors.New("weekday must be 0–6 (Sunday first) and hour 0–23")
	}
	return c, m.save(ctx, drillConfigKey, c)
}

// Drills is the drill history, newest first.
func (m *Manager) Drills(ctx context.Context) ([]Drill, error) {
	out := []Drill{}
	_, err := m.load(ctx, drillRunsKey, &out)
	return out, err
}

func (m *Manager) saveDrill(ctx context.Context, d Drill) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, _ := m.Drills(ctx)
	out := []Drill{d}
	for _, o := range old {
		if o.ID != d.ID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > maxDrills {
		out = out[:maxDrills]
	}
	b, err := json.Marshal(out)
	if err == nil {
		err = m.st.KeepSetting(ctx, drillRunsKey, b)
	}
	if err != nil {
		m.log.Error("save drill history", "err", err)
	}
}

// Drilling is the id of the drill in progress, if any.
func (m *Manager) Drilling() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drilling
}

// ErrDrillBusy means a drill is already running.
var ErrDrillBusy = errors.New("a restore drill is already running")

func (m *Manager) beginDrill(trigger string) (Drill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drilling != "" {
		return Drill{}, ErrDrillBusy
	}
	id := time.Now().UTC().Format("20060102-150405.000")
	m.drilling = id
	return Drill{ID: id, Trigger: trigger, State: "running", StartedAt: time.Now().UTC(), Checks: []Check{}}, nil
}

func (m *Manager) drillEnded() {
	m.mu.Lock()
	m.drilling, m.endDrill = "", nil
	m.mu.Unlock()
}

// StartDrill begins a drill in the background.
func (m *Manager) StartDrill(trigger string) (Drill, error) {
	d, err := m.beginDrill(trigger)
	if err != nil {
		return d, err
	}
	m.saveDrill(context.Background(), d)
	go func() {
		d := m.drill(context.Background(), d)
		m.drillEnded()
		if m.OnDrill != nil {
			m.OnDrill(d)
		}
	}()
	return d, nil
}

// RunDrill runs a drill and waits for it (the CLI, tests).
func (m *Manager) RunDrill(ctx context.Context, trigger string) (Drill, error) {
	d, err := m.beginDrill(trigger)
	if err != nil {
		return d, err
	}
	defer m.drillEnded()
	d = m.drill(ctx, d)
	if d.State != "passed" {
		return d, errors.New(d.Error)
	}
	return d, nil
}

// DrillGate answers "may Boatyard update itself now?": the last finished
// drill passed less than DrillValidFor ago. ok is also true while drills
// have nothing to check (no backups yet), so a new server still updates.
func (m *Manager) DrillGate(ctx context.Context) (ok bool, why string) {
	drills, err := m.Drills(ctx)
	if err != nil {
		return false, "drill history unreadable: " + err.Error()
	}
	for _, d := range drills {
		switch d.State {
		case "running", "stopped":
			continue
		case "passed":
			if age := time.Since(d.FinishedAt); age > DrillValidFor {
				return false, fmt.Sprintf("the last restore drill passed %d days ago; run one first", int(age.Hours()/24))
			}
			return true, ""
		case "empty":
			return true, ""
		default:
			return false, "the last restore drill failed: " + d.Error
		}
	}
	return false, "no restore drill has run yet"
}

// endCutOffDrills closes the drills that a restart ended: nothing else would,
// and they would show as running for ever.
func (m *Manager) endCutOffDrills(ctx context.Context) {
	drills, _ := m.Drills(ctx)
	for _, d := range drills {
		if d.State == "running" {
			d.State, d.Error, d.FinishedAt = "stopped", "Boatyard or the server was restarted while it ran", time.Now().UTC()
			m.saveDrill(ctx, d)
		}
	}
}

// ErrNoDrill means that no drill is running.
var ErrNoDrill = errors.New("no restore drill is running")

// StopDrill ends the drill in progress. What it has restored so far stays in
// the history; it counts neither as passed nor as failed.
func (m *Manager) StopDrill() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.endDrill == nil {
		return ErrNoDrill
	}
	m.endDrill()
	return nil
}

// EndDrill stops the drill in progress because Boatyard goes down, and waits
// up to patience for its container and its docker command to be gone: what
// is left of them would go on without anyone looking after it.
func (m *Manager) EndDrill(patience time.Duration) {
	if m.StopDrill() != nil {
		return
	}
	for end := time.Now().Add(patience); m.Drilling() != "" && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
}

// drillTarget is one file to restore.
type drillTarget struct {
	kind Kind
	run  Run
	item Item
}

// drillsCover is how old a backup may be to still be drilled. Older ones
// belong to services that are gone or no longer backed up.
const drillsCover = 35 * 24 * time.Hour

// targets picks the newest good copy of everything that is backed up, if it
// is still somewhere. gone says why, when copies were made and none is left.
func (m *Manager) targets(ctx context.Context) (out []drillTarget, gone string, err error) {
	for _, k := range []Kind{System, Apps} {
		runs, err := m.RunsBefore(ctx, k, "", 0)
		if err != nil {
			return nil, "", err
		}
		seen := map[string]bool{}
		for i, r := range runs {
			if r.State == "running" || r.Safety || k == Apps && i > 0 && time.Since(r.StartedAt) > drillsCover {
				continue
			}
			for _, it := range r.Items {
				if !it.good() || seen[it.series()] {
					continue
				}
				if !it.Local && !it.stored() {
					if len(it.Copies) > 0 && gone == "" {
						gone = fmt.Sprintf("no backup can be restored: %s/%s in %s: %s", r.ID, it.Name, it.Copies[0].Name, it.Copies[0].Error)
					}
					continue
				}
				seen[it.series()] = true
				out = append(out, drillTarget{k, r, it})
			}
		}
	}
	return out, gone, nil
}

func (m *Manager) drill(ctx context.Context, d Drill) Drill {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	m.mu.Lock()
	m.endDrill = stop
	m.mu.Unlock()
	// A day: it stands still whenever anything else heavy runs.
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	quiet := m.Line.Quiet()
	defer quiet.Done()
	ctx = load.WithQuiet(ctx, quiet)
	if quiet.Wait(ctx) != nil {
		return m.finishDrill(ctx, d, ctx.Err())
	}
	// First, since what was gone may be back, and is then restored below.
	d.Copies = m.checkCopies(ctx)
	targets, gone, err := m.targets(ctx)
	if err != nil {
		return m.finishDrill(ctx, d, err)
	}
	if len(targets) == 0 && gone != "" {
		return m.finishDrill(ctx, d, errors.New(gone))
	}
	if len(targets) == 0 {
		d.State, d.FinishedAt = "empty", time.Now().UTC()
		d.Error = "nothing to restore yet: no backup has finished"
		m.saveDrill(context.WithoutCancel(ctx), d)
		return d
	}
	m.log.Info("restore drill started", "drill", d.ID, "files", len(targets))
	var failed []string
	for _, t := range targets {
		if quiet.Wait(ctx) != nil {
			return m.finishDrill(ctx, d, ctx.Err())
		}
		c := m.drillOne(ctx, t)
		if c.noMemory && quiet.Paused() && quiet.Wait(ctx) == nil {
			// It gave way to a build. Once more, now that it's alone.
			c = m.drillOne(ctx, t)
		}
		if ctx.Err() != nil { // cut off, which says nothing about the file
			return m.finishDrill(ctx, d, ctx.Err())
		}
		d.Checks = append(d.Checks, c)
		m.saveDrill(ctx, d)
		if c.noRoom {
			d.Untried++
		}
		if c.State == "failed" {
			failed = append(failed, c.File+": "+c.Error)
		}
	}
	for _, c := range d.Copies {
		if c.State == "failed" {
			failed = append(failed, c.Name+": "+c.Error)
		}
	}
	if len(failed) > 0 {
		return m.finishDrill(ctx, d, errors.New(strings.Join(failed, "; ")))
	}
	return m.finishDrill(ctx, d, nil)
}

func (m *Manager) finishDrill(ctx context.Context, d Drill, err error) Drill {
	d.FinishedAt = time.Now().UTC()
	if errors.Is(err, context.Canceled) {
		d.State, d.Error = "stopped", "stopped before it was done"
		m.log.Info("restore drill stopped", "drill", d.ID, "files", len(d.Checks))
	} else if err != nil {
		d.State, d.Error = "failed", m.explain(err.Error())
		m.log.Error("restore drill failed", "drill", d.ID, "err", err)
	} else {
		d.State = "passed"
		m.log.Info("restore drill passed", "drill", d.ID, "files", len(d.Checks))
	}
	m.saveDrill(context.WithoutCancel(ctx), d)
	return d
}

// drillMemoryPatience is how long a drill waits for memory for one file.
var drillMemoryPatience = 10 * time.Minute

// drillRoom fails when the server hasn't the disk or the memory to try a
// backup. Nothing has been read or started by then.
func (m *Manager) drillRoom(ctx context.Context, it Item) error {
	size := it.Unpacked
	if size == 0 {
		size = it.Size * 5 // compressed, as a rule to about a fifth
	}
	db := false
	switch it.Kind {
	case "bucket": // only read
		return nil
	case "data", "sqlite":
		if free, ok := freeSpace(m.tmpDir()); ok && free < uint64(size)+safetyRoom {
			return fmt.Errorf("%w: it needs about %s, and %s are free", engine.ErrDrillDisk, human(uint64(size)+safetyRoom), human(free))
		}
		return nil
	case "volume":
	default:
		db = true
	}
	if e, ok := m.eng.(interface {
		DrillRoom(ctx context.Context, n int64, db bool) error
	}); ok {
		if err := e.DrillRoom(ctx, size, db); err != nil {
			return err
		}
	}
	if !db {
		return nil
	}
	for end := time.Now().Add(drillMemoryPatience); ; {
		need, free := m.memory()
		if free == 0 || free >= need {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("%w: it needs about %s, and %s are free", engine.ErrDrillMemory, human(need), human(free))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(5*time.Second, drillMemoryPatience)):
		}
	}
}

func (m *Manager) drillOne(ctx context.Context, t drillTarget) (c Check) {
	c = Check{Kind: t.item.Kind, Backup: string(t.kind) + "/" + t.run.ID, File: t.item.Name, Service: t.item.Service,
		BackedUpAt: t.run.StartedAt}
	start := time.Now()
	defer func() {
		c.Seconds = time.Since(start).Round(100 * time.Millisecond).Seconds()
		if c.Error != "" && c.State == "" {
			c.State = "failed"
		}
		if c.State == "" {
			c.State = "passed"
		}
	}()
	if err := m.drillRoom(ctx, t.item); err != nil {
		c.State, c.Error, c.noRoom = "skipped", err.Error(), true
		return c
	}
	var rc io.ReadCloser
	if t.item.Kind == "data" || t.item.Kind == "sqlite" || t.item.Kind == "volume" || t.item.Kind == "bucket" {
		r, src, err := m.openFor(ctx, t)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		rc, c.Source, c.From = patient(ctx, r), src.Kind, src.Name
	} else {
		// A database's drill server can take a minute to start, and a
		// download left that long unread may be cut off: open it once the
		// server reads.
		lz := &lazyFile{open: func() (io.ReadCloser, Source, error) { return m.openFor(ctx, t) }}
		defer func() { c.Source, c.From = lz.src.Kind, lz.src.Name }()
		rc = patient(ctx, lz)
	}
	defer rc.Close()
	de, ok := m.eng.(DrillEngine)
	switch {
	case t.item.Kind == "data":
		in, err := m.drillData(ctx, rc)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = fmt.Sprintf("%d projects, %d services, %d secrets opened", in.Projects, in.Services, in.Secrets)
	case t.item.Kind == "sqlite":
		in, err := sqlitefile.Check(ctx, rc, m.tmpDir())
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = engine.DrillResult{Tables: in.Tables, Rows: in.Rows}.Summary("sqlite")
	case t.item.Kind == "bucket":
		n, err := s3.Check(rc)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = engine.DrillResult{Files: n.Files, Bytes: n.Bytes}.Summary("volume")
	case !ok:
		c.State, c.Error = "skipped", "this engine can't run drills"
	case t.item.Kind == "volume":
		res, err := de.DrillVolume(ctx, rc)
		if errors.Is(err, engine.ErrDrillDisk) {
			c.State, c.noRoom = "skipped", true
		}
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = res.Summary("volume")
	default:
		db, err := m.drillDB(ctx, t.item)
		if err != nil {
			c.State, c.Error = "skipped", err.Error()
			return c
		}
		var log strings.Builder
		res, err := de.DrillDatabase(ctx, db, rc, &limitedWriter{w: &log, n: 8 << 10})
		if err != nil {
			if errors.Is(err, engine.ErrDrillMemory) {
				c.State, c.noMemory, c.noRoom = "skipped", true, true
			}
			if errors.Is(err, engine.ErrDrillDisk) {
				c.State, c.noRoom = "skipped", true
			}
			c.Error = err.Error()
			return c
		}
		c.Result = res.Summary(db.Engine)
	}
	return c
}

// patientReader reads only while its drill may go on, so that what reads
// from it stands still too.
type patientReader struct {
	io.ReadCloser
	ctx context.Context
}

func patient(ctx context.Context, rc io.ReadCloser) io.ReadCloser { return patientReader{rc, ctx} }

func (r patientReader) Read(p []byte) (int, error) {
	if err := load.QuietOf(r.ctx).Wait(r.ctx); err != nil {
		return 0, err
	}
	return r.ReadCloser.Read(p)
}

// drillDB finds the engine and version a dump came from: the service's
// deployed database, or the compose service it was adopted from.
func (m *Manager) drillDB(ctx context.Context, it Item) (*spec.DB, error) {
	s, err := m.st.Service(ctx, it.ServiceID)
	if err != nil {
		return nil, fmt.Errorf("the service is gone, so its database version is unknown")
	}
	if s.DeployedRevision > 0 {
		if sp, err := m.st.Spec(ctx, s.ID, s.DeployedRevision); err == nil {
			s.Spec = sp
		}
	}
	if s.Spec == nil {
		return nil, fmt.Errorf("the service isn't deployed")
	}
	if part, _, ok := strings.Cut(it.Database, "/"); ok && s.Spec.Kind == spec.KindCompose {
		_, d, err := m.eng.ComposeDatabase(ctx, s, part)
		if err != nil {
			return nil, err
		}
		if d == nil || d.Version == "" {
			return nil, fmt.Errorf("the compose database's version is unknown")
		}
		return d, nil
	}
	if s.Spec.Database == nil {
		return nil, fmt.Errorf("the service has no database settings")
	}
	return s.Spec.Database, nil
}

// openFor opens a file for a drill. A damaged file on this server fails the
// drill even when another copy could stand in: someone must know.
func (m *Manager) openFor(ctx context.Context, t drillTarget) (io.ReadCloser, Source, error) {
	from := ""
	if t.item.Local {
		err := m.checkFile(filepath.Join(m.runDir(t.kind, t.run.ID), t.item.Name), t.item.SHA256)
		switch {
		case err == nil:
			from = fromLocal
		case !errors.Is(err, os.ErrNotExist): // it may have left for a storage location meanwhile
			return nil, Source{Kind: fromLocal}, fmt.Errorf("the copy on this server: %w", err)
		}
	}
	rc, src, err := m.OpenFrom(ctx, t.kind, t.run.ID, t.item.Name, from)
	return rc, src, err
}

type readCloser struct {
	io.Reader
	io.Closer
}

// drillData unpacks Boatyard's data archive to a temporary folder and
// inspects the database with the restored master key.
func (m *Manager) drillData(ctx context.Context, r io.Reader) (store.Inspection, error) {
	dir, err := os.MkdirTemp(m.tmpDir(), snapPrefix)
	if err != nil {
		return store.Inspection{}, err
	}
	defer os.RemoveAll(dir)
	if err := RestoreDataArchive(r, dir, false, nil); err != nil {
		return store.Inspection{}, err
	}
	keyPath := filepath.Join(dir, "master.key")
	if _, err := os.Stat(keyPath); err != nil {
		return store.Inspection{}, errors.New("the archive has no master.key, so no secret could be read")
	}
	box, err := secret.Open(keyPath)
	if err != nil {
		return store.Inspection{}, err
	}
	return store.InspectFile(ctx, filepath.Join(dir, dbName), box)
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(l.n, len(p))
		l.n -= k
		_, _ = l.w.Write(p[:k])
	}
	return len(p), nil
}

// drillDue: the configured weekday and hour, and no scheduled drill yet
// today.
func (m *Manager) drillDue(ctx context.Context, now time.Time) bool {
	cfg, err := m.DrillConfig(ctx)
	if err != nil || !cfg.Enabled || int(now.Weekday()) != cfg.Weekday || now.Hour() != cfg.Hour {
		return false
	}
	drills, err := m.Drills(ctx)
	if err != nil {
		return false
	}
	for _, d := range drills {
		if d.Trigger == "schedule" && sameDay(now, d.StartedAt) {
			return false
		}
	}
	return true
}

func (m *Manager) save(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return m.st.SetSetting(ctx, key, b)
}

// lazyFile opens a backup file on its first read.
type lazyFile struct {
	open func() (io.ReadCloser, Source, error)
	rc   io.ReadCloser
	src  Source
	err  error
}

func (l *lazyFile) Read(p []byte) (int, error) {
	if l.rc == nil && l.err == nil {
		l.rc, l.src, l.err = l.open()
		if l.err != nil {
			l.err = fmt.Errorf("read the backup: %w", l.err)
		}
	}
	if l.err != nil {
		return 0, l.err
	}
	return l.rc.Read(p)
}

func (l *lazyFile) Close() error {
	if l.rc != nil {
		return l.rc.Close()
	}
	return nil
}
