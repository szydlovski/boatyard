package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"boatyard/internal/spec"
)

// The folder a stack writes to beside its file is backed up and put back,
// owners included, and a link in its place leads out of nowhere.
func TestE2EStackFolderBackup(t *testing.T) {
	image(t, volumeHelperImage)
	dir := t.TempDir()
	b := openBench(t, dir, "folder")
	ctx := context.Background()
	s := b.addStack("notes", `services:
  app:
    image: alpine:3
    command: ["sh", "-c", "mkdir -p /data/in; echo one > /data/in/a; chown -R 1000:1000 /data/in; exec sleep 100000"]
    stop_grace_period: 1s
    volumes: ["./data:/data", "./conf:/conf:ro"]
`)
	got, err := b.e.ServiceFolders(ctx, s)
	if err != nil || len(got) != 1 || !within(filepath.Join(dir, "compose", s.ID), got["./data"]) {
		t.Fatalf("%v %v", got, err)
	}
	at := got["./data"]
	// The files belong to others, and the test may not run as root.
	t.Cleanup(func() { docker(t, "run", "--rm", "-v", at+":/v", volumeHelperImage, "chmod", "-R", "0777", "/v") })
	ctr := composeProject(s) + "-app-1"
	for end := time.Now().Add(20 * time.Second); exec.Command("docker", "exec", ctr, "test", "-O", "/data/in/a").Run() == nil || exec.Command("docker", "exec", ctr, "test", "-e", "/data/in/a").Run() != nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the app never wrote")
		}
	}
	var dump bytes.Buffer
	if err := b.e.DumpVolume(ctx, s.ID, at, &dump); err != nil {
		t.Fatal(err)
	}
	if err := b.e.RestoreVolume(ctx, s.ID, at, opener(dump.Bytes())); err == nil || !strings.Contains(err.Error(), "stop the service first") {
		t.Fatalf("restored under a running stack: %v", err)
	}
	docker(t, "stop", ctr)
	look := func() string {
		return docker(t, "run", "--rm", "-v", at+":/v", volumeHelperImage, "sh", "-c", `cd /v && find . -type f | sort | while read f; do echo "$f $(stat -c %u "$f") $(cat "$f")"; done`)
	}
	docker(t, "run", "--rm", "-v", at+":/v", volumeHelperImage, "sh", "-c", "echo two > /v/in/a; echo new > /v/b")
	// Half a backup, or one that doesn't fit, leaves everything alone.
	if err := b.e.RestoreVolume(ctx, s.ID, at, opener(dump.Bytes()[:dump.Len()/2])); !errors.Is(err, ErrUntouched) {
		t.Errorf("half a backup: %v", err)
	}
	if err := b.e.inVolume(ctx, at, true, nil, io.Discard, volumeRoom, "900000000000"); err == nil || !strings.Contains(err.Error(), "not enough free disk space") {
		t.Errorf("no room: %v", err)
	}
	if got := look(); got != "./b 0 new\n./in/a 0 two" && got != "./b 0 new\n./in/a 1000 two" {
		t.Errorf("changed: %q", got)
	}
	if err := b.e.RestoreVolume(ctx, s.ID, at, opener(dump.Bytes())); err != nil {
		t.Fatal(err)
	}
	if got := look(); got != "./in/a 1000 one" {
		t.Errorf("restored: %q", got)
	}

	outside := t.TempDir()
	if err := errors.Join(os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600), os.Rename(at, at+".old"), os.Symlink(outside, at)); err != nil {
		t.Fatal(err)
	}
	if err := b.e.DumpVolume(ctx, s.ID, at, io.Discard); err == nil {
		t.Error("a link out of the stack's folder was followed")
	}
	_ = b.e.RestoreVolume(ctx, s.ID, at, opener(dump.Bytes()))
	if !fileExists(filepath.Join(outside, "secret")) {
		t.Error("a restore went through a link and emptied a folder of the server")
	}
	if err := errors.Join(os.Remove(at), os.Rename(at+".old", at)); err != nil {
		t.Fatal(err)
	}
}

// What a server is asked for names every database there is data in.
func TestE2EListDatabases(t *testing.T) {
	for _, c := range []struct {
		d          *spec.DB
		fill, want string
	}{
		{&spec.DB{Engine: spec.EnginePostgres, Version: "17-alpine", Database: "app", User: "boss"}, `CREATE DATABASE tenant_1; CREATE DATABASE "my.app"; CREATE DATABASE config; CREATE DATABASE app__boatyard_new;`, "app,config,my.app,tenant_1"},
		{&spec.DB{Engine: spec.EnginePostgres, Version: "17-alpine", Database: "postgres", User: "postgres"}, `CREATE TABLE a (id int);`, "postgres"},
		{&spec.DB{Engine: spec.EngineMySQL, Version: "8.4", Database: "app", User: "app"}, "", "admin,app,my-app"},
		{&spec.DB{Engine: spec.EngineMongo, Version: "8", Database: "app", User: "boss"}, `db.a.insertOne({}); db.getSiblingDB("tenant_1").a.insertOne({})`, "app,tenant_1"},
	} {
		t.Run(c.d.Engine+"-"+c.d.Database, func(t *testing.T) {
			t.Parallel()
			e := dockerEngine(t)
			c.d.Password = "pw"
			sh := replaceServer(t, e, "x", c.d)
			ctx := context.Background()
			if c.d.Engine == spec.EngineMySQL {
				side := &mysqlSide{ctr: e.Live("x"), d: c.d, log: io.Discard}
				if _, err := side.sql(ctx, "CREATE DATABASE `my-app`; CREATE DATABASE admin;"); err != nil {
					t.Fatal(err)
				}
			} else {
				sh(c.fill)
			}
			got, err := e.listDatabases(ctx, e.Live("x"), c.d)
			slices.Sort(got)
			if err != nil || strings.Join(got, ",") != c.want {
				t.Fatalf("%v %v, want %s", got, err, c.want)
			}
			for _, db := range got {
				if err := e.DumpDatabase(ctx, "x", c.d, db, io.Discard); err != nil {
					t.Errorf("dump %s: %v", db, err)
				}
			}
		})
	}
}

// A stack's MySQL whose root password nobody knows: what its login can't
// load must be noticed before anything is emptied.
func TestE2EReplaceMySQLWithoutRoot(t *testing.T) {
	for _, img := range []string{"mysql:8.4", "mariadb:11"} {
		t.Run(img, func(t *testing.T) {
			t.Parallel()
			image(t, img)
			e := dockerEngine(t)
			ctx := context.Background()
			name := "boatyard-noroot-" + suffix()
			docker(t, "run", "-d", "--name", name, "--network", "none", "-e", "MYSQL_ROOT_PASSWORD=root", "-e", "MYSQL_DATABASE=app", "-e", "MYSQL_USER=app", "-e", "MYSQL_PASSWORD=pw", img)
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
			e.mu.Lock()
			e.live["x"] = name
			e.mu.Unlock()
			engine, _, _ := strings.Cut(img, ":")
			d := &spec.DB{Engine: engine, Database: "app", User: "app", Password: "pw", Admin: "app"}
			app := &mysqlSide{ctr: name, d: d, log: io.Discard}
			root := &mysqlSide{ctr: name, d: &spec.DB{Engine: engine, Password: "root"}, log: io.Discard}
			must := func(s *mysqlSide, q string) string {
				t.Helper()
				out, err := s.sql(ctx, q)
				if err != nil {
					t.Fatalf("%s: %v", q, err)
				}
				return out
			}
			for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
				if _, err := app.sql(ctx, "SELECT 1;"); err == nil {
					break
				} else if time.Now().After(end) {
					t.Fatal(err)
				}
			}
			must(app, "USE app; CREATE TABLE a (id int); INSERT INTO a VALUES (1),(2); CREATE TABLE z (n text); INSERT INTO z VALUES ('DEFINER=`root`@`localhost`'); CREATE VIEW mine AS SELECT * FROM a;")
			dump := func() []byte {
				t.Helper()
				var b bytes.Buffer
				if err := e.DumpDatabase(ctx, "x", d, "app", &b); err != nil {
					t.Fatal(err)
				}
				return b.Bytes()
			}
			count := func() string { return must(root, "SELECT COUNT(*) FROM app.a; SELECT COUNT(*) FROM app.z;") }
			clean := dump()
			must(root, "CREATE TRIGGER app.t BEFORE INSERT ON app.a FOR EACH ROW SET NEW.id = NEW.id;")
			withRoot := dump()
			must(app, "USE app; INSERT INTO a VALUES (3);")
			var old []byte
			for what, b := range map[string][]byte{"the backup": withRoot, "what is there": clean} {
				err := e.ReplaceDatabase(ctx, "x", d, "app", opener(b), keeping(&old), io.Discard)
				if err == nil || !strings.Contains(err.Error(), "root@") || !strings.Contains(err.Error(), "nothing was changed") {
					t.Fatalf("root's trigger in %s: %v", what, err)
				}
				if got := count(); got != "3\n1" {
					t.Fatalf("root's trigger in %s: %q", what, got)
				}
			}
			must(root, "DROP TRIGGER app.t;")
			if err := e.ReplaceDatabase(ctx, "x", d, "app", opener(clean), keeping(&old), io.Discard); err != nil {
				t.Fatal(err)
			}
			if got := count(); got != "2\n1" {
				t.Errorf("restored: %q", got)
			}
		})
	}
}

// A restore doesn't write the database into the server's binary log again.
func TestE2EReplaceMySQLKeepsLogSmall(t *testing.T) {
	d := &spec.DB{Engine: spec.EngineMySQL, Version: "8.4", Database: "app", User: "app", Password: "pw"}
	e := dockerEngine(t)
	replaceServer(t, e, "x", d)
	ctx := context.Background()
	s := &mysqlSide{ctr: e.Live("x"), d: d, log: io.Discard}
	size := func() (n int) {
		t.Helper()
		out, err := s.sql(ctx, "SHOW BINARY LOGS;")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(out, "\n") {
			f := strings.Fields(l)
			v := 0
			for _, c := range f[1] {
				v = v*10 + int(c-'0')
			}
			n += v
		}
		return n
	}
	if _, err := s.sql(ctx, "CREATE TABLE app.a (b longblob); INSERT INTO app.a SELECT REPEAT('x', 20000000);"); err != nil {
		t.Fatal(err)
	}
	var dump bytes.Buffer
	if err := e.DumpDatabase(ctx, "x", d, "app", &dump); err != nil {
		t.Fatal(err)
	}
	was := size()
	var old []byte
	if err := e.ReplaceDatabase(ctx, "x", d, "app", opener(dump.Bytes()), keeping(&old), io.Discard); err != nil {
		t.Fatal(err)
	}
	if now := size(); was < 20_000_000 || now-was > 100_000 {
		t.Errorf("the log was %d bytes, and %d after a restore", was, now)
	}
}

// Documents older than their collection's validator come back too.
func TestE2EReplaceMongoValidator(t *testing.T) {
	d := &spec.DB{Engine: spec.EngineMongo, Version: "8", Database: "app", User: "boss", Password: "pw"}
	e := dockerEngine(t)
	sh := replaceServer(t, e, "x", d)
	ctx := context.Background()
	sh(`db.a.insertMany([{n: 1}, {n: 2}, {n: 3, email: "x"}]); db.runCommand({collMod: "a", validator: {$jsonSchema: {required: ["email"]}}})`)
	var dump, log bytes.Buffer
	if err := e.DumpDatabase(ctx, "x", d, "app", &dump); err != nil {
		t.Fatal(err)
	}
	var old []byte
	if err := e.ReplaceDatabase(ctx, "x", d, "app", opener(dump.Bytes()), keeping(&old), &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if err := e.RestoreDatabase(ctx, "x", d, "other", true, bytes.NewReader(dump.Bytes()), &log); err != nil {
		t.Fatal(err)
	}
	if got := sh(`print(db.a.countDocuments() + " " + db.getSiblingDB("other").a.countDocuments())`); got != "3 3" {
		t.Errorf("%s documents of 3", got)
	}
	r, err := e.DrillDatabase(ctx, d, bytes.NewReader(dump.Bytes()), io.Discard)
	if err != nil || r.Rows != 3 {
		t.Errorf("drill: %+v %v", r, err)
	}
	// Documents that don't load are an error: here, a second time into the
	// same collection.
	if err := (&mongoSide{ctr: e.Live("x"), d: d, log: io.Discard}).load(ctx, "other", bytes.NewReader(dump.Bytes())); err == nil || !strings.Contains(err.Error(), "3 documents of the backup did not load") {
		t.Errorf("documents that didn't load: %v", err)
	}
}

// A service that an older version gave the server's own database "mysql":
// its tables can be brought back into another one.
func TestE2EDatabaseCalledMySQL(t *testing.T) {
	for _, d := range []*spec.DB{{Engine: spec.EngineMySQL, Version: "8.4"}, {Engine: spec.EngineMariaDB, Version: "11"}} {
		t.Run(d.Engine, func(t *testing.T) {
			t.Parallel()
			d.Database, d.User, d.Password = "mysql", "app", "pw"
			e := dockerEngine(t)
			replaceServer(t, e, "x", d)
			ctx := context.Background()
			s := &mysqlSide{ctr: e.Live("x"), d: d, log: io.Discard}
			if _, err := s.sql(ctx, "CREATE TABLE mysql.mine (id int); INSERT INTO mysql.mine VALUES (1),(2);"); err != nil {
				t.Fatal(err)
			}
			var dump bytes.Buffer
			if err := e.DumpDatabase(ctx, "x", d, "mysql", &dump); err != nil {
				t.Fatal(err)
			}
			if err := e.ReplaceDatabase(ctx, "x", d, "mysql", opener(dump.Bytes()), nil, io.Discard); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
				t.Errorf("restored over the server's own database: %v", err)
			}
			if err := e.RestoreDatabase(ctx, "x", d, "app", true, bytes.NewReader(dump.Bytes()), io.Discard); err != nil {
				t.Fatal(err)
			}
			if got, err := s.sql(ctx, "SELECT COUNT(*) FROM app.mine; SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'app' AND TABLE_NAME = 'user';"); err != nil || got != "2\n0" {
				t.Errorf("%q %v", got, err)
			}
		})
	}
}
