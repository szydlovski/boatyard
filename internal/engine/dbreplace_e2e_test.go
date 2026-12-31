package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"boatyard/internal/spec"
)

// replaceServer runs a database server that the engine takes for service id.
func replaceServer(t *testing.T, e *Engine, id string, d *spec.DB) (sh func(script string) string) {
	t.Helper()
	image(t, d.Image())
	name := "boatyard-replace-" + suffix()
	args := []string{"run", "-d", "--name", name, "--network", "none"}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		args = append(args, "-e", "MYSQL_ROOT_PASSWORD="+d.Password, "-e", "MYSQL_DATABASE="+d.Database, "-e", "MYSQL_USER="+d.User, "-e", "MYSQL_PASSWORD="+d.Password)
	case spec.EngineMongo:
		args = append(args, "-e", "MONGO_INITDB_ROOT_USERNAME="+d.User, "-e", "MONGO_INITDB_ROOT_PASSWORD="+d.Password)
	default:
		args = append(args, "-e", "POSTGRES_USER="+d.User, "-e", "POSTGRES_PASSWORD="+d.Password, "-e", "POSTGRES_DB="+d.Database)
	}
	if d.Engine == spec.EngineMongo {
		args = append(args, "--restart", "on-failure:3") // see TestDrillMongo and DrillDatabase
	}
	if out, err := exec.Command("docker", append(args, d.Image())...).CombinedOutput(); err != nil {
		t.Fatalf("run: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	e.mu.Lock()
	e.live[id] = name
	e.mu.Unlock()
	client := map[string]string{
		spec.EnginePostgres: `psql -h 127.0.0.1 -U ` + d.User + ` -d ` + d.Database + ` -q -At -v ON_ERROR_STOP=1 -f -`,
		spec.EngineMySQL:    `"$(command -v mariadb || command -v mysql)" -h 127.0.0.1 -u` + d.User + ` -N -B ` + d.Database,
		spec.EngineMongo:    `[ ! -e /tmp/docker-entrypoint-temp-mongod.pid ] && cat > /tmp/s.js && mongosh --quiet --norc --host 127.0.0.1 -u ` + d.User + ` -p ` + d.Password + ` --authenticationDatabase admin ` + d.Database + ` /tmp/s.js`,
	}
	client[spec.EngineMariaDB] = client[spec.EngineMySQL]
	run := func(script string) (string, error) {
		var out bytes.Buffer
		err := dockerExec(context.Background(), name, map[string]string{"PGPASSWORD": d.Password, "MYSQL_PWD": d.Password}, strings.NewReader(script), &out, client[d.Engine])
		return strings.TrimSpace(out.String()), err
	}
	hello := map[string]string{spec.EngineMongo: `print(1)`}[d.Engine]
	if hello == "" {
		hello = "SELECT 1;"
	}
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if _, err := run(hello); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatalf("never ready: %v", err)
		}
	}
	return func(script string) string {
		t.Helper()
		out, err := run(script)
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return out
	}
}

func opener(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func keeping(into *[]byte) SaveOld {
	return func(_ context.Context, dump func(io.Writer) error) (func() (io.ReadCloser, error), error) {
		var b bytes.Buffer
		err := dump(&b)
		*into = b.Bytes()
		return opener(b.Bytes()), err
	}
}

type replaceCase struct {
	d                       *spec.DB
	fill, later, count, dbs string
	was, now                string // count's answer at the backup, and just before the restore
	// clean is dbs' answer when nothing is left behind.
	clean string
}

func testReplace(t *testing.T, c replaceCase) (*Engine, func(string) string) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sh := replaceServer(t, e, "x", c.d)
	is := func(when, want string) {
		t.Helper()
		if got := sh(c.count); got != want {
			t.Fatalf("%s: %q, want %q", when, got, want)
		}
		if got := sh(c.dbs); got != c.clean {
			t.Fatalf("%s: databases %q, want %q", when, got, c.clean)
		}
	}
	sh(c.fill)
	is("filled", c.was)
	var dump bytes.Buffer
	if err := e.DumpDatabase(ctx, "x", c.d, c.d.Database, &dump); err != nil {
		t.Fatal(err)
	}
	sh(c.later)
	is("changed", c.now)
	var log bytes.Buffer
	put := func(open func() (io.ReadCloser, error), save SaveOld) error {
		log.Reset()
		return e.ReplaceDatabase(ctx, "x", c.d, c.d.Database, open, save, &log)
	}

	if err := put(opener(dump.Bytes()[:dump.Len()/2]), nil); err == nil {
		t.Fatal("half a backup was restored")
	} else {
		t.Log(err)
	}
	is("after half a backup", c.now)

	fails := func(context.Context, func(io.Writer) error) (func() (io.ReadCloser, error), error) {
		return nil, errors.New("disk full")
	}
	if c.d.Engine != spec.EnginePostgres {
		if err := put(opener(dump.Bytes()), fails); err == nil {
			t.Fatal("restored without keeping what was there")
		}
		is("after nothing could be kept", c.now)
		// Good on trial, broken when it counts.
		n := 0
		var kept []byte
		err := put(func() (io.ReadCloser, error) {
			if n++; n == 1 {
				return opener(dump.Bytes())()
			}
			return opener(dump.Bytes()[:dump.Len()/2])()
		}, keeping(&kept))
		if err == nil || !strings.Contains(err.Error(), "as it was before") {
			t.Fatalf("%v\n%s", err, log.String())
		}
		is("put back", c.now)
	}

	var old []byte
	if err := put(opener(dump.Bytes()), keeping(&old)); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	is("restored", c.was)
	if err := put(opener(old), nil); err != nil {
		t.Fatalf("undo: %v\n%s", err, log.String())
	}
	is("undone", c.now)
	testRoom(t, e, c.d, dump.Bytes(), func(when string) { t.Helper(); is(when, c.now) })
	return e, sh
}

// stalling gives half a dump, then waits, then gives the rest.
type stalling struct {
	b    []byte
	half int
}

func (s *stalling) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, io.EOF
	}
	if len(s.b) <= s.half && s.half > 0 {
		s.half = 0
		time.Sleep(8 * time.Second)
	}
	n := copy(p[:min(len(p), 100)], s.b)
	s.b = s.b[n:]
	return n, nil
}

// testRoom restores without the room for it. same checks that nothing changed.
func testRoom(t *testing.T, e *Engine, d *spec.DB, dump []byte, same func(when string)) {
	t.Helper()
	ctx := context.Background()
	size, err := e.DatabaseSize(ctx, "x", d, d.Database)
	if err != nil || size < 1000 {
		t.Fatalf("size %d %v", size, err)
	}
	fits := func(n int64, over bool) error {
		return e.CheckRestore(RestoringSize(ctx, n), nil, "x", d, d.Database, over)
	}
	if err := fits(size, false); err != nil {
		t.Errorf("a backup that fits: %v", err)
	}
	if err := fits(1<<50, true); !errors.Is(err, ErrNoRoom) {
		t.Errorf("a backup of 1 PB: %v", err)
	}
	if err := e.ReplaceDatabase(RestoringSize(ctx, 1<<50), "x", d, d.Database, opener(dump), keeping(new([]byte)), io.Discard); !errors.Is(err, ErrNoRoom) {
		t.Errorf("replaced with 1 PB: %v", err)
	}
	same("after a restore without room")

	if err := e.RestoreNew(ctx, "x", d, "appnew", bytes.NewReader(dump[:len(dump)/2]), io.Discard); err == nil {
		t.Errorf("half a backup as a new database: %v", err)
	}
	same("after half a new database")
	if err := e.RestoreNew(ctx, "x", d, d.Database, bytes.NewReader(dump), io.Discard); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("new over what is there: %v", err)
	}
	same("after a new one of the same name")

	// The disk fills up while it loads.
	floor, every := restoreFloor, roomEvery
	restoreFloor, roomEvery = 1<<50, time.Second
	err = e.RestoreNew(ctx, "x", d, "appnew", &stalling{dump, len(dump) / 2}, io.Discard)
	restoreFloor, roomEvery = floor, every
	if !errors.Is(err, ErrNoRoom) {
		t.Errorf("a disk that fills up: %v", err)
	}
	same("after the disk filled up")
	if _, cctx, _, s, err := e.dbSide(ctx, "x", d, io.Discard); err != nil {
		t.Error(err)
	} else if there, err := s.has(cctx, "appnew"); err != nil || there {
		t.Errorf("left behind: %v %v", there, err)
	}

	if err := e.RestoreNew(ctx, "x", d, "appnew", bytes.NewReader(dump), io.Discard); err != nil {
		t.Fatalf("a new database: %v", err)
	}
	_, cctx, _, s, err := e.dbSide(ctx, "x", d, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if there, err := s.has(cctx, "appnew"); err != nil || !there {
		t.Errorf("the new database: %v %v", there, err)
	}
	if err := s.drop(cctx, "appnew"); err != nil {
		t.Error(err)
	}
	same("after the new one was dropped")
}

func TestE2EReplacePostgres(t *testing.T) {
	for _, version := range []string{"17-alpine", "14-alpine"} {
		t.Run(version, func(t *testing.T) {
			d := &spec.DB{Engine: spec.EnginePostgres, Version: version, Database: "app", User: "boss", Password: "pw"}
			e, sh := testReplace(t, replaceCase{d: d,
				fill: `CREATE ROLE reader LOGIN; CREATE TABLE a (id int PRIMARY KEY); INSERT INTO a SELECT generate_series(1, 100); ALTER DATABASE app SET search_path = "$user", public, extra;
ALTER DATABASE app CONNECTION LIMIT 77; REVOKE ALL ON DATABASE app FROM PUBLIC; GRANT CONNECT ON DATABASE app TO reader;`,
				// A table that depends on one in the backup: replacing object by object would trip over it.
				later: `CREATE TABLE b (a int REFERENCES a); INSERT INTO b VALUES (1); INSERT INTO a VALUES (101);`,
				count: `SELECT (SELECT count(*) FROM a) || ' ' || (SELECT count(*) FROM pg_tables WHERE schemaname = 'public');`,
				was:   "100 1", now: "101 2",
				dbs: `SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database WHERE NOT datistemplate;`, clean: "app,postgres"})
			got := sh(`SELECT d.datconnlimit || ' ' || d.datacl::text || ' ' || s.setconfig::text || ' ' || datcollate FROM pg_database d JOIN pg_db_role_setting s ON s.setdatabase = d.oid WHERE datname = 'app';`)
			if !strings.HasPrefix(got, "77 ") || !strings.Contains(got, "reader=c/boss") || strings.Contains(got, "{=") || !strings.Contains(got, `extra`) || !strings.HasSuffix(got, "en_US.utf8") {
				t.Fatalf("settings: %s", got)
			}

			// Apps that reconnect at once don't stop the swap, and when the
			// old data can't be kept as a backup it stays in the server.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			var dump bytes.Buffer
			if err := e.DumpDatabase(ctx, "x", d, "app", &dump); err != nil {
				t.Fatal(err)
			}
			busy, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			for range 4 {
				go func() {
					defer func() { done <- struct{}{} }()
					_ = exec.CommandContext(busy, "docker", "exec", e.Live("x"), "sh", "-c", `while :; do psql -U boss -d app -c 'SELECT pg_sleep(5)' >/dev/null 2>&1; done`).Run()
				}()
			}
			time.Sleep(2 * time.Second)
			var log bytes.Buffer
			err := e.ReplaceDatabase(ctx, "x", d, "app", opener(dump.Bytes()), func(context.Context, func(io.Writer) error) (func() (io.ReadCloser, error), error) {
				return nil, errors.New("disk full")
			}, &log)
			stop()
			for range 4 {
				<-done
			}
			if err == nil || !strings.Contains(err.Error(), "stays on the database server as app__boatyard_old") {
				t.Fatalf("%v\n%s", err, log.String())
			}
			// A restore that keeps nothing doesn't drop it, the next one
			// saves it first.
			if err := e.ReplaceDatabase(ctx, "x", d, "app", opener(dump.Bytes()), nil, &log); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
				t.Fatalf("%v\n%s", err, log.String())
			}
			n := 0
			if err := e.ReplaceDatabase(ctx, "x", d, "app", opener(dump.Bytes()), func(_ context.Context, dump func(io.Writer) error) (func() (io.ReadCloser, error), error) {
				n++
				return nil, dump(io.Discard)
			}, &log); err != nil || n != 2 {
				t.Fatalf("%v, kept %d\n%s", err, n, log.String())
			}
		})
	}
}

func TestE2EReplaceMySQL(t *testing.T) {
	for _, d := range []*spec.DB{{Engine: spec.EngineMySQL, Version: "8.4"}, {Engine: spec.EngineMariaDB, Version: "11.8"}} {
		t.Run(d.Engine, func(t *testing.T) {
			d.Database, d.User, d.Password = "app", "app", "pw"
			testReplace(t, replaceCase{d: d,
				fill: `CREATE TABLE a (id int PRIMARY KEY, n varchar(20)); INSERT INTO a VALUES (1,'zażółć'),(2,'b');
CREATE VIEW v AS SELECT * FROM a;`,
				later: `CREATE TABLE b (a int, FOREIGN KEY (a) REFERENCES a (id)); INSERT INTO b VALUES (1); INSERT INTO a VALUES (3,'c');`,
				count: `SELECT CONCAT((SELECT COUNT(*) FROM v), ' ', (SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA='app'));`,
				was:   "2 2", now: "3 3",
				dbs: `SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME LIKE 'app%';`, clean: "1"})
		})
	}
}

func TestE2EReplaceMongo(t *testing.T) {
	d := &spec.DB{Engine: spec.EngineMongo, Version: "8", Database: "app", User: "boss", Password: "pw"}
	testReplace(t, replaceCase{d: d,
		fill:  `db.a.insertMany([{n: 1}, {n: 2}])`,
		later: `db.b.insertOne({n: 1}); db.a.insertOne({n: 3})`,
		count: `print(db.a.countDocuments() + ' ' + db.getCollectionNames().length)`,
		was:   "2 1", now: "3 2",
		dbs: `print(db.adminCommand({listDatabases: 1}).databases.map(x => x.name).filter(x => x.startsWith('app')).join(','))`, clean: "app"})
}
