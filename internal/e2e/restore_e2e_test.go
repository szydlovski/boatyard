package e2e

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"boatyard/internal/backup"
	"boatyard/internal/engine"
	"boatyard/internal/store"
)

// TestE2ERestoreAndUndo restores over a live database, a volume and a
// bucket, and takes each restore back with the copy it made first.
func TestE2ERestoreAndUndo(t *testing.T) {
	d := start(t)
	pull(t, "postgres:17-alpine")
	d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil)
	make := func(name string, sp map[string]any) string {
		t.Helper()
		var c created
		d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": name, "deploy": true, "spec": sp}, &c)
		d.wait(c.Operation, "succeeded")
		if code := d.call("PUT", "/api/v1/backups/apps/services/"+c.Service.ID, map[string]any{"enabled": true, "hour": 3, "all": true}, nil); code != 200 {
			t.Fatalf("policy of %s: %d", name, code)
		}
		return c.Service.ID
	}
	db := make("db", map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine", "database": "app"}})
	app := make("app", map[string]any{"kind": "app", "image": "nginx:alpine", "volumes": []any{map[string]any{"name": "files", "target": "/files"}}})
	pull(t, bucketImage)
	bucket := make("files", map[string]any{"kind": "bucket"})
	in := func(id, cmd string) string {
		t.Helper()
		return docker(t, "exec", docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+id), "sh", "-c", cmd)
	}
	sql := func(q string) string { return in(db, `psql -U "$POSTGRES_USER" -d app -Atc "`+q+`"`) }
	sql("create table notes as select 'first' as body")
	in(app, "echo first > /files/note")

	if code := d.call("POST", "/api/v1/backups/run", map[string]any{"kind": "apps"}, nil); code >= 300 {
		t.Fatalf("run: %d", code)
	}
	run := d.backupRun(t, "succeeded")
	file := map[string]string{}
	for _, it := range run.Items {
		file[it.ServiceID] = it.Name
	}
	for _, it := range run.Items {
		if it.Unpacked == 0 && it.ServiceID != bucket {
			t.Errorf("%s doesn't say how much it takes restored", it.Name)
		}
	}
	if len(file) != 3 {
		t.Fatalf("%+v", run.Items)
	}
	sql("update notes set body = 'second'")
	in(app, "echo second > /files/note; touch /files/more")

	restore := func(run, file, id, want string, extra map[string]any) string {
		t.Helper()
		body := map[string]any{"run": run, "file": file, "service": id}
		for k, v := range extra {
			body[k] = v
		}
		var op store.Operation
		if code := d.call("POST", "/api/v1/backups/restore", body, &op); code != 202 {
			t.Fatalf("restore %s: %d", file, code)
		}
		d.wait(op, want)
		var logs any
		d.call("GET", "/api/v1/operations/"+op.ID+"/logs", nil, &logs)
		return fmt.Sprint(logs)
	}
	// The newest run is what the restore replaced.
	safety := func(id string) backup.Run {
		t.Helper()
		var st backupsState
		d.call("GET", "/api/v1/backups", nil, &st)
		r := st.Apps.Runs[0]
		if !r.Safety || len(r.Items) != 1 || r.Items[0].ServiceID != id || !r.Items[0].Verified {
			t.Fatalf("no copy of what was replaced: %+v", r)
		}
		return r
	}

	log := restore(run.ID, file[db], db, "succeeded", map[string]any{"database": "app"})
	if got := sql("select body from notes"); got != "first" {
		t.Fatalf("restored %q\n%s", got, log)
	}
	old := safety(db)
	if old.Items[0].Unpacked == 0 {
		t.Error("the copy doesn't say how big the database was")
	}
	time.Sleep(time.Second)
	restore(old.ID, old.Items[0].Name, db, "succeeded", map[string]any{"database": "app"})
	if got := sql("select body from notes"); got != "second" {
		t.Fatalf("taken back: %q", got)
	}

	restore(run.ID, file[db], db, "succeeded", map[string]any{"database": "looked", "newDatabase": true})
	if got := in(db, `psql -U "$POSTGRES_USER" -d looked -Atc "select body from notes"`); got != "first" {
		t.Fatalf("new database: %q", got)
	}

	power := func(action, state string) {
		t.Helper()
		var op store.Operation
		if code := d.call("POST", "/api/v1/services/"+app+"/"+action, nil, &op); code >= 300 {
			t.Fatalf("%s: %d", action, code)
		}
		d.wait(op, "succeeded")
	}
	files := func() string {
		t.Helper()
		power("start", "running")
		defer power("stop", "stopped")
		return in(app, "cat /files/note; ls /files | wc -l")
	}
	power("stop", "stopped")
	vol := map[string]any{"volume": "files"}
	restore(run.ID, file[app], app, "succeeded", vol)
	if got := strings.Fields(files()); got[0] != "first" || got[1] != "1" {
		t.Fatalf("volume restored: %v", got)
	}
	old = safety(app)
	time.Sleep(time.Second)
	restore(old.ID, old.Items[0].Name, app, "succeeded", vol)
	if got := strings.Fields(files()); got[0] != "second" || got[1] != "2" {
		t.Fatalf("volume taken back: %v", got)
	}

	// An archive that breaks off halfway through unpacking: what was there
	// comes back by itself.
	dir := filepath.Join(d.dir, "backups", "apps", "20200101-000000")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "vol-bad.tar.gz.pfyb"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := backup.LoadKey(filepath.Join(d.dir, "backup.key"))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := backup.Encrypt(f, key)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(enc)
	tw := tar.NewWriter(gz)
	for _, n := range []string{"a", "a/b"} { // a file can't hold another
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: 1, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("x"))
	}
	for _, c := range []interface{ Close() error }{tw, gz, enc, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	log = restore("20200101-000000", "vol-bad.tar.gz.pfyb", app, "failed", vol)
	if got := strings.Fields(files()); got[0] != "second" || got[1] != "2" {
		t.Fatalf("after a failed restore: %v\n%s", got, log)
	}

	restore(run.ID, file[bucket], bucket, "succeeded", nil)
	safety(bucket)
	n := func() int {
		var st backupsState
		d.call("GET", "/api/v1/backups", nil, &st)
		return len(st.Apps.Runs)
	}
	before := n()
	restore(run.ID, file[bucket], bucket, "succeeded", map[string]any{"noSafetyCopy": true})
	if n() != before {
		t.Error("a copy nobody asked for")
	}
}
