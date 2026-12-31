package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"boatyard/internal/engine"
	"boatyard/internal/load"
	"boatyard/internal/spec"
)

func (f *fakeEngine) DrillDatabase(_ context.Context, d *spec.DB, r io.Reader, _ io.Writer) (engine.DrillResult, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return engine.DrillResult{}, err
	}
	if !bytes.HasPrefix(b, []byte("PGDMP ")) {
		return engine.DrillResult{}, errors.New("pg_restore: not an archive")
	}
	if d == nil || d.Version != "17" {
		return engine.DrillResult{}, errors.New("wrong version")
	}
	return engine.DrillResult{Tables: 3, Rows: 42}, nil
}

func (f *fakeEngine) DrillVolume(_ context.Context, r io.Reader) (engine.DrillResult, error) {
	if err := verifyTarGz(r); err != nil {
		return engine.DrillResult{}, err
	}
	return engine.DrillResult{Files: 1, Bytes: 4096}, nil
}

func TestRestoreDrill(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	// Nothing backed up yet: nothing to drill, and updates aren't held up.
	d, err := e.m.RunDrill(ctx, "test")
	if d.State != "empty" {
		t.Fatalf("empty drill: %+v %v", d, err)
	}
	if ok, why := e.m.DrillGate(ctx); !ok {
		t.Fatalf("gate closed with nothing to drill: %s", why)
	}

	if _, err := e.m.RunNow(ctx, System, "test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, Volumes: []string{"uploads"}}); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err = e.m.RunDrill(ctx, "test")
	if err != nil {
		t.Fatalf("drill: %v %+v", err, d)
	}
	if len(d.Checks) != 3 {
		t.Fatalf("checks %+v", d.Checks)
	}
	for _, c := range d.Checks {
		if c.State != "passed" || c.Source != "local" || c.Result == "" {
			t.Fatalf("check %+v", c)
		}
	}
	if !strings.Contains(d.Checks[0].Result, "1 projects, 2 services") {
		t.Fatalf("data check: %q", d.Checks[0].Result)
	}
	if ok, why := e.m.DrillGate(ctx); !ok {
		t.Fatalf("gate closed after a pass: %s", why)
	}

	// A damaged copy fails the drill, and the gate closes.
	var dump string
	for _, it := range run.Items {
		if it.Kind == "postgres" {
			dump = filepath.Join(e.m.runDir(Apps, run.ID), it.Name)
		}
	}
	b, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(dump, b, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err = e.m.RunDrill(ctx, "test")
	if err == nil || d.State != "failed" {
		t.Fatalf("damaged dump passed: %+v", d)
	}
	if ok, _ := e.m.DrillGate(ctx); ok {
		t.Fatal("gate open after a failed drill")
	}
	drills, _ := e.m.Drills(ctx)
	if len(drills) != 3 || drills[0].ID < drills[1].ID {
		t.Fatalf("history %+v", drills)
	}
}

func TestDrillGateExpires(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.saveDrill(ctx, Drill{ID: "20200101-000000", State: "passed", FinishedAt: time.Now().Add(-9 * 24 * time.Hour)})
	if ok, why := e.m.DrillGate(ctx); ok || !strings.Contains(why, "9 days") {
		t.Fatalf("stale pass: %v %q", ok, why)
	}
}

func TestDrillDue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sun5 := time.Date(2026, 12, 13, 5, 10, 0, 0, time.Local) // a Sunday
	if !e.m.drillDue(ctx, sun5) {
		t.Fatal("not due on Sunday 05:00")
	}
	if e.m.drillDue(ctx, sun5.Add(time.Hour)) || e.m.drillDue(ctx, sun5.Add(-24*time.Hour)) {
		t.Fatal("due at the wrong time")
	}
	e.m.saveDrill(ctx, Drill{ID: "x", Trigger: "schedule", State: "passed", StartedAt: sun5})
	if e.m.drillDue(ctx, sun5.Add(10*time.Minute)) {
		t.Fatal("due twice in a day")
	}
	if _, err := e.m.SetDrillConfig(ctx, DrillConfig{Weekday: 7}); err == nil {
		t.Fatal("accepted weekday 7")
	}
}

// blockingDrills restores until its context ends.
type blockingDrills struct {
	*fakeEngine
	began chan struct{}
}

func (b *blockingDrills) DrillDatabase(ctx context.Context, _ *spec.DB, r io.Reader, _ io.Writer) (engine.DrillResult, error) {
	close(b.began)
	<-ctx.Done()
	_, err := r.Read(make([]byte, 1))
	return engine.DrillResult{}, err
}

func TestStopDrill(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if err := e.m.StopDrill(); !errors.Is(err, ErrNoDrill) {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.RunNow(ctx, Apps, "test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.RunDrill(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	b := &blockingDrills{fakeEngine: e.eng, began: make(chan struct{})}
	e.m.eng = b
	ended := make(chan Drill, 1)
	e.m.OnDrill = func(d Drill) { ended <- d }
	if _, err := e.m.StartDrill("test"); err != nil {
		t.Fatal(err)
	}
	<-b.began
	e.m.EndDrill(10 * time.Second) // as on shutdown; StopDrill is its first half
	if e.m.Drilling() != "" {
		t.Error("it didn't wait for the end")
	}
	select {
	case d := <-ended:
		if d.State != "stopped" || len(d.Checks) != 0 {
			t.Errorf("%+v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it goes on")
	}
	if ok, why := e.m.DrillGate(ctx); !ok {
		t.Error("a stopped drill holds updates up:", why)
	}
	if e.m.Drilling() != "" {
		t.Error("still running")
	}
}

func TestADrillWaitsForABuild(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.Line = load.NewLine(1)
	if _, err := e.m.RunNow(ctx, System, "test", nil); err != nil {
		t.Fatal(err)
	}
	_, leave, err := e.m.Line.Enter(ctx, "build", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan Drill, 1)
	e.m.OnDrill = func(d Drill) { ended <- d }
	if _, err := e.m.StartDrill("test"); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-ended:
		t.Fatalf("it ran beside a build: %+v", d)
	case <-time.After(300 * time.Millisecond):
	}
	leave()
	if d := <-ended; d.State != "passed" {
		t.Errorf("%+v", d)
	}
}

func TestADrillCutOffByARestart(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.saveDrill(ctx, Drill{ID: "20261227-040000.000", Trigger: "schedule", State: "running", StartedAt: time.Now()})
	m, err := New(e.m.st, e.m.eng, e.m.dataDir, e.m.log)
	if err != nil {
		t.Fatal(err)
	}
	if ds, _ := m.Drills(ctx); len(ds) != 1 || ds[0].State != "stopped" || ds[0].FinishedAt.IsZero() {
		t.Errorf("%+v", ds)
	}
}

// crowdedDrills has no memory for the first database, because a build is on.
type crowdedDrills struct {
	*fakeEngine
	build func() // begins one, which ends a little later
	tries int
}

func (c *crowdedDrills) DrillDatabase(ctx context.Context, d *spec.DB, r io.Reader, log io.Writer) (engine.DrillResult, error) {
	if c.tries++; c.tries == 1 {
		c.build()
		return engine.DrillResult{}, engine.ErrDrillMemory
	}
	return c.fakeEngine.DrillDatabase(ctx, d, r, log)
}

func TestADrillThatGaveWayTriesAgain(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.Line = load.NewLine(1)
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.RunNow(ctx, Apps, "test", nil); err != nil {
		t.Fatal(err)
	}
	c := &crowdedDrills{fakeEngine: e.eng}
	c.build = func() {
		_, leave, err := e.m.Line.Enter(ctx, "build", 0, nil)
		if err != nil {
			t.Error(err)
			return
		}
		time.AfterFunc(100*time.Millisecond, leave)
	}
	e.m.eng = c
	d, err := e.m.RunDrill(ctx, "test")
	if err != nil || d.State != "passed" || len(d.Checks) != 1 || d.Checks[0].State != "passed" || c.tries != 2 {
		t.Errorf("%+v %v after %d tries", d, err, c.tries)
	}
}

// smallServer has too little disk for a database.
type smallServer struct {
	*fakeEngine
	asked int64
}

func (s *smallServer) DatabaseSize(context.Context, string, *spec.DB, string) (int64, error) {
	return 7 << 30, nil
}

func (s *smallServer) DrillRoom(_ context.Context, n int64, _ bool) error {
	s.asked = n
	return engine.ErrDrillDisk
}

func (s *smallServer) DrillDatabase(context.Context, *spec.DB, io.Reader, io.Writer) (engine.DrillResult, error) {
	return engine.DrillResult{}, errors.New("it was started")
}

func TestADrillLeavesOutWhatDoesNotFit(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	s := &smallServer{fakeEngine: e.eng}
	e.m.eng = s
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	r, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil || r.Items[0].Unpacked != 7<<30 {
		t.Fatalf("%+v %v", r.Items, err)
	}
	if n := e.m.RestoredSize(ctx, r.ID, r.Items[0].Name); n != 7<<30 {
		t.Errorf("RestoredSize %d", n)
	}
	d, err := e.m.RunDrill(ctx, "test")
	if err != nil || d.State != "passed" || d.Untried != 1 || d.Checks[0].State != "skipped" || s.asked != 7<<30 {
		t.Errorf("no disk: %+v %v", d, err)
	}

	// Disk, but no memory, however long it waits.
	defer func(d time.Duration) { drillMemoryPatience = d }(drillMemoryPatience)
	drillMemoryPatience = 10 * time.Millisecond
	e.m.eng = &struct{ *fakeEngine }{e.eng}
	asked := 0
	e.m.memory = func() (uint64, uint64) { asked++; return 800 << 20, 300 << 20 }
	d, err = e.m.RunDrill(ctx, "test")
	if err != nil || d.Untried != 1 || !strings.Contains(d.Checks[0].Error, "300") || asked < 2 {
		t.Errorf("no memory: %+v %v, asked %d times", d, err, asked)
	}
	// It comes in time.
	e.m.memory = func() (uint64, uint64) { return 800 << 20, 900 << 20 }
	if d, err = e.m.RunDrill(ctx, "test"); err != nil || d.Untried != 0 || d.Checks[0].State != "passed" {
		t.Errorf("memory: %+v %v", d, err)
	}
}
