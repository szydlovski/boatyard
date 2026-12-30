package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"boatyard/internal/backup"
	"boatyard/internal/engine"
	"boatyard/internal/ops"
)

func TestAutoUpdateWaitsForDrill(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()
	m, err := backup.New(s.st, nil, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.backups = m
	s.version = "0.9.0"
	oldU, oldC := selfUpdatable, checkRelease
	t.Cleanup(func() { selfUpdatable, checkRelease = oldU, oldC })
	selfUpdatable = func() (bool, string) { return true, "" }
	checkRelease = func(*Server, context.Context) ReleaseInfo {
		return ReleaseInfo{Current: "0.9.0", Latest: "1.0.0", Available: true}
	}
	at := time.Date(2026, 12, 13, 4, 5, 0, 0, time.Local)

	// Off: nothing happens.
	s.autoUpdateTick(ctx, at)
	if _, st := s.autoUpdate(ctx); st.Day != "" {
		t.Fatalf("decided while off: %+v", st)
	}
	if err := s.st.SetSetting(ctx, keyAutoUpdate, []byte(`{"enabled":true,"hour":4}`)); err != nil {
		t.Fatal(err)
	}
	s.autoUpdateTick(ctx, at.Add(-time.Hour)) // not the hour
	if _, st := s.autoUpdate(ctx); st.Day != "" {
		t.Fatalf("decided outside the hour: %+v", st)
	}
	// No drill has run: the update waits, and says why.
	s.autoUpdateTick(ctx, at)
	_, st := s.autoUpdate(ctx)
	if st.State != "waiting" || st.Version != "1.0.0" || st.Message != "no restore drill has run yet" || st.Day != "2026-12-13" {
		t.Fatalf("status %+v", st)
	}
	// Once a day.
	checkRelease = func(*Server, context.Context) ReleaseInfo { t.Fatal("checked twice in a day"); return ReleaseInfo{} }
	s.autoUpdateTick(ctx, at.Add(10*time.Minute))

	// Development builds don't update themselves.
	checkRelease = func(*Server, context.Context) ReleaseInfo {
		return ReleaseInfo{Current: "dev", Latest: "1.0.0", Available: true, DevBuild: true}
	}
	s.autoUpdateTick(ctx, at.Add(24*time.Hour))
	if _, st := s.autoUpdate(ctx); st.State != "current" {
		t.Fatalf("dev build: %+v", st)
	}
}

func TestUpdateRequest(t *testing.T) {
	for _, tc := range []struct{ ctype, body, release, url string }{
		{"", "", "latest", ""},
		{"application/json", "", "latest", ""},
		{"application/json", "{}", "latest", ""},
		{"application/json", `{"release":"v1.2.0"}`, "v1.2.0", ""},
		{"application/json", `{"url":"https://x/boatyard-server"}`, "", "https://x/boatyard-server"},
	} {
		r := httptest.NewRequest("POST", "/api/v1/system/update", strings.NewReader(tc.body))
		if tc.ctype != "" {
			r.Header.Set("Content-Type", tc.ctype)
		}
		req, up, err := updateRequest(r)
		if err != nil || req == nil || up != nil || req.Release != tc.release || req.URL != tc.url {
			t.Errorf("%q %q: got %+v %v %v", tc.ctype, tc.body, req, up, err)
		}
	}
	// A binary upload passes through untouched.
	r := httptest.NewRequest("POST", "/api/v1/system/update", strings.NewReader("\x7fELF..."))
	r.Header.Set("Content-Type", "application/octet-stream")
	req, up, err := updateRequest(r)
	if err != nil || req != nil {
		t.Fatalf("upload: %+v %v", req, err)
	}
	if b, _ := io.ReadAll(up); string(b) != "\x7fELF..." {
		t.Errorf("upload body %q", b)
	}
}

// An outdated shared Postgres server is replaced in the quiet hour, while
// nothing else runs, and not again after a failure on the same version.
func TestSharedPostgresReplacedAtQuietHour(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()
	s.version = "2.4.0"
	s.runner = ops.NewRunner(s.st, ops.NewHub(), s.log)
	oldO, oldR := sharedPGOutdated, refreshSharedPG
	t.Cleanup(func() { sharedPGOutdated, refreshSharedPG = oldO, oldR })
	outdated, runs, result := true, 0, error(nil)
	sharedPGOutdated = func(*Server, context.Context) bool { return outdated }
	refreshSharedPG = func(*Server) ops.Job {
		return func(context.Context, *ops.Reporter) error { runs++; return result }
	}
	at := time.Date(2026, 12, 29, 4, 5, 0, 0, time.Local)
	tick := func(at time.Time, want int, what string) {
		t.Helper()
		s.sharedPGTick(ctx, at)
		s.runner.Wait()
		if runs != want {
			t.Fatalf("%s: %d runs, want %d", what, runs, want)
		}
	}
	tick(at.Add(-time.Hour), 0, "another hour")
	release := make(chan struct{})
	if _, err := s.runner.Start(ctx, ops.Request{ServiceID: "svc", Kind: "deploy"}, func(context.Context, *ops.Reporter) error { <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	s.sharedPGTick(ctx, at)
	close(release)
	s.runner.Wait()
	if runs != 0 {
		t.Fatal("replaced it during a deploy")
	}
	s.saveAutoUpdateStatus(ctx, AutoUpdateStatus{Day: "2026-12-29", State: "installing"})
	tick(at, 0, "Boatyard is being updated")
	s.saveAutoUpdateStatus(ctx, AutoUpdateStatus{})
	result = engine.ErrSharedPGBusy
	tick(at, 1, "the quiet hour")
	result = errors.New("no")
	tick(at, 2, "again after it was busy")
	tick(at.Add(24*time.Hour), 2, "after a failure")
	s.version = "2.4.1"
	result = nil
	tick(at.Add(48*time.Hour), 3, "the next version")
	outdated = false
	tick(at.Add(72*time.Hour), 3, "up to date")
}
