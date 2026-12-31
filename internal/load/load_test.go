package load

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestHeavyJobsRunOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLine(1)
		ctx, leave, err := l.Enter(t.Context(), "build a", 0, func(string) { t.Error("the first one waits") })
		if err != nil {
			t.Fatal(err)
		}
		// Part of a job that has its turn: no second wait.
		if _, _, err := l.Enter(ctx, "build in a", 0, func(string) { t.Error("a job waits for itself") }); err != nil {
			t.Fatal(err)
		}
		behind, done := "", false
		go func() {
			_, leave, _ := l.Enter(t.Context(), "restore b", 0, func(s string) { behind = s })
			done = true
			leave()
		}()
		synctest.Wait()
		if done || behind != "build a" || !slices.Equal(l.Waiting(), []string{"restore b"}) {
			t.Fatalf("done %v, behind %q, waiting %v", done, behind, l.Waiting())
		}
		leave()
		leave() // twice does no harm
		synctest.Wait()
		if !done || l.Busy() {
			t.Fatalf("done %v, busy %v", done, l.Busy())
		}
	})
}

func TestAWaitEndsWithItsContextOrPatience(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLine(1)
		_, leave, _ := l.Enter(t.Context(), "build", 0, nil)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, _, err := l.Enter(ctx, "cancelled", 0, nil); err == nil {
			t.Error("a cancelled wait gives a turn")
		}
		if len(l.Waiting()) != 0 {
			t.Error("a cancelled job still waits", l.Waiting())
		}
		at := time.Now()
		_, leave2, err := l.Enter(t.Context(), "backup", 30*time.Minute, nil)
		if err != nil || time.Since(at) != 30*time.Minute {
			t.Errorf("%v after %s", err, time.Since(at))
		}
		// The backup is one too many: the next one waits for both.
		leave()
		if in := l.Running(); !slices.Equal(in, []string{"backup"}) {
			t.Error(in)
		}
		leave2()
	})
}

func TestADrillStandsStillForAnythingHeavy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLine(1)
		q := l.Quiet()
		if err := q.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		var did []string
		detach := q.Attach(func() { time.Sleep(time.Second); did = append(did, "pause") }, func() { did = append(did, "resume") })
		at := time.Now()
		_, leave, _ := l.Enter(t.Context(), "build", 0, func(string) { t.Error("a build waits for a drill") })
		if time.Since(at) != 0 {
			t.Error("a build waits until the drill is paused")
		}
		time.Sleep(2 * time.Second)
		l.Hold(true)
		leave()
		synctest.Wait()
		if !slices.Equal(did, []string{"pause"}) {
			t.Error("while memory is short:", did)
		}
		l.Hold(false)
		synctest.Wait()
		if !slices.Equal(did, []string{"pause", "resume"}) {
			t.Error(did)
		}
		// Detached while it stands still: what was paused goes on.
		l.Hold(true)
		time.Sleep(2 * time.Second)
		detach()
		l.Hold(false)
		synctest.Wait()
		if !slices.Equal(did, []string{"pause", "resume", "pause", "resume"}) {
			t.Error(did)
		}
		q.Done()
		if l.Busy() {
			t.Error("busy after the drill")
		}
	})
}

func TestGuard(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"cgroup.freeze"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("0"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := NewLine(1)
	_, leave, _ := l.Enter(t.Context(), "build", 0, nil)
	defer leave()
	p := Pressure{}
	g := &Guard{Line: l, Box: &Box{dir: dir}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), read: func() (Pressure, bool) { return p, true }}
	now := time.Now()
	// look goes on for d and says how builds and drills are then.
	look := func(d time.Duration) string {
		for end := now.Add(d); now.Before(end); {
			now = now.Add(guardEvery)
			g.tick(now)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "cgroup.freeze"))
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.held {
			return "held " + string(b)
		}
		return "free " + string(b)
	}
	for _, s := range []struct {
		p    Pressure
		d    time.Duration
		want string
	}{
		{Pressure{5, 1}, time.Minute, "free 0"},
		{Pressure{100, 40}, 5 * time.Second, "held 0"}, // as measured on a server that hung
		{Pressure{100, 40}, 15 * time.Second, "held 1"},
		{Pressure{20, 5}, 5 * time.Second, "held 1"},    // less, but not calm yet
		{Pressure{100, 40}, 40 * time.Second, "free 0"}, // breath
		{Pressure{100, 40}, 50 * time.Second, "held 1"},
		{Pressure{2, 0}, 5 * time.Second, "free 0"},
	} {
		p = s.p
		if got := look(s.d); got != s.want {
			t.Errorf("after %s of %v: %s, want %s", s.d, s.p, got, s.want)
		}
	}
}

func TestPressureOfOthers(t *testing.T) {
	root := t.TempDir()
	if _, ok := othersPressure(root); ok {
		t.Error("a pressure without any file")
	}
	for g, s := range map[string]string{
		"system.slice":       "some avg10=100.00 avg60=100.00 avg300=92.35 total=1\nfull avg10=39.47 avg60=40.10 avg300=36.04 total=1\n",
		"boatyardjobs.slice": "some avg10=100.00 avg60=0 avg300=0 total=0\nfull avg10=99.00 avg60=0 avg300=0 total=0\n",
	} {
		_ = os.MkdirAll(filepath.Join(root, g), 0o700)
		_ = os.WriteFile(filepath.Join(root, g, "memory.pressure"), []byte(s), 0o600)
	}
	if p, ok := othersPressure(root); !ok || p != (Pressure{100, 39.47}) {
		t.Error(p, ok)
	}
}

func TestShares(t *testing.T) {
	const gib = 1 << 30
	for total, want := range map[uint64]uint64{1 * gib: 768 << 20, 4 * gib: 4 * gib * 6 / 10} {
		if got := jobsMemory(total); got != want {
			t.Errorf("%d: %d, want %d", total, got, want)
		}
	}
	var sum uint64
	for _, s := range essentials {
		sum += scaled(s.memory, 4*gib)
	}
	if sum > 4*gib/8 {
		t.Errorf("the essentials keep %d MiB of 4 GiB", sum>>20)
	}
	if scaled(100, gib/2) != 25<<20 || scaled(100, 64*gib) != 100<<20 {
		t.Error(scaled(100, gib/2), scaled(100, 64*gib))
	}
	for in, want := range map[string]string{
		"0::/system.slice/boatyard.service\n":              "boatyard.service",
		"0::/user.slice/user-0.slice/session-1.scope\n":    "",
		"4:memory:/x\n0::/system.slice/docker-abc.scope\n": "",
		"0::/system.slice/a.service/inner\n":               "",
	} {
		if got := unitOf(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestAdoptLimitsBuildsOutsideTheBox(t *testing.T) {
	root := t.TempDir()
	b := &Box{Memory: 1 << 30, dir: root, strays: []string{filepath.Join(root, "system.slice:docker:*")}}
	step := filepath.Join(root, "system.slice:docker:abc")
	other := filepath.Join(root, "docker-abc.scope")
	_ = os.WriteFile(filepath.Join(root, "cgroup.freeze"), nil, 0o600)
	for _, d := range []string{step, other} {
		_ = os.Mkdir(d, 0o700)
		for _, f := range []string{"memory.max", "cpu.weight", "cgroup.freeze"} {
			_ = os.WriteFile(filepath.Join(d, f), nil, 0o600)
		}
	}
	read := func(p ...string) string { b, _ := os.ReadFile(filepath.Join(p...)); return string(b) }
	defer b.Adopt(t.Context())()
	for end := time.Now().Add(5 * time.Second); read(step, "cpu.weight") == "" && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if err := b.Freeze(true); err != nil {
		t.Fatal(err)
	}
	if m, w, f := read(step, "memory.max"), read(step, "cpu.weight"), read(step, "cgroup.freeze"); m != "1073741824" || w != "10" || f != "1" {
		t.Error(m, w, f)
	}
	if m := read(other, "memory.max"); m != "" {
		t.Error("a service's container got a build's limits:", m)
	}
}

func TestTheBoxFitsWhatOthersLeave(t *testing.T) {
	dir := t.TempDir()
	put := func(name, v string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const mb = 1 << 20
	b := &Box{Memory: 2000 * mb, dir: dir}
	put("memory.max", "max") // the kernel makes it
	put("memory.current", strconv.Itoa(700*mb))
	put("memory.stat", "anon 1\nactive_file "+strconv.Itoa(150*mb)+"\ninactive_file "+strconv.Itoa(50*mb)+"\n")
	for _, c := range []struct {
		name            string
		available, want int
	}{
		{"plenty: the usual limit", 4000, 2000},
		{"what is left, less the spare", 1000, 500 + 1000 - 200},
		{"into the spare: no more than now", 150, 500},
		{"through half of it: give back", 80, 500 + 80 - 200},
	} {
		b.Fit(uint64(c.available)*mb, 200*mb)
		raw, _ := os.ReadFile(filepath.Join(dir, "memory.max"))
		if got, _ := strconv.Atoi(string(raw)); got != c.want*mb {
			t.Errorf("%s: %d MiB, want %d", c.name, got/mb, c.want)
		}
		if n, short := b.Limit(); n != uint64(c.want)*mb || short != (c.want < 2000) {
			t.Errorf("%s: Limit says %d %v", c.name, n/mb, short)
		}
	}
	b.Relax()
	if raw, _ := os.ReadFile(filepath.Join(dir, "memory.max")); string(raw) != strconv.Itoa(2000*mb) {
		t.Errorf("relaxed: %s", raw)
	}
	if spare(4<<30) != 256*mb || spare(1<<30) != 128*mb || spare(64<<30) != 1<<30 {
		t.Error("spare")
	}
}
