package backup

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

// When backups run. Each schedule owes one backup a day, from its hour on.
// One that was missed, because Boatyard was off or busy at that hour, is made
// up for as soon as it can be, not a day later.

const (
	// settleFor is how long a missed backup waits after a start, so that the
	// databases it dumps are up again.
	settleFor = 10 * time.Minute
	// A run that broke off as a whole is tried again, but not all day.
	maxTries   = 3
	retryPause = 10 * time.Minute
	// recentRuns covers a day of runs, also a busy one.
	recentRuns = 300
)

// lastSlot is the latest time at or before now that a daily schedule at hour
// had its turn.
func lastSlot(now time.Time, hour int) time.Time {
	at := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if at.After(now) {
		at = time.Date(now.Year(), now.Month(), now.Day()-1, hour, 0, 0, 0, now.Location())
	}
	return at
}

// owes reports whether a schedule at hour, set at since, still has to make
// its latest backup. covers says whether a run saw to what it backs up.
func (m *Manager) owes(runs []Run, hour int, since, now time.Time, covers func(Run) bool) bool {
	slot := lastSlot(now, hour)
	if now.Sub(slot) >= time.Hour { // missed at its hour
		if slot.Before(since) || now.Sub(m.booted) < settleFor {
			return false
		}
	}
	broken := 0
	for _, r := range runs {
		if r.Trigger != "schedule" || r.StartedAt.Before(slot) {
			continue
		}
		if covers(r) {
			return false
		}
		if r.Problem != "" {
			if broken++; broken >= maxTries || now.Sub(r.StartedAt) < retryPause {
				return false
			}
		}
	}
	return true
}

func (r Run) covers(serviceID string) bool {
	return slices.ContainsFunc(r.Items, func(it Item) bool { return it.ServiceID == serviceID })
}

// startDue starts the backups that are owed. One that meets a running
// backup waits for it.
func (m *Manager) startDue(ctx context.Context, now time.Time) {
	if m.lateSelf || m.systemDue(ctx, now) {
		_, err := m.Start(System, "schedule", nil)
		m.lateSelf = errors.Is(err, ErrBusy)
		if err != nil && !m.lateSelf {
			m.log.Error("scheduled backup", "err", err)
		}
	}
	for _, id := range m.appsDue(ctx, now) {
		if m.late[id].IsZero() {
			m.late[id] = now
		}
	}
	if len(m.late) == 0 {
		return
	}
	// The running backup may be the very one that covers them, and a
	// service may have lost its schedule meanwhile.
	runs, err := m.loadRuns(ctx, Apps, "", recentRuns)
	if err != nil {
		return
	}
	cfg, err := m.AppConfig(ctx)
	if err != nil {
		return
	}
	maps.DeleteFunc(m.late, func(id string, at time.Time) bool {
		i := slices.IndexFunc(cfg.Policies, func(p Policy) bool { return p.ServiceID == id && p.Enabled })
		if i < 0 {
			return true
		}
		slot := lastSlot(at, cfg.Policies[i].Hour)
		return slices.ContainsFunc(runs, func(r Run) bool {
			return r.Trigger == "schedule" && !r.StartedAt.Before(slot) && r.covers(id)
		})
	})
	if len(m.late) == 0 {
		return
	}
	due := slices.Sorted(maps.Keys(m.late))
	_, err = m.Start(Apps, "schedule", due)
	if errors.Is(err, ErrBusy) {
		return
	}
	clear(m.late)
	if err != nil {
		m.log.Error("scheduled app backup", "err", err)
	}
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.In(a.Location()).Date()
	return ay == by && am == bm && ad == bd
}

// systemDue reports whether Boatyard's own backup is owed.
func (m *Manager) systemDue(ctx context.Context, now time.Time) bool {
	cfg, err := m.SystemConfig(ctx)
	if err != nil || !cfg.Enabled {
		return false
	}
	runs, err := m.loadRuns(ctx, System, "", recentRuns)
	if err != nil {
		return false
	}
	return m.owes(runs, cfg.Hour, cfg.Since, now, func(r Run) bool { return len(r.Items) > 0 || r.State == "running" || r.Problem == "" })
}

// appsDue lists the services whose backup is owed.
func (m *Manager) appsDue(ctx context.Context, now time.Time) []string {
	cfg, err := m.AppConfig(ctx)
	if err != nil {
		return nil
	}
	runs, err := m.loadRuns(ctx, Apps, "", recentRuns)
	if err != nil {
		return nil
	}
	var due []string
	for _, p := range cfg.Policies {
		if p.Enabled && !p.Empty() && m.owes(runs, p.Hour, p.Since, now, func(r Run) bool { return r.covers(p.ServiceID) }) {
			due = append(due, p.ServiceID)
		}
	}
	return due
}

// ---- jobs without a good backup ----

const (
	// staleAfter is a day and some hours for a slow night.
	staleAfter = 26 * time.Hour
	// failingAfter is when a job that does run, but fails, counts as stale:
	// each failure was already reported when it happened.
	failingAfter = 50 * time.Hour
	// staleWait is how long after a start nobody is told: what was missed is
	// being made up for.
	staleWait = 3 * time.Hour
)

// StaleJob is a daily backup that hasn't worked for too long.
type StaleJob struct {
	ServiceID string    `json:"serviceId,omitempty"` // "" for Boatyard itself
	Service   string    `json:"service"`
	LastGood  time.Time `json:"lastGood,omitzero"` // zero: never
}

// Scheduled reports whether a service, or Boatyard itself (""), has its daily
// backup on and isn't stopped on purpose.
func (m *Manager) Scheduled(ctx context.Context, serviceID string) (bool, error) {
	if serviceID == "" {
		c, err := m.SystemConfig(ctx)
		return c.Enabled, err
	}
	s, err := m.st.Service(ctx, serviceID)
	if err != nil {
		return false, err
	}
	c, err := m.AppConfig(ctx)
	return s.Desired != "stopped" && s.DeployedRevision > 0 && slices.ContainsFunc(c.Policies, func(p Policy) bool {
		return p.ServiceID == serviceID && p.Enabled && !p.Empty()
	}), err
}

func (m *Manager) lookForStale(ctx context.Context, now time.Time) {
	if m.OnStale == nil || now.Sub(m.booted) < staleWait {
		return
	}
	jobs, err := m.Stale(ctx, now)
	if err != nil {
		m.log.Error("look for missing backups", "err", err)
		return
	}
	m.OnStale(jobs)
}

// Stale lists the enabled daily backups that have had no good run for too
// long. A service that is stopped on purpose is not one of them.
func (m *Manager) Stale(ctx context.Context, now time.Time) ([]StaleJob, error) {
	out := []StaleJob{}
	sys, err := m.SystemConfig(ctx)
	if err != nil {
		return nil, err
	}
	if sys.Enabled {
		runs, err := m.loadRuns(ctx, System, "", 0)
		if err != nil {
			return nil, err
		}
		good, stale := m.stale(runs, sys.Since, now, func(it Item) bool { return true })
		if stale {
			out = append(out, StaleJob{Service: "Boatyard", LastGood: good})
		}
	}
	cfg, err := m.AppConfig(ctx)
	if err != nil {
		return nil, err
	}
	runs, err := m.loadRuns(ctx, Apps, "", 0)
	if err != nil {
		return nil, err
	}
	for _, p := range cfg.Policies {
		if !p.Enabled || p.Empty() {
			continue
		}
		s, err := m.st.Service(ctx, p.ServiceID)
		if err != nil || s.Desired == "stopped" || s.DeployedRevision == 0 {
			continue
		}
		if good, stale := m.stale(runs, p.Since, now, func(it Item) bool { return it.ServiceID == p.ServiceID }); stale {
			out = append(out, StaleJob{ServiceID: s.ID, Service: s.Project + "." + s.Environment + "." + s.Name, LastGood: good})
		}
	}
	return out, nil
}

// stale finds a job's last good backup in runs, newest first, and says
// whether it is too old.
func (m *Manager) stale(runs []Run, since, now time.Time, mine func(Item) bool) (good time.Time, stale bool) {
	var tried time.Time
	for _, r := range runs {
		if r.Safety || r.State == "running" {
			continue
		}
		n, ok := 0, true
		for _, it := range r.Items {
			if mine(it) {
				n++
				ok = ok && (it.good() || it.skipped())
			}
		}
		if n == 0 {
			continue
		}
		if tried.IsZero() {
			tried = r.StartedAt
		}
		if ok {
			good = r.StartedAt
			break
		}
	}
	from := good
	if since.After(from) {
		from = since
	}
	if from.IsZero() {
		from = m.booted // set up before versions noted when
	}
	age := now.Sub(from)
	return good, age > failingAfter || age > staleAfter && now.Sub(tried) > staleAfter
}
