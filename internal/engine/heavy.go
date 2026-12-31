package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"boatyard/internal/load"
	"boatyard/internal/ops"
	"boatyard/internal/spec"
)

// What keeps heavy work from taking the server down (see package load).

// heavyAtOnce is how many heavy jobs may run together: one, or two on a
// server with plenty of both CPU and memory. BOATYARD_HEAVY_JOBS says
// otherwise.
func heavyAtOnce() int {
	if n, err := strconv.Atoi(os.Getenv("BOATYARD_HEAVY_JOBS")); err == nil && n > 0 {
		return n
	}
	if runtime.NumCPU() >= 8 && load.Memory() >= 15<<30 {
		return 2
	}
	return 1
}

// Line is where heavy jobs take turns.
func (e *Engine) Line() *load.Line { return e.main.line }

// Heavy waits until a build, a restore or the like may run. The job uses the
// context it returns, and calls leave at its end. It must not hold anything
// another heavy job may need while it waits here.
func (e *Engine) Heavy(ctx context.Context, rep *ops.Reporter, what string) (_ context.Context, leave func(), err error) {
	waited := time.Time{}
	ctx, leave, err = e.main.line.Enter(ctx, what, 0, func(running string) {
		waited = time.Now()
		rep.Logf("waiting for its turn: the %s runs now, and heavy jobs run one after another so that the server stays responsive", running)
	})
	if err == nil && !waited.IsZero() {
		rep.Logf("its turn after %s", time.Since(waited).Round(time.Second))
	}
	return ctx, leave, err
}

// Protect puts builds and restore drills in a control group of their own, and
// watches over them until ctx ends. Without one (not root, old control groups)
// heavy jobs still take turns.
func (e *Engine) Protect(ctx context.Context) {
	e = e.main
	go load.Protect(ctx, e.log)
	driver := ""
	if in, err := e.docker.Info(ctx, client.InfoOptions{}); err == nil {
		driver = in.Info.CgroupDriver
	}
	mem, _ := strconv.ParseUint(os.Getenv("BOATYARD_BUILD_MEMORY_MB"), 10, 32)
	box, err := load.NewBox(ctx, driver, mem<<20)
	if err != nil {
		e.log.Info("builds run without a limit on memory and CPU", "why", err)
	} else {
		e.log.Info("builds and restore drills are limited", "memory", humanBytes(int64(box.Memory)), "at_once", heavyAtOnce())
	}
	e.box.Store(box)
	go (&load.Guard{Line: e.line, Box: box, Log: e.log}).Run(ctx)
}

// boxed is the control group for what heavy jobs run, or an empty one.
func (e *Engine) boxed() *load.Box {
	if b := e.main.box.Load(); b != nil {
		return b
	}
	return &load.Box{}
}

// boxArgs puts a docker build or run there.
func (e *Engine) boxArgs() []string {
	if p := e.boxed().Parent; p != "" {
		return []string{"--cgroup-parent", p}
	}
	return nil
}

// nameBuildMemory says that a build failed for lack of memory, when it did:
// its own output often says no more than "Killed".
func (e *Engine) nameBuildMemory(err *error) func() {
	box := e.boxed()
	was := box.Killed()
	return func() {
		if *err != nil && !errors.Is(*err, context.Canceled) && box.Killed() > was {
			if n, short := box.Limit(); short {
				*err = fmt.Errorf("%w: the build needs more memory than the rest of the server leaves it now (%s). It was ended so that nothing else goes down. Stop something, give an app a memory limit, or build elsewhere and deploy the image", *err, humanBytes(int64(n)))
				return
			}
			*err = fmt.Errorf("%w: the build needs more memory than builds may use together on this server (%s). BOATYARD_BUILD_MEMORY_MB in Boatyard's settings file changes that", *err, humanBytes(int64(box.Memory)))
		}
	}
}

// proxyShare keeps CPU and memory for the proxy: every site and the panel
// are behind it.
func proxyShare() container.Resources {
	return container.Resources{CPUShares: load.ProxyShares, MemoryReservation: load.ProxyMemory()}
}

// drillShares is a drill's CPU weight against a build's 1024, in the control
// group both are in, or against every service's where there is none.
const drillShares = 64

// ErrDrillMemory: a drill's database needed more memory than drills get here.
// That says nothing about the backup.
var ErrDrillMemory = errors.New("this server has too little memory to try this backup")

func (e *Engine) drillShare() container.Resources {
	r := container.Resources{CPUShares: drillShares, CgroupParent: e.boxed().Parent}
	if n := load.DrillMemory(); n > 0 {
		r.Memory, r.MemorySwap = n, n
	}
	return r
}

// drillFlags start a database that is thrown away: what they save is work
// that only matters after a crash.
func drillFlags(engine string) []string {
	switch engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		return []string{"--skip-log-bin", "--innodb-flush-log-at-trx-commit=0", "--innodb-doublewrite=0"}
	case spec.EnginePostgres:
		return []string{"postgres", "-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off",
			"-c", "wal_level=minimal", "-c", "max_wal_senders=0", "-c", "autovacuum=off"}
	}
	return nil
}

// standStill pauses a drill's container whenever the drill has to wait.
func (e *Engine) standStill(ctx context.Context, id string) (end func()) {
	bg := context.WithoutCancel(ctx)
	do := func(what string, fn func(context.Context) error) func() {
		return func() {
			ctx, cancel := context.WithTimeout(bg, time.Minute)
			defer cancel()
			if err := fn(ctx); err != nil {
				e.log.Warn(what+" the restore drill", "err", err)
			}
		}
	}
	return load.QuietOf(ctx).Attach(
		do("pause", func(ctx context.Context) error {
			_, err := e.docker.ContainerPause(ctx, id, client.ContainerPauseOptions{})
			return err
		}),
		do("resume", func(ctx context.Context) error {
			_, err := e.docker.ContainerUnpause(ctx, id, client.ContainerUnpauseOptions{})
			return err
		}))
}

func (e *Engine) outOfMemory(ctx context.Context, id string) bool {
	in, err := e.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	return err == nil && in.Container.State != nil && in.Container.State.OOMKilled
}

var errDrillGone = errors.New("the drill's database ended before the restore did")

// whileRuns is ctx until a drill's container ends.
func (e *Engine) whileRuns(ctx context.Context, id string) (context.Context, func()) {
	run, cancel := context.WithCancelCause(ctx)
	go func() {
		wait := e.docker.ContainerWait(run, id, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
		select {
		case <-wait.Result:
		case <-wait.Error: // Docker restarts, or run is over
			return
		case <-run.Done():
			return
		}
		// What ran in it says why, as a rule; MongoDB's may start again.
		select {
		case <-time.After(20 * time.Second):
		case <-run.Done():
			return
		}
		if in, err := e.docker.ContainerInspect(run, id, client.ContainerInspectOptions{}); err == nil && in.Container.State != nil && !in.Container.State.Running {
			cancel(errDrillGone)
		}
	}()
	return run, func() { cancel(nil) }
}
