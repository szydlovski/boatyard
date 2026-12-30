package backup

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"boatyard/internal/spec"
)

func TestMissedBackupIsMadeUpFor(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.booted = day(6)
	if e.m.systemDue(ctx, day(6).Add(time.Minute)) {
		t.Fatal("made up for right after the start")
	}
	if !e.m.systemDue(ctx, day(7)) {
		t.Fatal("the backup of 03:00 is not made up for")
	}
	e.m.booted = day(1).AddDate(0, 0, -5)
	e.m.saveRun(ctx, Run{ID: "20261209-233000", Kind: System, Trigger: "schedule", StartedAt: day(23).AddDate(0, 0, -1), Items: []Item{{Name: "x"}}})
	if e.m.systemDue(ctx, day(1)) || !e.m.systemDue(ctx, day(3)) {
		t.Fatal("yesterday's late backup counts for yesterday, not for today")
	}
	// One that breaks off is tried again, three times in all.
	for i, id := range []string{"20261210-033000", "20261210-040000", "20261210-043000"} {
		at := day(3).Add(time.Duration(i) * 30 * time.Minute)
		if !e.m.systemDue(ctx, at) {
			t.Fatalf("try %d: not due", i+1)
		}
		e.m.saveRun(ctx, Run{ID: id, Kind: System, Trigger: "schedule", StartedAt: at, State: "failed", Problem: "restarted"})
		if e.m.systemDue(ctx, at.Add(time.Minute)) {
			t.Fatal("tried again at once")
		}
	}
	if e.m.systemDue(ctx, day(9)) {
		t.Fatal("a fourth try")
	}

	// A schedule owes nothing from before it was set.
	now := time.Now()
	e.m.booted = now.AddDate(0, 0, -5)
	hour := now.Add(-3 * time.Hour).Hour()
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Hour: hour, Databases: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	if due := e.m.appsDue(ctx, now); len(due) != 0 {
		t.Fatalf("due %v", due)
	}
	if due := e.m.appsDue(ctx, now.AddDate(0, 0, 1)); len(due) != 1 {
		t.Fatal("not due the next day")
	}
}

func TestStale(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Now()
	e.m.booted = now.AddDate(0, 0, -9)
	e.m.SetSystemConfig(ctx, SystemConfig{Enabled: false})
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Hour: 2, Databases: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	s, _ := e.m.st.Service(ctx, e.db)
	if s.DeployedRevision == 0 || s.Desired == "stopped" {
		t.Fatalf("the test needs a running service: %+v", s)
	}
	stale := func(after time.Duration) bool {
		t.Helper()
		jobs, err := e.m.Stale(ctx, now.Add(after))
		if err != nil {
			t.Fatal(err)
		}
		return len(jobs) == 1 && jobs[0].ServiceID == e.db
	}
	if stale(25*time.Hour) || !stale(27*time.Hour) {
		t.Fatal("no backup since the schedule was set")
	}
	add := func(id string, at time.Duration, it Item, safety bool) {
		it.ServiceID = e.db
		e.m.saveRun(ctx, Run{ID: id, Kind: Apps, Trigger: "schedule", StartedAt: now.Add(at), State: "succeeded", Items: []Item{it}, Safety: safety})
	}
	add("20270101-020000", 24*time.Hour, Item{Name: "a", Verified: true}, false)
	if stale(49*time.Hour) || !stale(51*time.Hour) {
		t.Fatal("a day after the last good one")
	}
	add("20270102-020000", 48*time.Hour, Item{Name: "a", Error: "no"}, false)
	add("20270102-030000", 49*time.Hour, Item{Name: "a", Verified: true}, true)
	if stale(60*time.Hour) || !stale(80*time.Hour) {
		t.Fatal("a failed one was reported itself; two days without a good one are too long")
	}
}

func TestAllCoversWhatComesLater(t *testing.T) {
	have := Backupable{Databases: []string{"a", "b"}, Volumes: map[string]string{"v": "x", "w": "y"}}
	p := Policy{All: true, SkipDatabases: []string{"b"}, SkipVolumes: []string{"w"}}.Resolve(have)
	if strings.Join(p.Databases, ",") != "a" || strings.Join(p.Volumes, ",") != "v" || p.Bucket {
		t.Fatalf("%+v", p)
	}
	have.Databases = append(have.Databases, "c")
	if p = p.Resolve(have); strings.Join(p.Databases, ",") != "a,c" {
		t.Fatalf("%+v", p)
	}
	if p = (Policy{All: true}).Resolve(Backupable{Bucket: true, Volumes: map[string]string{"data": "x"}}); !p.Bucket || len(p.Volumes) != 0 {
		t.Fatalf("%+v", p)
	}
	dbs, vols := Policy{Databases: []string{"a"}, SkipDatabases: []string{"b"}, SQLite: []string{"v/app.db"}}.Uncovered(have)
	if strings.Join(dbs, ",") != "c" || strings.Join(vols, ",") != "w" {
		t.Fatalf("uncovered %v %v", dbs, vols)
	}

	// And in a real run: a database added after the policy.
	e := setup(t)
	ctx := context.Background()
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, All: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := e.m.st.Service(ctx, e.db)
	sp := *s.Spec
	db := *sp.Database
	db.Databases = append(append([]spec.Database{}, db.Databases...), spec.Database{Name: "later", Password: "x"})
	sp.Database = &db
	s, err := e.m.st.UpdateSpec(ctx, s.ID, s.Revision, "test", &sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.st.MarkDeployed(ctx, s.ID, s.Revision, "x"); err != nil {
		t.Fatal(err)
	}
	r, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range r.Items {
		found = found || it.Database == "later"
	}
	if !found {
		t.Fatalf("%+v", r.Items)
	}
}

func TestSaveReplaced(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	it := Item{Kind: "postgres", ServiceID: e.db, Database: "db", Name: "pg-a.b.db-db.dump.pfyb"}
	ok := func(r io.Reader) error { return nil }
	say := func(s string) func(io.Writer) error {
		return func(w io.Writer) error { _, err := io.WriteString(w, s); return err }
	}
	if r, err := e.m.SaveReplaced(ctx, it, "before a restore", func(io.Writer) error { return ErrNothingThere }, ok); r != nil || err != nil {
		t.Fatal(r, err)
	}
	if _, err := e.m.SaveReplaced(ctx, it, "before a restore", func(io.Writer) error { return errors.New("no room") }, ok); err == nil {
		t.Fatal("no error")
	}
	if rs, _ := e.m.Runs(ctx, Apps); len(rs) != 0 {
		t.Fatalf("left in the history: %+v", rs)
	}
	saved, err := e.m.SaveReplaced(ctx, it, "before a restore", say("what was there"), ok)
	if err != nil {
		t.Fatal(err)
	}
	// Later backups don't push it out, and it doesn't push them out.
	for range 5 {
		if _, err := e.m.RunNow(ctx, Apps, "test", nil); err != nil {
			t.Fatal(err)
		}
	}
	rc, err := e.m.Open(ctx, Apps, saved.ID, it.Name)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "what was there" {
		t.Fatalf("%q", b)
	}
	ts, _, _ := e.m.targets(ctx)
	for _, x := range ts {
		if x.run.ID == saved.ID {
			t.Fatal("drilled")
		}
	}
	e.m.dropSafety(time.Now().Add(6 * 24 * time.Hour))
	if _, err := e.m.run1(ctx, Apps, saved.ID); err != nil {
		t.Fatal("dropped too early")
	}
	e.m.dropSafety(time.Now().Add(8 * 24 * time.Hour))
	if _, err := e.m.Open(ctx, Apps, saved.ID, it.Name); err == nil {
		t.Fatal("still there after a week")
	}
}

// What an app made itself on its database server is backed up with the rest,
// and shows up where a job only names some.
func TestDatabasesAnAppMade(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.eng.there = []string{"db", "extra", "tenant_1", "my.app"}
	s, err := e.st.Service(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	have, err := e.m.BackupableOf(ctx, s)
	if err != nil || strings.Join(have.Databases, ",") != "db,extra,tenant_1,my.app" {
		t.Fatalf("%v %v", have.Databases, err)
	}
	if dbs, _ := (Policy{Databases: []string{"db", "extra"}}).Uncovered(have); strings.Join(dbs, ",") != "tenant_1,my.app" {
		t.Errorf("left out: %v", dbs)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, All: true}); err != nil {
		t.Fatal(err)
	}
	r, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil || len(r.Items) != 4 {
		t.Fatalf("%v %+v", err, r.Items)
	}
	// A server that doesn't say what it holds: the known ones are saved, and
	// the run doesn't pass for complete.
	e.eng.unlisted = errors.New("too many connections")
	r, err = e.m.RunNow(ctx, Apps, "test", nil)
	if err == nil || !strings.Contains(err.Error(), "too many connections") {
		t.Fatalf("%v %+v", err, r.Items)
	}
	if it := r.item("pg-acme.production.db-db.dump.pfyb"); it == nil || it.Error != "" {
		t.Errorf("the known database wasn't saved: %+v", r.Items)
	}
}

func TestStackFolderNames(t *testing.T) {
	b := Backupable{Volumes: map[string]string{"data": "p_data", "./data": "/d/compose/x/data", "./data/more": "/d/compose/x/data/more"}}
	for in, want := range map[string]string{"data/a.db": "p_data a.db", "./data/a.db": "/d/compose/x/data a.db", "./data/more/sub/a.db": "/d/compose/x/data/more sub/a.db"} {
		vol, file, err := b.SQLite(in)
		if err != nil || vol+" "+file != want {
			t.Errorf("%s: %s %s %v", in, vol, file, err)
		}
	}
	seen := map[string]string{}
	for _, v := range []string{"data", "./data", "./data/more", "data.more", "../data", "./my-data"} {
		f := volumeFile("a.b.c", v)
		if strings.Contains(f, "/") || seen[f] != "" {
			t.Errorf("%s: %s, also %s", v, f, seen[f])
		}
		seen[f] = v
	}
}
