package api

import (
	"context"
	"errors"
	"time"

	"boatyard/internal/engine"
	"boatyard/internal/ops"
)

// The shared Postgres server serves every shared database, so replacing its
// container (engine/sharedpgswap.go) cuts all of them off for a few seconds.
// That happens once after an update that needs it, in the hour picked for
// automatic updates, whether those are on or not, and only while nothing else
// runs.

const (
	sharedPGLock = "shared-postgres"
	// keySharedPGFailed is the version whose replacement failed: trying
	// again every night would cut the databases off every night.
	keySharedPGFailed = "sharedPostgres.replaceFailed"
)

// refreshSharedPG is the engine's part (a variable for tests).
var refreshSharedPG = func(s *Server) ops.Job { return s.eng.RefreshSharedPG }

// sharedPGOutdated asks the engine (a variable for tests).
var sharedPGOutdated = func(s *Server, ctx context.Context) bool { return s.eng.SharedPGOutdated(ctx) }

// sharedPGDue says whether the server is going to be replaced, and from which
// hour on.
func (s *Server) sharedPGDue(ctx context.Context) (hour int, due bool) {
	c, _ := s.autoUpdate(ctx)
	if b, err := s.st.Setting(ctx, keySharedPGFailed); err == nil && string(b) == s.version {
		return c.Hour, false
	}
	return c.Hour, sharedPGOutdated(s, ctx)
}

// sharedPGTick replaces an outdated shared server at the quiet hour.
func (s *Server) sharedPGTick(ctx context.Context, now time.Time) {
	c, st := s.autoUpdate(ctx)
	if now.Hour() != c.Hour || st.State == "installing" && st.Day == now.Format("2006-01-02") {
		return // not the hour, or Boatyard itself is being replaced
	}
	if s.runner.Running() > 0 || (s.backups != nil && s.backups.Busy()) {
		return // try again at the next tick
	}
	if _, due := s.sharedPGDue(ctx); due {
		s.startSharedPG(ctx, refreshSharedPG(s))
	}
}

// startSharedPG runs job, which may restart the shared server, as an operation.
func (s *Server) startSharedPG(ctx context.Context, job ops.Job) {
	if _, err := s.runner.Start(ctx, ops.Request{Lock: sharedPGLock, Target: "Shared Postgres", Kind: "restart", Actor: "Boatyard"},
		func(ctx context.Context, rep *ops.Reporter) error {
			err := job(ctx, rep)
			if errors.Is(err, engine.ErrSharedPGBusy) {
				rep.Logf("%v; Boatyard tries again later", err)
				return nil
			}
			if err != nil {
				_ = s.st.KeepSetting(context.WithoutCancel(ctx), keySharedPGFailed, []byte(s.version))
			}
			return err
		}); err != nil {
		s.log.Warn("replace the shared Postgres container", "err", err)
	}
}
