package load

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Pressure is how much of the last ten seconds programs spent waiting, in
// percent: Some while others went on, Full while nothing did.
type Pressure struct{ Some, Full float64 }

func parsePressure(b string) (p Pressure) {
	for line := range strings.Lines(b) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseFloat(strings.TrimPrefix(f[1], "avg10="), 64)
		switch f[0] {
		case "some":
			p.Some = v
		case "full":
			p.Full = v
		}
	}
	return p
}

// othersPressure is the memory pressure of everything but heavy jobs: all
// services and what the system runs. /proc/pressure would not do: it counts
// the jobs' own waiting, and in a container it shows the whole host's.
func othersPressure(root string) (Pressure, bool) {
	var worst Pressure
	ok := false
	for _, g := range []string{"system.slice", "docker", "user.slice"} {
		b, err := os.ReadFile(filepath.Join(root, g, "memory.pressure"))
		if err != nil {
			continue
		}
		ok = true
		p := parsePressure(string(b))
		worst.Some, worst.Full = max(worst.Some, p.Some), max(worst.Full, p.Full)
	}
	return worst, ok
}

const (
	// Others wait this much for memory: heavy jobs stand still.
	tightSome, tightFull = 30, 10
	// And this little: they go on.
	calmSome, calmFull = 10, 3

	guardEvery = 5 * time.Second
	fitEvery   = time.Second
	// Drills stand still at once, builds when that hasn't helped by then.
	buildsAfter = 15 * time.Second
	// Nothing stands still for longer than holdMost at a time, and then gets
	// breath: a job ends one day also on a server that is always tight.
	holdMost = time.Minute
	breath   = 30 * time.Second
)

// Guard limits heavy jobs to the memory that everything else leaves, and
// holds them still while the rest of the server is short of memory anyway.
type Guard struct {
	Line *Line
	Box  *Box
	Log  *slog.Logger

	read func() (Pressure, bool)

	tight  bool
	held   time.Time // since when jobs stand still, zero while they run
	thawed time.Time // when they last went on
	frozen bool      // builds too
}

// Run watches until ctx ends.
func (g *Guard) Run(ctx context.Context) {
	if g.read == nil {
		g.read = func() (Pressure, bool) { return othersPressure(cgroupRoot) }
	}
	t := time.NewTicker(guardEvery)
	defer t.Stop()
	fit := time.NewTicker(fitEvery)
	defer fit.Stop()
	room := spare(Memory())
	for {
		select {
		case <-ctx.Done():
			g.release(time.Now())
			g.Box.Relax()
			return
		case <-fit.C:
			if g.Line.Busy() {
				g.Box.Fit(meminfo("MemAvailable"), room)
			} else {
				g.Box.Relax()
			}
		case now := <-t.C:
			g.tick(now)
		}
	}
}

func (g *Guard) tick(now time.Time) {
	if !g.Line.Busy() && !g.tight {
		return
	}
	p, ok := g.read()
	if !ok {
		return
	}
	was := g.tight
	switch {
	case p.Some >= tightSome || p.Full >= tightFull:
		g.tight = true
	case p.Some < calmSome && p.Full < calmFull:
		g.tight = false
	}
	if g.tight != was {
		if g.tight {
			g.Log.Warn("the server is short of memory: heavy jobs wait", "waiting", p.Some, "stalled", p.Full, "running", g.Line.Running())
		} else {
			g.Log.Info("the server has memory again: heavy jobs go on")
		}
	}
	switch {
	case !g.tight:
		g.release(now)
	case g.held.IsZero():
		if now.Sub(g.thawed) >= breath {
			g.held = now
			g.Line.Hold(true)
		}
	case now.Sub(g.held) >= holdMost:
		g.release(now)
	case now.Sub(g.held) >= buildsAfter && !g.frozen:
		if err := g.Box.Freeze(true); err != nil {
			g.Log.Warn("could not hold builds still", "err", err)
		} else {
			g.frozen = true
		}
	}
}

func (g *Guard) release(now time.Time) {
	if g.held.IsZero() {
		return
	}
	if g.frozen {
		if err := g.Box.Freeze(false); err != nil {
			g.Log.Warn("could not let builds go on", "err", err)
			return // tried again in a moment
		}
	}
	g.held, g.frozen, g.thawed = time.Time{}, false, now
	g.Line.Hold(false)
}
