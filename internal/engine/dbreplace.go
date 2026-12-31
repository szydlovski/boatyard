package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/spec"
)

// Restoring over a database people use. A backup that doesn't load must
// leave the database as it was, and what the restore throws out must stay
// around for a while:
//
//   - Postgres: the backup is loaded into a new database next to the old one
//     and checked. Then the two swap names in one transaction, which
//     disconnects everyone for a moment. What was there is saved and dropped.
//   - MySQL, MariaDB and MongoDB can't rename a database. The backup is
//     loaded on trial next to it, what is there is saved, and only then is it
//     emptied and loaded. When that fails, what was saved is put back.

// SaveOld saves what a restore replaces, which dump writes in the format of
// DumpDatabase. open reads it again; it is nil when there was nothing.
type SaveOld func(ctx context.Context, dump func(io.Writer) error) (open func() (io.ReadCloser, error), err error)

// The databases a restore works with, next to the real one.
const (
	replaceNew = "__boatyard_new"
	replaceOld = "__boatyard_old"
)

func besideName(db, suffix string) string {
	return db[:min(len(db), 63-len(suffix))] + suffix
}

// ReplaceDatabase puts a dump in place of database db. open is called for
// each time the dump is read. save may be nil: then what is replaced is lost.
func (e *Engine) ReplaceDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, open func() (io.ReadCloser, error), save SaveOld, log io.Writer) error {
	if d == nil {
		return errors.New("no database settings")
	}
	if !ValidPGName(db) {
		return fmt.Errorf("invalid database name %q", db)
	}
	if d.Shared {
		if db != d.Database {
			return fmt.Errorf("%s is not this service's database", db)
		}
		sharedPGUse.RLock()
		defer sharedPGUse.RUnlock()
		pw, err := e.main.sharedAdminPassword(ctx)
		if err != nil {
			return err
		}
		p := pgReplace{ctr: SharedPGName, db: db, log: log,
			env:     map[string]string{"PGUSER": "postgres", "PGPASSWORD": pw, "PGHOST": "127.0.0.1", "PFY_ROLE": d.User},
			load:    `--role="$PFY_ROLE" --no-owner --no-privileges`,
			dumping: `--no-owner --no-privileges`}
		return p.run(ctx, open, save)
	}
	owner, _, _ := strings.Cut(serviceID, "/")
	x, cctx, err := e.atCLI(ctx, owner)
	if err != nil {
		return err
	}
	if x != e {
		return x.ReplaceDatabase(cctx, serviceID, d, db, open, save, log)
	}
	ctx = cctx
	if d.Engine == spec.EngineRedis {
		return errors.New("redis is restored from its data volume")
	}
	if spec.SystemDatabase(d.Engine, db) {
		return fmt.Errorf("%s is the server's own database, which can't be replaced; restore this backup into a new database instead. Nothing was changed", db)
	}
	ctr, err := e.pgContainer(ctx, serviceID)
	if err != nil {
		return err
	}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		return replaceInPlace(ctx, &mysqlSide{ctr: ctr, d: d, log: log}, db, open, save, func(w io.Writer) error { return e.DumpDatabase(ctx, serviceID, d, db, w) }, log)
	case spec.EngineMongo:
		return replaceInPlace(ctx, &mongoSide{ctr: ctr, d: d, log: log}, db, open, save, func(w io.Writer) error { return e.DumpDatabase(ctx, serviceID, d, db, w) }, log)
	}
	if !ValidPGName(d.User) {
		return fmt.Errorf("invalid user name %q", d.User)
	}
	p := pgReplace{ctr: ctr, db: db, log: log, env: map[string]string{"PGUSER": d.User}}
	err = p.run(ctx, open, save)
	if save == nil && errors.Is(err, ErrNoRoom) {
		_, dir, serr := p.space(ctx, db)
		if serr != nil {
			return err
		}
		lctx, done := watchRoom(ctx, ctr, dir)
		defer done()
		if err = e.orInPlace(err, lctx, serviceID, d, db, open, save, log); errors.Is(err, ErrNoRoom) {
			return fmt.Errorf("%w; %s is incomplete now, restore a smaller backup into it or free some space", err, db)
		}
	}
	return err
}

// orInPlace restores over the database when there is no room beside it and
// the caller has given up what is there.
func (e *Engine) orInPlace(err error, ctx context.Context, serviceID string, d *spec.DB, db string, open func() (io.ReadCloser, error), save SaveOld, log io.Writer) error {
	if save != nil || !errors.Is(err, ErrNoRoom) {
		return err
	}
	fmt.Fprintf(log, "%v; restoring over %s instead\n", err, db)
	rc, err := open()
	if err != nil {
		return err
	}
	defer rc.Close()
	return e.RestoreDatabase(ctx, serviceID, d, db, false, rc, log)
}

// ---- Postgres ----

type pgReplace struct {
	ctr, db       string
	env           map[string]string // how the tools log in
	load, dumping string            // options of pg_restore and pg_dump
	log           io.Writer
}

func (p pgReplace) vars(db string) map[string]string {
	out := map[string]string{"PGDATABASE": db, "PGOPTIONS": "-c client_min_messages=warning",
		"PFY_D": p.db, "PFY_N": besideName(p.db, replaceNew), "PFY_O": besideName(p.db, replaceOld)}
	for k, v := range p.env {
		out[k] = v
	}
	return out
}

// sql runs a script in a database (template1 for what concerns the server).
// :d, :n and :o are the database, the new one and the old one.
func (p pgReplace) sql(ctx context.Context, db, script string) (string, error) {
	var out strings.Builder
	err := dockerExec(ctx, p.ctr, p.vars(db), strings.NewReader(script), &out,
		`exec psql -X -w -q -At -v ON_ERROR_STOP=1 -v d="$PFY_D" -v n="$PFY_N" -v o="$PFY_O" -f -`)
	return strings.TrimSpace(out.String()), err
}

const (
	// pgCreateLike makes the new database with the encoding, locale and owner
	// of the real one. The columns that say so differ between versions.
	pgCreateLike = `SELECT format('CREATE DATABASE %I OWNER %I TEMPLATE template0 ENCODING %L LC_COLLATE %L LC_CTYPE %L',
    :'n', pg_get_userbyid(datdba), pg_encoding_to_char(encoding), j->>'datcollate', j->>'datctype')
  || CASE j->>'datlocprovider'
       WHEN 'c' THEN ' LOCALE_PROVIDER libc'
       WHEN 'i' THEN format(' LOCALE_PROVIDER icu ICU_LOCALE %L', coalesce(j->>'datlocale', j->>'daticulocale')) || coalesce(' ICU_RULES ' || quote_literal(j->>'daticurules'), '')
       WHEN 'b' THEN format(' LOCALE_PROVIDER builtin BUILTIN_LOCALE %L', j->>'datlocale')
       ELSE '' END
  || (SELECT format(' TABLESPACE %I', spcname) FROM pg_tablespace t WHERE t.oid = x.dattablespace)
FROM (SELECT d.*, to_jsonb(d) AS j FROM pg_database d WHERE datname = :'d') x \gexec
SELECT format('REVOKE ALL ON DATABASE %I FROM PUBLIC', :'n') FROM pg_database WHERE datname = :'d' AND datacl IS NOT NULL \gexec
SELECT format('GRANT %s ON DATABASE %I TO %s%s', a.privilege_type, :'n',
    CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(a.grantee)) END, CASE WHEN a.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END)
  FROM pg_database, aclexplode(datacl) a WHERE datname = :'d' \gexec
`
	// pgSettingsLike copies ALTER DATABASE … SET and the connection limit;
	// after the load, which some of them would hinder.
	pgSettingsLike = `INSERT INTO pg_db_role_setting (setdatabase, setrole, setconfig)
  SELECT (SELECT oid FROM pg_database WHERE datname = :'n'), setrole, setconfig FROM pg_db_role_setting
  WHERE setdatabase = (SELECT oid FROM pg_database WHERE datname = :'d');
SELECT format('ALTER DATABASE %I CONNECTION LIMIT %s', :'n', datconnlimit) FROM pg_database WHERE datname = :'d' AND datconnlimit >= 0 \gexec
`
	pgSwap = `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname IN (:'d', :'n') AND pid <> pg_backend_pid();
BEGIN;
SELECT format('ALTER DATABASE %I RENAME TO %I', :'d', :'o') \gexec
SELECT format('ALTER DATABASE %I RENAME TO %I', :'n', :'d') \gexec
COMMIT;
`
	pgTables = `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_(toast|temp)'
    AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e');`
	// roomScript prints the free space, in KiB, of the folder it is given.
	roomScript = `df -Pk "$1" | awk 'NR==2 {print $4}'`
)

func (p pgReplace) tables(ctx context.Context, db string) (int, error) {
	out, err := p.sql(ctx, db, pgTables)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func (p pgReplace) drop(ctx context.Context, db string) error {
	// A load that was ended may still be at its last statement.
	return dockerExec(ctx, p.ctr, p.vars(db), nil, io.Discard, `psql -X -w -q -At -d template1 -v x="$PGDATABASE" >/dev/null 2>&1 <<'END'
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = :'x' AND pid <> pg_backend_pid();
END
exec dropdb -w --if-exists --maintenance-db=template1 "$PGDATABASE"`)
}

// room fails when the backup, or a second copy of what is there now, surely
// doesn't fit.
func (p pgReplace) room(ctx context.Context) (dir string, err error) {
	n, dir, err := p.space(ctx, p.db)
	if err != nil {
		return "", err
	}
	n = max(n, restoringSize(ctx))
	return dir, roomFor(ctx, p.ctr, dir, n+min(n, 1<<30)) // and its write-ahead log
}

// roomFor fails when n bytes and some don't fit where dir is.
func roomFor(ctx context.Context, ctr, dir string, n int64) error {
	free, ok := freeIn(ctx, ctr, dir)
	if need := n + n/10 + restoreFloor; ok && free < need {
		return fmt.Errorf("%w: it needs about %s next to the current data, and %s are free", ErrNoRoom, humanBytes(need), humanBytes(free))
	}
	return nil // or no such tools in the image: the load itself will tell
}

// freeIn is the space left where dir is in a container.
func freeIn(ctx context.Context, ctr, dir string) (int64, bool) {
	var out strings.Builder
	if err := dockerExec(ctx, ctr, map[string]string{"PFY_DIR": dir}, nil, &out, `set -- "$PFY_DIR"; `+roomScript); err != nil {
		return 0, false
	}
	free, err := strconv.ParseInt(strings.TrimSpace(out.String()), 10, 64)
	return free << 10, err == nil
}

// ErrNoRoom means that a second copy of a database doesn't fit on its server.
var ErrNoRoom = errors.New("not enough free disk space to restore safely")

func (p pgReplace) run(ctx context.Context, open func() (io.ReadCloser, error), save SaveOld) (err error) {
	newDB, oldDB := besideName(p.db, replaceNew), besideName(p.db, replaceOld)
	there, err := p.sql(ctx, "template1", `SELECT count(*) FILTER (WHERE datname = :'d') || ' ' || count(*) FILTER (WHERE datname = :'o') FROM pg_database;`)
	if err != nil {
		return err
	}
	if strings.HasPrefix(there, "0 ") {
		return fmt.Errorf("there is no database %s", p.db)
	}
	if strings.HasSuffix(there, " 1") {
		// A restore that was cut off after the swap, or couldn't save it.
		if save == nil {
			return fmt.Errorf("an earlier restore could not save what it replaced, which is still on the database server as %s. Restore with a copy kept, which saves that first, or drop the database %s yourself when nobody needs it; nothing was changed", oldDB, oldDB)
		}
		fmt.Fprintf(p.log, "an earlier restore was cut off and left the data it replaced; keeping that first\n")
		if err := p.keepOld(ctx, save); err != nil {
			return fmt.Errorf("keep what an earlier restore replaced (database %s): %w; nothing was changed", oldDB, err)
		}
	}
	if err := p.drop(ctx, newDB); err != nil { // of a restore that was cut off
		return err
	}
	dir, err := p.room(ctx)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	swapped := false
	defer func() {
		if !swapped {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if derr := p.drop(cctx, newDB); derr != nil {
				fmt.Fprintf(p.log, "could not remove %s: %v\n", newDB, derr)
			}
		}
	}()
	if _, err := p.sql(ctx, "template1", pgCreateLike); err != nil {
		return fmt.Errorf("create a database next to %s: %w; nothing was changed", p.db, err)
	}
	fmt.Fprintf(p.log, "loading the backup next to %s\n", p.db)
	rc, err := open()
	if err != nil {
		return err
	}
	lctx, done := watchRoom(ctx, p.ctr, dir)
	err = dockerExec(lctx, p.ctr, p.vars(newDB), rc, p.log, `exec pg_restore -w -d "$PGDATABASE" --exit-on-error `+p.load)
	done()
	rc.Close()
	if errors.Is(err, ErrNoRoom) {
		return fmt.Errorf("%w; %s was left as it is", err, p.db)
	}
	if err != nil {
		return fmt.Errorf("the backup doesn't load: %w; %s was left as it is", err, p.db)
	}
	n, err := p.tables(ctx, newDB)
	if err != nil {
		return err
	}
	was, err := p.tables(ctx, p.db)
	if err != nil {
		return err
	}
	if n == 0 && was > 0 {
		return fmt.Errorf("this backup holds no tables; %s was left as it is", p.db)
	}
	if _, err := p.sql(ctx, newDB, `ANALYZE;`); err != nil {
		return err
	}
	if _, err := p.sql(ctx, "template1", pgSettingsLike); err != nil {
		return fmt.Errorf("copy the database's settings: %w; %s was left as it is", err, p.db)
	}
	fmt.Fprintf(p.log, "it loads and holds %d tables; swapping the two\n", n)
	for try := 1; ; try++ {
		// Whoever reconnects between the two steps makes the swap fail.
		if _, err = p.sql(ctx, "template1", pgSwap); err == nil {
			break
		}
		if try == 20 || ctx.Err() != nil || !strings.Contains(err.Error(), "being accessed by other users") {
			return fmt.Errorf("swap the databases: %w; %s was left as it is", err, p.db)
		}
	}
	swapped = true
	fmt.Fprintf(p.log, "%s now holds the backup\n", p.db)
	if err := p.keepOld(ctx, save); err != nil {
		return fmt.Errorf("%s holds the backup now, but what was there before could not be saved, so this can't be undone from the Backups page: %w. It stays on the database server as %s: free some disk space, then restore again with a copy kept, which saves it first, or drop that database when nobody needs it", p.db, err, oldDB)
	}
	return nil
}

// keepOld saves the database that was swapped out and drops it.
func (p pgReplace) keepOld(ctx context.Context, save SaveOld) error {
	oldDB := besideName(p.db, replaceOld)
	if save != nil {
		n, err := p.tables(ctx, oldDB)
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err := save(ctx, func(w io.Writer) error {
				return dockerExec(ctx, p.ctr, p.vars(oldDB), nil, w, `exec pg_dump -w -d "$PGDATABASE" --format=custom `+p.dumping)
			}); err != nil {
				return err
			}
		}
	}
	return p.drop(ctx, oldDB)
}

// ---- MySQL, MariaDB and MongoDB ----

// inPlace is a server whose databases can't be renamed.
type inPlace interface {
	// room fails with ErrNoRoom when a second copy of db, or the backup,
	// doesn't fit. dir is where the server keeps its data.
	room(ctx context.Context, db string) (dir string, err error)
	container() string
	// create makes a database like like, empty.
	create(ctx context.Context, db, like string) error
	// recreate empties db.
	recreate(ctx context.Context, db string) error
	drop(ctx context.Context, db string) error
	load(ctx context.Context, db string, r io.Reader) error
	// tables counts tables or collections.
	tables(ctx context.Context, db string) (int, error)
	// loads fails when a dump holds what the login may not create.
	loads(ctx context.Context, open func() (io.ReadCloser, error)) error
}

func loadFrom(ctx context.Context, s inPlace, db string, open func() (io.ReadCloser, error)) error {
	rc, err := open()
	if err != nil {
		return err
	}
	defer rc.Close()
	return s.load(ctx, db, rc)
}

func replaceInPlace(ctx context.Context, s inPlace, db string, open func() (io.ReadCloser, error), save SaveOld, dump func(io.Writer) error, log io.Writer) error {
	was, err := s.tables(ctx, db)
	if err != nil {
		return err
	}
	tried, err := tryBeside(ctx, s, db, was, open, log)
	if errors.Is(err, ErrNoRoom) && save == nil {
		fmt.Fprintf(log, "no trial first: %v\n", err) // the caller has given up what is there
	} else if err != nil {
		return err
	}
	if !tried {
		if err := s.loads(ctx, open); err != nil {
			return fmt.Errorf("%w; nothing was changed", err)
		}
	}
	var saved func() (io.ReadCloser, error)
	if save != nil && was > 0 {
		if saved, err = save(ctx, dump); err != nil {
			return fmt.Errorf("save what is there now: %w; nothing was changed", err)
		}
		fmt.Fprintf(log, "saved what is there now\n")
		if !tried {
			if err := s.loads(ctx, saved); err != nil {
				return fmt.Errorf("what is there now could not be put back if this restore failed: %w; nothing was changed", err)
			}
		}
	}
	fmt.Fprintf(log, "replacing %s\n", db)
	if err = s.recreate(ctx, db); err == nil {
		dir, _ := s.room(ctx, db)
		lctx, done := watchRoom(ctx, s.container(), dir)
		err = loadFrom(lctx, s, db, open)
		done()
	}
	if err == nil {
		return nil
	}
	if saved == nil {
		return fmt.Errorf("%w; %s is incomplete now, restore a backup into it", err, db)
	}
	fmt.Fprintf(log, "that failed (%v); putting back what was there\n", err)
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Hour)
	defer cancel()
	back := s.recreate(bctx, db)
	if back == nil {
		back = loadFrom(bctx, s, db, saved)
	}
	if back != nil {
		return fmt.Errorf("%w; what was there could not be put back either (%w): restore it from the Backups page, it is listed as saved before this restore", err, back)
	}
	return fmt.Errorf("%w; %s is as it was before", err, db)
}

// tryBeside loads the backup next to db and removes it again. It isn't tried
// where the login may not create databases.
func tryBeside(ctx context.Context, s inPlace, db string, was int, open func() (io.ReadCloser, error), log io.Writer) (tried bool, err error) {
	beside := besideName(db, replaceNew)
	dir, err := s.room(ctx, db)
	if err != nil {
		return false, fmt.Errorf("%w; nothing was changed", err)
	}
	if err := s.drop(ctx, beside); err != nil && !accessDenied(err) {
		return false, err
	}
	if err := s.create(ctx, beside, db); err != nil {
		if accessDenied(err) {
			fmt.Fprintf(log, "no trial first: the login may not create databases\n")
			return false, nil
		}
		return false, fmt.Errorf("create a database next to %s: %w; nothing was changed", db, err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := s.drop(cctx, beside); err != nil {
			fmt.Fprintf(log, "could not remove %s: %v\n", beside, err)
		}
	}()
	fmt.Fprintf(log, "trying the backup next to %s\n", db)
	lctx, done := watchRoom(ctx, s.container(), dir)
	err = loadFrom(lctx, s, beside, open)
	done()
	if errors.Is(err, ErrNoRoom) {
		return false, fmt.Errorf("%w; %s was left as it is", err, db)
	}
	if err != nil {
		return false, fmt.Errorf("the backup doesn't load: %w; %s was left as it is", err, db)
	}
	n, err := s.tables(ctx, beside)
	if err != nil {
		return false, err
	}
	if n == 0 && was > 0 {
		return false, fmt.Errorf("this backup is empty; %s was left as it is", db)
	}
	fmt.Fprintf(log, "it loads and holds %d tables or collections\n", n)
	return true, nil
}

func accessDenied(err error) bool { return strings.Contains(err.Error(), "Access denied") }

type mysqlSide struct {
	ctr string
	d   *spec.DB
	log io.Writer
	// quiet keeps a session out of the server's binary log, which would take
	// as much disk as the data again, each time it is loaded. logs: there is
	// such a log, and the login may not do that.
	quiet string
	logs  bool
	asked bool
}

const mysqlQuiet = "SET SESSION sql_log_bin = 0;\n"

// askLog finds out about the binary log.
func (s *mysqlSide) askLog(ctx context.Context) error {
	if s.asked {
		return nil
	}
	on, err := s.sql(ctx, `SELECT @@log_bin;`)
	if err != nil {
		return err
	}
	s.asked = true
	if on != "1" {
		return nil
	}
	if _, err := s.sql(ctx, mysqlQuiet); err != nil {
		s.logs = true
	} else {
		s.quiet = mysqlQuiet
	}
	return nil
}

const mysqlAs = `"$(command -v mariadb || command -v mysql)" -u"$PFY_U" -h 127.0.0.1`

func (s *mysqlSide) env(db string) map[string]string {
	return map[string]string{"MYSQL_PWD": s.d.Password, "PFY_U": mysqlAdmin(s.d), "PFY_D": db}
}

func (s *mysqlSide) sql(ctx context.Context, q string) (string, error) {
	var out strings.Builder
	err := dockerExec(ctx, s.ctr, s.env(""), strings.NewReader(q), &out, `exec `+mysqlAs+` -N -B`)
	return strings.TrimSpace(out.String()), err
}

func (s *mysqlSide) container() string { return s.ctr }

func (s *mysqlSide) room(ctx context.Context, db string) (string, error) {
	if err := s.askLog(ctx); err != nil {
		return "", err
	}
	n, dir, err := s.space(ctx, db)
	if err != nil {
		return "", err
	}
	n = max(n, restoringSize(ctx))
	if s.logs {
		n *= 3 // the trial, and what it and the restore write into the log
	}
	return dir, roomFor(ctx, s.ctr, dir, n)
}

// definerRe finds who made a view, trigger, routine or event in a dump.
var definerRe = regexp.MustCompile("DEFINER=(`(?:[^`]|``)*`)@(`(?:[^`]|``)*`)")

// loads reads a dump for what a login without root's rights may not create:
// objects of someone else, and triggers and functions where the server logs
// what changes. The load would stop there, with half of the data in place.
func (s *mysqlSide) loads(ctx context.Context, open func() (io.ReadCloser, error)) error {
	out, err := s.sql(ctx, `SELECT CURRENT_USER(), @@log_bin AND NOT @@log_bin_trust_function_creators;`)
	if err != nil {
		return err
	}
	me, strict, _ := strings.Cut(out, "\t")
	rc, err := open()
	if err != nil {
		return err
	}
	defer rc.Close()
	const help = "; put root's password into the stack's environment (MYSQL_ROOT_PASSWORD or MARIADB_ROOT_PASSWORD) and deploy it, or restore into a database service of its own"
	unquote := func(b []byte) string { return strings.ReplaceAll(string(b[1:len(b)-1]), "``", "`") }
	r := bufio.NewReaderSize(rc, 64<<10)
	for {
		line, err := r.ReadSlice('\n')
		if !bytes.HasPrefix(line, []byte("INSERT ")) && !bytes.HasPrefix(line, []byte("(")) { // not a row
			if m := definerRe.FindSubmatch(line); m != nil {
				if who := unquote(m[1]) + "@" + unquote(m[2]); who != me {
					return fmt.Errorf("the backup holds a view, trigger, routine or event made by %s, which the login %s may not create%s", who, me, help)
				}
				if strict == "1" && (bytes.Contains(line, []byte(" TRIGGER ")) || bytes.Contains(line, []byte(" FUNCTION "))) {
					return fmt.Errorf("the backup holds a trigger or function, which the login %s may not create while the server keeps a binary log%s", me, help)
				}
			}
		}
		for errors.Is(err, bufio.ErrBufferFull) { // the rest of a long line
			_, err = r.ReadSlice('\n')
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the backup: %w", err)
		}
	}
}

func (s *mysqlSide) create(ctx context.Context, db, like string) error {
	out, err := s.sql(ctx, `SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = `+sqlString(like)+`;`)
	if err != nil {
		return err
	}
	set, collate, ok := strings.Cut(out, "\t")
	if !ok {
		return fmt.Errorf("there is no database %s", like)
	}
	_, err = s.sql(ctx, s.quiet+"CREATE DATABASE "+backquoted(db)+" CHARACTER SET "+set+" COLLATE "+collate+";")
	return err
}

// recreate keeps the character set; grants on a database outlive it.
func (s *mysqlSide) recreate(ctx context.Context, db string) error {
	out, err := s.sql(ctx, `SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = `+sqlString(db)+`;`)
	if err != nil {
		return err
	}
	how := ""
	if set, collate, ok := strings.Cut(out, "\t"); ok {
		how = " CHARACTER SET " + set + " COLLATE " + collate
	}
	_, err = s.sql(ctx, s.quiet+"DROP DATABASE IF EXISTS "+backquoted(db)+";\nCREATE DATABASE "+backquoted(db)+how+";")
	return err
}

func (s *mysqlSide) drop(ctx context.Context, db string) error {
	_, err := s.sql(ctx, s.quiet+"DROP DATABASE IF EXISTS "+backquoted(db)+";")
	return err
}

func (s *mysqlSide) load(ctx context.Context, db string, r io.Reader) error {
	return dockerExec(ctx, s.ctr, s.env(db), io.MultiReader(strings.NewReader(s.quiet), r), s.log, `exec `+mysqlAs+` "$PFY_D"`)
}

func (s *mysqlSide) tables(ctx context.Context, db string) (int, error) {
	out, err := s.sql(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = `+sqlString(db)+`;`)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func (s *mongoSide) loads(context.Context, func() (io.ReadCloser, error)) error { return nil }

type mongoSide struct {
	ctr string
	d   *spec.DB
	log io.Writer
}

func (s *mongoSide) env(db string) map[string]string {
	return map[string]string{"PFY_U": s.d.User, "PFY_P": s.d.Password, "PFY_D": db}
}

func (s *mongoSide) eval(ctx context.Context, db, js string) (string, error) {
	var out strings.Builder
	err := dockerExec(ctx, s.ctr, s.env(db), nil, &out, `exec mongosh --quiet --norc `+mongoAuth+` --eval '`+js+`'`)
	return strings.TrimSpace(lastLine(out.String())), err
}

func (s *mongoSide) container() string { return s.ctr }

func (s *mongoSide) room(ctx context.Context, db string) (string, error) {
	n, dir, err := s.space(ctx, db)
	if err != nil {
		return "", err
	}
	return dir, roomFor(ctx, s.ctr, dir, max(n, restoringSize(ctx)))
}

func (s *mongoSide) create(context.Context, string, string) error { return nil } // the load makes it

func (s *mongoSide) recreate(ctx context.Context, db string) error { return s.drop(ctx, db) }

func (s *mongoSide) drop(ctx context.Context, db string) error {
	_, err := s.eval(ctx, db, `if (!db.getSiblingDB(process.env.PFY_D).dropDatabase().ok) quit(1)`)
	return err
}

func (s *mongoSide) load(ctx context.Context, db string, r io.Reader) error {
	return dockerExec(ctx, s.ctr, s.env(db), r, s.log,
		mongoRestore(` --nsFrom '$db$.$coll$' --nsTo "$PFY_D"'.$coll$'`))
}

func (s *mongoSide) tables(ctx context.Context, db string) (int, error) {
	out, err := s.eval(ctx, db, `print(db.getSiblingDB(process.env.PFY_D).getCollectionNames().length)`)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// VolumeHas reports whether a service's Docker volume holds a file at path,
// or, without a path, anything at all.
func (e *Engine) VolumeHas(ctx context.Context, serviceID, vol, path string) (bool, error) {
	ctx, err := e.onVolume(ctx, serviceID, vol)
	if err != nil {
		return false, err
	}
	var out strings.Builder
	err = e.inVolume(ctx, vol, false, nil, &out, `if [ -n "$1" ]; then [ ! -e "/v/$1" ] || echo yes; else [ -z "$(ls -A /v/)" ] || echo yes; fi`, path)
	return strings.TrimSpace(out.String()) == "yes", err
}
