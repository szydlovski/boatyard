// Package bridge is Boatyard Bridge: it oversees several Boatyard instances.
// Each reports to it (see internal/report); it shows what they said, sends
// their alerts when they are set to, and tells when one goes quiet. It can't
// ask or tell an instance anything.
package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"boatyard/internal/alert"
	"boatyard/internal/report"
	"boatyard/internal/secret"
	"boatyard/internal/settings"
)

const (
	// quietAfter is how long an instance may say nothing.
	quietAfter = 2 * time.Minute
	// late is when a report is overdue.
	late = report.Every + 10*time.Second
	// twiceFor is how long the "two machines report as one" warning stays.
	twiceFor = time.Hour

	keyQuiet    = "quiet:"
	keyQuietAll = "quiet-all"
	keyURL      = "url"

	joinFor = time.Hour
)

// Bridge is the part without web pages.
type Bridge struct {
	st     *Store
	log    *slog.Logger
	Alerts *alert.Notifier
	url    string // set by whoever runs Bridge
	now    func() time.Time

	kickWatch, kickSend chan struct{}

	mu        sync.Mutex
	instances map[string]*instance
	byToken   map[string]*instance // by the token's hash
	grace     time.Time            // silence counts from here at the earliest
}

type instance struct {
	instanceRow
	saving sync.Mutex // one report at a time
	boots  []string   // of the latest reports; the last is current
	twice  time.Time  // when two machines were last seen to report as this one
	tokens float64    // reports it may still send
	filled time.Time
	stored time.Time // when its report was last written to the database
}

// New loads what st knows. url is Bridge's own address, "" to learn it from
// the browser that makes a join code.
func New(ctx context.Context, st *Store, url string, log *slog.Logger) (*Bridge, error) {
	b := &Bridge{st: st, log: log, url: strings.TrimSuffix(url, "/"), now: time.Now,
		kickWatch: make(chan struct{}, 1), kickSend: make(chan struct{}, 1),
		instances: map[string]*instance{}, byToken: map[string]*instance{}}
	b.grace = b.now()
	rows, err := st.instances(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		in := &instance{instanceRow: r}
		b.instances[r.ID], b.byToken[r.TokenHash] = in, in
	}
	b.Alerts = alert.New(st, log)
	b.Alerts.PanelURL = b.URL
	b.Alerts.Instance = func() string { return "Boatyard Bridge" }
	b.Alerts.OnSent = b.sentOwn
	b.Alerts.Now = func() time.Time { return b.now() }
	return b, nil
}

// URL is where Bridge is reached, "" while it doesn't know.
func (b *Bridge) URL() string {
	if b.url != "" {
		return b.url
	}
	v, _ := b.st.Setting(context.Background(), keyURL)
	return string(v)
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ---------- joining ----------

// JoinCode makes a code that lets one instance join within an hour. origin
// is the address the browser sees Bridge at.
func (b *Bridge) JoinCode(ctx context.Context, origin string) (string, time.Time, error) {
	url := b.url
	if url == "" {
		u, err := report.CheckURL(origin)
		if err != nil {
			return "", time.Time{}, err
		}
		if err := b.st.SetSetting(ctx, keyURL, []byte(u)); err != nil {
			return "", time.Time{}, err
		}
		url = u
	}
	c := report.Code{URL: url, Secret: secret.Token(32)}
	now := b.now()
	return c.String(), now.Add(joinFor), b.st.addJoin(ctx, hash(c.Secret), now, now.Add(joinFor))
}

var errCode = errors.New("this join code was used already or has expired: make a new one in Boatyard Bridge")

func (b *Bridge) join(ctx context.Context, h report.Hello) (report.Welcome, error) {
	token, now := "pfr_"+secret.Token(40), b.now()
	r := instanceRow{ID: "ins_" + secret.Hex(8), Name: line(h.Name, 80), TokenHash: hash(token), Joined: now, LastSeen: now}
	if r.Name == "" {
		r.Name = "Boatyard"
	}
	ok, err := b.st.join(ctx, hash(h.Secret), r)
	if err != nil {
		return report.Welcome{}, err
	}
	if !ok {
		return report.Welcome{}, errCode
	}
	in := &instance{instanceRow: r}
	b.mu.Lock()
	b.instances[r.ID], b.byToken[r.TokenHash] = in, in
	b.mu.Unlock()
	b.log.Info("instance joined", "instance", r.ID, "name", r.Name)
	return report.Welcome{Instance: r.ID, Token: token}, nil
}

// Remove forgets an instance; it hears so when it reports next.
func (b *Bridge) Remove(ctx context.Context, id string) error {
	b.mu.Lock()
	in := b.instances[id]
	b.mu.Unlock()
	if in == nil {
		return settings.ErrNotFound
	}
	if err := b.st.remove(ctx, id); err != nil {
		return err
	}
	b.mu.Lock()
	delete(b.instances, id)
	delete(b.byToken, in.TokenHash)
	b.mu.Unlock()
	b.Alerts.Resolve(ctx, keyQuiet+id, nil)
	kick(b.kickWatch)
	b.log.Info("instance removed", "instance", id, "name", in.Name)
	return nil
}

// ---------- reports ----------

func (b *Bridge) byBearer(token string) *instance {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byToken[hash(token)]
}

const (
	reportsPerMinute = 20
	reportBurst      = 30
)

// allowed keeps an instance from reporting all the time.
func (b *Bridge) allowed(in *instance) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if in.filled.IsZero() {
		in.tokens = reportBurst
	} else {
		in.tokens = min(reportBurst, in.tokens+max(0, now.Sub(in.filled).Minutes())*reportsPerMinute)
	}
	in.filled = now
	if in.tokens < 1 {
		return false
	}
	in.tokens--
	return true
}

// storeEvery is how often an instance's state goes to the database. The next
// report replaces it, so in between it is enough to know it.
const storeEvery = 5 * time.Minute

// Accept takes a report: once it returns, its alerts and history are stored,
// since the instance forgets them then.
func (b *Bridge) Accept(ctx context.Context, in *instance, r report.Report) (report.Reply, error) {
	in.saving.Lock()
	defer in.saving.Unlock()
	n, err := b.Alerts.Destinations(ctx)
	if err != nil {
		return report.Reply{}, err
	}
	now := b.now()
	tidy(&r, now)
	var alerts []alertRow
	send := false
	for _, a := range r.Alerts {
		x := alertRow{Instance: in.ID, ID: a.ID, At: a.At, Received: now, Kind: a.Kind, Severity: a.Severity, Title: a.Title, Message: a.Message, Link: a.Link,
			Via: viaOwn, State: stateSent, Channels: a.Channels}
		switch {
		case a.Send && n == 0:
			continue // it sends this one itself, and says so later
		case a.Send:
			x.Via, x.State, x.Channels, x.Next, send = viaBridge, statePending, nil, now, true
		case a.Failed:
			x.State = stateFailed
		}
		alerts = append(alerts, x)
	}
	stats := r.Stats
	r.Alerts, r.Stats = nil, nil
	b.mu.Lock()
	known, store := b.instances[in.ID] == in, len(alerts)+len(stats) > 0 || now.Sub(in.stored) >= storeEvery
	b.mu.Unlock()
	if !known { // removed meanwhile
		return report.Reply{}, settings.ErrNotFound
	}
	if store {
		if err := b.st.saveReport(ctx, in.ID, now, &r, alerts, stats); err != nil {
			return report.Reply{}, err
		}
	}

	b.mu.Lock()
	if store {
		in.stored = now
	}
	in.Name, in.LastSeen, in.Report = r.Instance.Name, now, &r
	if k := len(in.boots); r.Boot != "" && (k == 0 || in.boots[k-1] != r.Boot) {
		// A start that was over is back: another machine, such as a
		// restored copy, uses the same token.
		if i := slices.Index(in.boots, r.Boot); i >= 0 {
			in.twice = now
			in.boots = slices.Delete(in.boots, i, i+1)
		}
		in.boots = append(in.boots, r.Boot)
		if len(in.boots) > 8 {
			in.boots = in.boots[1:]
		}
	}
	b.mu.Unlock()
	if send {
		kick(b.kickSend)
	}
	kick(b.kickWatch)
	return report.Reply{Accepted: true, NoChannels: n == 0}, nil
}

func kick(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// ---------- work of its own ----------

// Run watches for silence, sends alerts and cleans up, until ctx ends.
func (b *Bridge) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, w := range []struct {
		every time.Duration
		kick  chan struct{}
		do    func(context.Context)
	}{
		{5 * time.Second, b.kickWatch, b.watch},
		{5 * time.Second, b.kickSend, b.deliver},
		{6 * time.Hour, nil, func(ctx context.Context) {
			if err := b.st.prune(ctx, b.now()); err != nil && ctx.Err() == nil {
				b.log.Warn("clean up old data", "err", err)
			}
		}},
	} {
		wg.Go(func() {
			t := time.NewTicker(w.every)
			defer t.Stop()
			for {
				w.do(ctx)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				case <-w.kick:
				}
			}
		})
	}
	wg.Wait()
	b.store()
}

// store writes what is only known in memory, before Bridge stops.
func (b *Bridge) store() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b.mu.Lock()
	all := slices.Collect(maps.Values(b.instances))
	b.mu.Unlock()
	for _, in := range all {
		in.saving.Lock()
		b.mu.Lock()
		rep, seen, stored := in.Report, in.LastSeen, in.stored
		b.mu.Unlock()
		if rep != nil && seen.After(stored) && !stored.IsZero() {
			if err := b.st.saveReport(ctx, in.ID, seen, rep, nil, nil); err != nil && !errors.Is(err, settings.ErrNotFound) {
				b.log.Warn("store the last report", "instance", in.ID, "err", err)
			}
		}
		in.saving.Unlock()
	}
}

type silence struct {
	id, name, link string
	seen           time.Time
}

// watch raises and ends the alerts about silence. Only Run calls it, so one
// call is over before the next.
func (b *Bridge) watch(ctx context.Context) {
	now := b.now()
	allSince, all := b.Alerts.Open(ctx, keyQuietAll)
	b.mu.Lock()
	var list []silence
	back := false // someone reported since everyone went quiet
	for _, in := range b.instances {
		list = append(list, silence{in.ID, in.Name, b.instanceLink(in.ID), in.LastSeen})
		back = back || all && in.LastSeen.After(allSince.Since) && now.Sub(in.LastSeen) < late
	}
	if all && (back || len(list) == 0) {
		b.grace = now // the others get their time to come back
	}
	grace := b.grace
	b.mu.Unlock()
	slices.SortFunc(list, func(x, y silence) int { return strings.Compare(x.name+x.id, y.name+y.id) })

	if all {
		if !back && len(list) > 0 {
			b.raiseAll(ctx, allSince.Since)
			return
		}
		b.Alerts.Resolve(ctx, keyQuietAll, func(since time.Time) alert.Alert {
			return alert.Alert{Own: true, Kind: "instances_back", Severity: "info", Title: "Instances report to Bridge again",
				Message: fmt.Sprintf("Nothing came in for %s.", lasted(now.Sub(since)))}
		})
	}

	// Those already known to be quiet have their alert; the rest may go quiet
	// together, which says more about Bridge's own connection than about them.
	var fresh, quiet []silence
	waiting := true
	for _, x := range list {
		if _, open := b.Alerts.Open(ctx, keyQuiet+x.id); open {
			if now.Sub(x.seen) < late {
				b.Alerts.Resolve(ctx, keyQuiet+x.id, func(since time.Time) alert.Alert {
					return alert.Alert{Own: true, Ref: x.id, Kind: "instance_back", Severity: "info", Title: x.name + " reports again", Link: x.link,
						Message: fmt.Sprintf("Bridge heard nothing from it for %s.", lasted(now.Sub(since)))}
				})
			} else {
				b.raiseQuiet(ctx, x)
			}
			continue
		}
		fresh = append(fresh, x)
		seen := x.seen
		if seen.Before(grace) {
			seen = grace
		}
		if now.Sub(seen) >= quietAfter {
			quiet = append(quiet, x)
		}
		if now.Sub(seen) < late {
			waiting = false // this one is fine, so Bridge's connection is too
		}
	}
	switch {
	case len(quiet) == 0:
	case len(fresh) == 1 || !waiting:
		for _, x := range quiet {
			b.raiseQuiet(ctx, x)
		}
	case len(quiet) == len(fresh):
		var since time.Time // when the last of them was heard
		for _, x := range fresh {
			if x.seen.After(since) {
				since = x.seen
			}
		}
		b.raiseAll(ctx, since)
	}
}

func (b *Bridge) raiseQuiet(ctx context.Context, x silence) {
	b.Alerts.Raise(ctx, keyQuiet+x.id, x.seen, alert.Alert{Own: true, Ref: x.id, Kind: "instance_quiet", Severity: "critical", Title: x.name + " is quiet", Link: x.link,
		Message: fmt.Sprintf("Bridge last heard from it at %s. Its server or Boatyard may be down, or its connection; if it runs, it sends its own alerts meanwhile.", x.seen.UTC().Format("2 Jan 15:04 UTC"))})
}

func (b *Bridge) raiseAll(ctx context.Context, since time.Time) {
	b.Alerts.Raise(ctx, keyQuietAll, since, alert.Alert{Own: true, Kind: "instances_quiet", Severity: "critical", Title: "Every instance went quiet at once",
		Message: fmt.Sprintf("Bridge has heard from none of them since %s. Most likely Bridge's own connection is the problem, not theirs.", since.UTC().Format("2 Jan 15:04 UTC"))})
}

func (b *Bridge) instanceLink(id string) string {
	if u := b.URL(); u != "" {
		return u + "/instances/" + id
	}
	return ""
}

func lasted(d time.Duration) string {
	switch {
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes", max(1, int(d.Minutes()+.5)))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()+.5))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24+.5))
}

// again is how long to wait after each failed attempt at an alert.
var again = []time.Duration{15 * time.Second, time.Minute, 4 * time.Minute, 10 * time.Minute, 20 * time.Minute}

// deliver sends the alerts that wait.
func (b *Bridge) deliver(ctx context.Context) {
	due, err := b.st.due(ctx, b.now())
	if err != nil {
		if ctx.Err() == nil {
			b.log.Warn("read the alerts to send", "err", err)
		}
		return
	}
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, a := range due {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			b.deliverOne(ctx, a)
		})
	}
	wg.Wait()
	if len(due) == 50 {
		kick(b.kickSend)
	}
}

func (b *Bridge) deliverOne(ctx context.Context, a alertRow) {
	b.mu.Lock()
	name, link := "Boatyard", a.Link
	if in := b.instances[a.Instance]; in != nil {
		name = in.Name
		if link == "" {
			link = b.instanceLink(in.ID)
		}
	}
	b.mu.Unlock()
	res, err := b.Alerts.DeliverOwn(ctx, alert.Sent{ID: a.ID, At: a.At, Alert: alert.Alert{Kind: a.Kind, Severity: a.Severity, Title: a.Title, Message: a.Message, Link: link, Instance: name}})
	if ctx.Err() != nil {
		return // sent after the restart
	}
	a.Tries++
	a.Channels, a.Error = reached(res), ""
	if err != nil {
		a.Error = report.Text(err.Error())
	}
	switch {
	case len(a.Channels) > 0:
		a.State = stateSent
	case a.Tries > len(again):
		a.State = stateFailed
	default:
		a.Next = b.now().Add(again[a.Tries-1])
	}
	if err := b.st.attempted(ctx, a); err != nil {
		b.log.Warn("note how an alert went", "alert", a.ID, "err", err)
	}
}

func reached(res []alert.Result) []string {
	out := []string{}
	for _, r := range res {
		if r.OK && !slices.Contains(out, r.Channel) {
			out = append(out, r.Channel)
		}
	}
	return out
}

// sentOwn keeps Bridge's own alerts, which the watcher sends.
func (b *Bridge) sentOwn(s alert.Sent) {
	if !s.Own {
		return // an instance's: see deliverOne
	}
	a := alertRow{Instance: s.Ref, ID: s.ID, At: s.At, Received: s.At, Kind: s.Kind, Severity: s.Severity, Title: s.Title, Message: s.Message, Link: s.Link,
		Via: viaBridge, State: stateSent, Channels: reached(s.Results), Error: report.Text(s.Error)}
	if len(a.Channels) == 0 {
		a.State = stateFailed
	}
	if err := b.st.putOwn(context.Background(), a); err != nil {
		b.log.Warn("keep an alert", "err", err)
	}
}
