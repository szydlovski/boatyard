package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sync"
	"time"

	"boatyard/internal/alert"
	"boatyard/internal/secret"
	"boatyard/internal/settings"
)

const (
	keyLink   = "bridge"
	keyOutbox = "bridge.outbox"
	keyStats  = "bridge.stats"

	// Every is how often an instance reports.
	Every = 30 * time.Second
	// atOnce is the shortest time between two reports.
	atOnce = 5 * time.Second
	// patience is how long Bridge has to accept an alert it should send.
	patience = 2 * time.Minute
	// retryOwn is when the instance's own channels are tried again.
	retryOwn = 10 * time.Minute
	// unreachable is how long Bridge must be gone before that is an alert.
	unreachable = 10 * time.Minute
	// Backlog is how much an instance catches up on after an outage.
	Backlog = 24 * time.Hour

	maxStats  = 1000 // per report; the rest follows in the next ones
	maxAlerts = 100
	maxOutbox = 500
)

// Link is an instance's connection to Bridge.
type Link struct {
	URL      string    `json:"url"`
	Token    string    `json:"token"`
	Instance string    `json:"instance"`
	JoinedAt time.Time `json:"joinedAt"`
	// Alerts: Bridge sends this instance's alerts.
	Alerts bool `json:"alerts"`
	// Removed: Bridge disconnected it.
	Removed bool `json:"removed,omitempty"`
}

// Host is Bridge's name for people.
func (l Link) Host() string {
	u, _ := url.Parse(l.URL)
	if u == nil {
		return l.URL
	}
	return u.Host
}

// State is how the connection is doing.
type State struct {
	LastAccepted time.Time `json:"lastAccepted,omitzero"`
	// FailingSince and Error: reports haven't arrived since.
	FailingSince time.Time `json:"failingSince,omitzero"`
	Error        string    `json:"error,omitempty"`
	// NoChannels: Bridge has nowhere to send alerts.
	NoChannels bool `json:"noChannels,omitempty"`
}

// queued is an alert Bridge hasn't accepted yet.
type queued struct {
	alert.Sent
	// Send: it is Bridge's to send, unless it hasn't taken it By then.
	Send bool      `json:"send,omitempty"`
	By   time.Time `json:"by,omitzero"`
}

// Sender reports to Bridge while the instance is connected to one.
type Sender struct {
	Settings settings.Store
	Alerts   *alert.Notifier
	Log      *slog.Logger
	Version  string
	// Build makes the report, without its alerts and stats.
	Build func(context.Context) (Report, error)
	// Stats returns 5-minute averages, oldest first, of what each server
	// has after the time given for it (nothing given: from start).
	Stats func(ctx context.Context, after map[string]int64, start time.Time) ([]Stat, error)

	now  func() time.Time // tests
	boot string
	kick chan struct{}

	mu       sync.Mutex
	loaded   bool
	link     *Link
	state    State
	outbox   []queued
	told     map[string]int64 // server → newest average accepted
	unsent   map[string]time.Time
	lastSent time.Time
}

// Attach readies a Sender whose fields are set, and lets it hear of alerts.
// It comes before anything else, once.
func (s *Sender) Attach() {
	if s.now == nil {
		s.now = time.Now
	}
	s.boot, s.kick, s.told, s.unsent = secret.Hex(8), make(chan struct{}, 1), map[string]int64{}, map[string]time.Time{}
	s.Alerts.Relay, s.Alerts.OnSent = s.relay, s.sent
}

// init reads what was saved.
func (s *Sender) init(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		return
	}
	if b, err := s.Settings.Setting(ctx, keyLink); err == nil {
		var l Link
		if json.Unmarshal(b, &l) == nil && l.URL != "" {
			s.link = &l
		}
	} else if !errors.Is(err, settings.ErrNotFound) {
		s.Log.Warn("read the connection to Boatyard Bridge", "err", err)
		return // and try again
	}
	if b, err := s.Settings.Setting(ctx, keyOutbox); err == nil {
		_ = json.Unmarshal(b, &s.outbox)
	}
	if b, err := s.Settings.Setting(ctx, keyStats); err == nil {
		_ = json.Unmarshal(b, &s.told)
	}
	if s.told == nil { // saved as null: nothing was told yet
		s.told = map[string]int64{}
	}
	s.loaded = true
}

// Link returns the connection, if there is one, and how it is doing.
func (s *Sender) Link(ctx context.Context) (*Link, State) {
	s.init(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.link == nil {
		return nil, State{}
	}
	l := *s.link
	return &l, s.state
}

func (s *Sender) save(ctx context.Context, key string, v any) {
	b, _ := json.Marshal(v)
	if err := s.Settings.SetSetting(context.WithoutCancel(ctx), key, b); err != nil {
		s.Log.Warn("save the state of Boatyard Bridge", "key", key, "err", err)
	}
}

// Join connects this instance with a join code.
func (s *Sender) Join(ctx context.Context, c Code) error {
	s.init(ctx)
	if l, _ := s.Link(ctx); l != nil && !l.Removed {
		return fmt.Errorf("this Boatyard already reports to %s: disconnect it first", l.Host())
	}
	r, err := s.Build(ctx)
	if err != nil {
		return err
	}
	w, err := Join(ctx, c, Hello{Name: r.Instance.Name, Version: r.Instance.Version, Panel: r.Instance.Panel})
	if err != nil {
		return fmt.Errorf("can't join %s: %w", Link{URL: c.URL}.Host(), err)
	}
	l := &Link{URL: c.URL, Token: w.Token, Instance: w.Instance, JoinedAt: s.now().UTC()}
	b, _ := json.Marshal(l)
	if err := s.Settings.SetSetting(ctx, keyLink, b); err != nil {
		return err
	}
	s.mu.Lock()
	s.link, s.state, s.outbox, s.told = l, State{}, nil, map[string]int64{}
	s.lastSent = time.Time{}
	s.mu.Unlock()
	s.save(ctx, keyOutbox, nil)
	s.save(ctx, keyStats, nil)
	s.Soon()
	return nil
}

// SetAlerts turns the switch: Bridge sends this instance's alerts, or not.
func (s *Sender) SetAlerts(ctx context.Context, on bool) error {
	s.init(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.link == nil || s.link.Removed {
		return errors.New("connect Boatyard Bridge first")
	}
	l := *s.link
	l.Alerts = on
	b, _ := json.Marshal(l)
	if err := s.Settings.SetSetting(ctx, keyLink, b); err != nil {
		return err
	}
	s.link = &l
	if !on {
		s.takeBack(ctx)
	}
	s.Soon()
	return nil
}

// Leave disconnects. Bridge is told when it can be reached.
func (s *Sender) Leave(ctx context.Context) error {
	l, _ := s.Link(ctx)
	if l == nil {
		return nil
	}
	if err := s.Settings.SetSetting(ctx, keyLink, nil); err != nil {
		return err
	}
	s.mu.Lock()
	waiting := s.outbox
	s.link, s.state, s.outbox, s.told = nil, State{}, nil, map[string]int64{}
	s.mu.Unlock()
	s.save(ctx, keyOutbox, nil)
	s.save(ctx, keyStats, nil)
	s.Alerts.Resolve(ctx, problem, nil)
	for _, q := range waiting {
		if q.Send {
			go s.own(context.WithoutCancel(ctx), q.Sent)
		}
	}
	if !l.Removed {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var r Reply
		if err := call(lctx, l.URL, LeavePath, l.Token, s.Version, struct{}{}, &r); err != nil {
			s.Log.Warn("tell Boatyard Bridge about the disconnect", "err", err)
		}
	}
	return nil
}

// Soon sends a report as soon as the last one is a few seconds old.
func (s *Sender) Soon() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// ---- alerts ----

// relay takes over the delivery of an alert while the switch is on.
func (s *Sender) relay(ctx context.Context, a alert.Sent) (alert.Result, bool) {
	s.init(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.link == nil || s.link.Removed || !s.link.Alerts || s.state.NoChannels {
		return alert.Result{}, false
	}
	s.put(ctx, queued{Sent: a, Send: true, By: s.now().Add(patience)})
	a.Results = []alert.Result{{Channel: "bridge", Target: s.link.Host(), OK: true, Pending: true}}
	s.Alerts.Record(a) // before a report can say that it was accepted
	return a.Results[0], true
}

// sent hears of the alerts that went out through the instance's own
// channels: Bridge lists them.
func (s *Sender) sent(a alert.Sent) {
	ctx := context.Background()
	s.init(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := slices.IndexFunc(s.outbox, func(q queued) bool { return q.ID == a.ID && q.Send })
	told := slices.ContainsFunc(a.Results, func(r alert.Result) bool { return r.OK })
	if taken >= 0 && !told {
		return // Bridge may still take it, and own tries again
	}
	if s.link == nil || s.link.Removed {
		if taken >= 0 {
			s.outbox = slices.Delete(s.outbox, taken, taken+1)
			s.save(ctx, keyOutbox, s.outbox)
		}
		return
	}
	if !told {
		// It is tried again and again until someone can be told; one line is
		// enough.
		now := s.now()
		if t, ok := s.unsent[a.Title]; ok && now.Sub(t) < Backlog {
			return
		}
		for k, t := range s.unsent {
			if now.Sub(t) >= Backlog {
				delete(s.unsent, k)
			}
		}
		s.unsent[a.Title] = now
	}
	s.put(ctx, queued{Sent: a})
}

// put adds or replaces an alert in the outbox. s.mu is held.
func (s *Sender) put(ctx context.Context, q queued) {
	if i := slices.IndexFunc(s.outbox, func(x queued) bool { return x.ID == q.ID }); i >= 0 {
		s.outbox[i] = q
	} else {
		s.outbox = append(s.outbox, q)
	}
	if n := len(s.outbox) - maxOutbox; n > 0 {
		s.outbox = slices.Delete(s.outbox, 0, n)
	}
	s.save(ctx, keyOutbox, s.outbox)
	s.Soon()
}

// takeBack makes every waiting alert due for the instance's own channels.
// s.mu is held.
func (s *Sender) takeBack(ctx context.Context) {
	for i := range s.outbox {
		if s.outbox[i].Send {
			s.outbox[i].By = time.Time{}
		}
	}
	s.save(ctx, keyOutbox, s.outbox)
}

// overdue sends the alerts Bridge should have accepted by now itself.
func (s *Sender) overdue(ctx context.Context) {
	s.mu.Lock()
	now := s.now()
	var due []alert.Sent
	n := len(s.outbox)
	s.outbox = slices.DeleteFunc(s.outbox, func(q queued) bool { return now.Sub(q.At) > Backlog })
	for i := range s.outbox {
		if q := &s.outbox[i]; q.Send && !now.Before(q.By) {
			due = append(due, q.Sent)
			q.By = now.Add(retryOwn)
		}
	}
	if len(due) > 0 || len(s.outbox) != n {
		s.save(ctx, keyOutbox, s.outbox)
	}
	s.mu.Unlock()
	for _, a := range due {
		go s.own(ctx, a)
	}
}

// own delivers through the instance's channels. When that works, sent
// turns the alert in the outbox into one Bridge only lists.
func (s *Sender) own(ctx context.Context, a alert.Sent) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a.Results = nil
	_, _ = s.Alerts.DeliverOwn(ctx, a)
}

// ---- the loop ----

const problem = "bridge"

// Run reports until ctx ends.
func (s *Sender) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	soon := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
			soon = true
		case <-tick.C:
		}
		s.init(ctx) // when the settings couldn't be read before
		s.mu.Lock()
		on, since := s.link != nil && !s.link.Removed, s.now().Sub(s.lastSent)
		s.mu.Unlock()
		if on && (since >= Every || since < 0 || soon && since >= atOnce) {
			soon = s.send(ctx)
		}
		s.overdue(ctx)
	}
}

// send makes one report; more says that there is something left to send.
func (s *Sender) send(ctx context.Context) (more bool) {
	s.mu.Lock()
	s.lastSent = s.now()
	link, told := *s.link, map[string]int64{}
	for k, v := range s.told {
		told[k] = v
	}
	box := slices.Clone(s.outbox[:min(len(s.outbox), maxAlerts)])
	more = len(s.outbox) > len(box)
	s.mu.Unlock()

	bctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r, err := s.Build(bctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("make the report for Boatyard Bridge", "err", err)
		}
		return false
	}
	now := s.now().UTC()
	r.Format, r.Boot, r.At, r.ThroughBridge = Format, s.boot, now, link.Alerts
	for _, q := range box {
		r.Alerts = append(r.Alerts, wire(q))
	}
	if r.Stats, err = s.Stats(bctx, told, now.Add(-Backlog)); err != nil {
		s.Log.Warn("read the history for Boatyard Bridge", "err", err)
	}
	if len(r.Stats) > maxStats {
		r.Stats, more = r.Stats[:maxStats], true
	}

	var ans Reply
	err = call(ctx, link.URL, ReportPath, link.Token, s.Version, r, &ans)
	if err == nil && !ans.Accepted {
		err = errors.New("something else than Boatyard Bridge answers there")
	}
	if ctx.Err() != nil {
		return false // Boatyard is ending
	}
	s.mu.Lock()
	if s.link == nil || s.link.Token != link.Token { // left meanwhile
		s.mu.Unlock()
		return false
	}
	if err != nil {
		more = false
		s.failed(ctx, err, now)
	} else {
		s.accepted(ctx, r, ans, box, now)
	}
	link, state := *s.link, s.state
	s.mu.Unlock()
	s.tell(ctx, link, state, now)
	return more
}

// accepted: s.mu is held.
func (s *Sender) accepted(ctx context.Context, r Report, ans Reply, box []queued, now time.Time) {
	if !s.state.FailingSince.IsZero() {
		s.Log.Info("Boatyard Bridge accepts reports again")
	}
	s.state = State{LastAccepted: now, NoChannels: ans.NoChannels}
	if len(box) > 0 {
		s.outbox = slices.DeleteFunc(s.outbox, func(q queued) bool {
			i := slices.IndexFunc(box, func(b queued) bool { return b.ID == q.ID && b.Send == q.Send })
			if i < 0 || q.Send && ans.NoChannels {
				return false
			}
			if q.Send {
				q.Results = []alert.Result{{Channel: "bridge", Target: s.link.Host(), OK: true}}
				s.Alerts.Record(q.Sent)
			}
			return true
		})
		s.save(ctx, keyOutbox, s.outbox)
	}
	if ans.NoChannels {
		s.takeBack(ctx)
	}
	if len(r.Stats) > 0 {
		for _, x := range r.Stats {
			s.told[x.Server] = max(s.told[x.Server], x.T)
		}
		s.save(ctx, keyStats, s.told)
	}
}

// failed: s.mu is held.
func (s *Sender) failed(ctx context.Context, err error, now time.Time) {
	if errors.Is(err, ErrRemoved) {
		s.Log.Warn("Boatyard Bridge has removed this instance")
		l := *s.link
		l.Removed, l.Alerts = true, false
		s.link, s.state = &l, State{LastAccepted: s.state.LastAccepted}
		s.save(ctx, keyLink, l)
		s.takeBack(ctx)
		return
	}
	if s.state.FailingSince.IsZero() {
		s.state.FailingSince = now
		s.Log.Warn("report to Boatyard Bridge", "err", err)
	}
	s.state.Error = Text(err.Error())
}

// tell raises an alert, through the instance's own channels, when Bridge
// should send alerts and can't be reached.
func (s *Sender) tell(ctx context.Context, l Link, st State, now time.Time) {
	switch {
	case l.Alerts && !st.FailingSince.IsZero():
		if now.Sub(st.FailingSince) < unreachable {
			return
		}
		go s.Alerts.Raise(ctx, problem, st.FailingSince, alert.Alert{Own: true, Kind: "bridge_unreachable", Severity: "warning",
			Title:   "Boatyard Bridge can't be reached",
			Message: fmt.Sprintf("%s hasn't accepted a report since %s: %s. Until it does, this instance sends its alerts itself.", l.Host(), st.FailingSince.Format("2 Jan 15:04 UTC"), st.Error)})
	case l.Alerts:
		s.Alerts.Resolve(ctx, problem, func(time.Time) alert.Alert {
			return alert.Alert{Own: true, Kind: "bridge_reachable", Severity: "info", Title: "Boatyard Bridge is reachable again", Message: "It sends this instance's alerts again."}
		})
	default:
		s.Alerts.Resolve(ctx, problem, nil)
	}
}

func wire(q queued) Alert {
	a := Alert{ID: q.ID, At: q.At, Kind: q.Kind, Severity: q.Severity, Title: Text(q.Title), Message: text(q.Message, maxMessage), Link: q.Link, Send: q.Send}
	if q.Send {
		return a
	}
	a.Failed = true
	for _, r := range q.Results {
		if r.OK {
			a.Failed = false
			if !slices.Contains(a.Channels, r.Channel) {
				a.Channels = append(a.Channels, r.Channel)
			}
		}
	}
	return a
}
