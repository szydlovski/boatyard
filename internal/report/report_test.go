package report

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"boatyard/internal/alert"
	"boatyard/internal/settings"
)

type memory struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (m *memory) Setting(_ context.Context, k string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.m[k]; ok {
		return v, nil
	}
	return nil, settings.ErrNotFound
}

func (m *memory) SetSetting(_ context.Context, k string, v []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v == nil {
		delete(m.m, k)
	} else {
		m.m[k] = v
	}
	return nil
}

// world is an instance, a Bridge and the instance's own webhook, all
// reached without a network, so that hours pass in no time.
type world struct {
	t      *testing.T
	s      *Sender
	set    *memory
	mu     sync.Mutex
	got    []Report
	own    []string                                     // titles the webhook got
	bridge func(w http.ResponseWriter, r *http.Request) // nil: accept
	ownBad bool
}

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case r.URL.Host == "hook.test":
		if w.ownBad {
			rec.WriteHeader(500)
			break
		}
		var b struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		w.own = append(w.own, b.Title)
	case w.bridge != nil:
		w.bridge(rec, r)
	case r.URL.Path == ReportPath:
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			w.t.Error(err)
		}
		var rep Report
		if err := json.NewDecoder(z).Decode(&rep); err != nil {
			w.t.Error(err)
		}
		w.got = append(w.got, rep)
		_, _ = io.WriteString(rec, `{"accepted":true}`)
	case r.URL.Path == JoinPath:
		_, _ = io.WriteString(rec, `{"instance":"ins_1","token":"pfr_1"}`)
	default:
		_, _ = io.WriteString(rec, `{"accepted":true}`)
	}
	return rec.Result(), nil
}

func (w *world) set_(f func()) { w.mu.Lock(); f(); w.mu.Unlock() }

func (w *world) ownTitles() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.own, ", ")
}

func (w *world) reports() []Report {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Report(nil), w.got...)
}

func (w *world) alerts() (out []Alert) {
	for _, r := range w.reports() {
		out = append(out, r.Alerts...)
	}
	return out
}

// newWorld is called in a synctest bubble; the sender runs in it.
func newWorld(t *testing.T) *world {
	w := &world{t: t, set: &memory{m: map[string][]byte{}}}
	old := shared
	shared = &http.Client{Transport: w}
	oldDefault := http.DefaultTransport
	http.DefaultTransport = w
	log := slog.New(slog.DiscardHandler)
	n := alert.New(w.set, log)
	if _, err := n.SetConfig(t.Context(), alert.Config{WebhookURL: "https://hook.test/x"}); err != nil {
		t.Fatal(err)
	}
	w.s = &Sender{Settings: w.set, Alerts: n, Log: log, Version: "2.2.0",
		Build: func(context.Context) (Report, error) { return Report{Instance: Instance{Name: "One"}}, nil },
		Stats: func(_ context.Context, after map[string]int64, start time.Time) (out []Stat, _ error) {
			now := time.Now().Unix()
			for ts := max(start.Unix(), after[Main]+1) / 300 * 300; ts <= now-300; ts += 300 {
				if ts > after[Main] {
					out = append(out, Stat{Server: Main, T: ts})
				}
			}
			return out, nil
		}}
	w.s.Attach()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.s.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done; shared, http.DefaultTransport = old, oldDefault })
	return w
}

// A restart before Bridge took any average, as on a new server, must not
// leave the sender without a place to note them.
func TestRestartRightAfterJoining(t *testing.T) {
	w := newWorld(t)
	w.s.Stats = func(context.Context, map[string]int64, time.Time) ([]Stat, error) { return nil, nil }
	if err := w.s.Join(t.Context(), Code{URL: "https://bridge.test", Secret: "x"}); err != nil {
		t.Fatal(err)
	}
	n := &Sender{Settings: w.set, Alerts: w.s.Alerts, Log: w.s.Log, Version: "x", Build: w.s.Build,
		Stats: func(context.Context, map[string]int64, time.Time) ([]Stat, error) {
			return []Stat{{Server: Main, T: 300}}, nil
		}}
	n.Attach()
	n.init(t.Context())
	n.send(t.Context())
	if n.told[Main] != 300 {
		t.Errorf("told %v", n.told)
	}
}

func (w *world) join(alerts bool) {
	w.t.Helper()
	if err := w.s.Join(w.t.Context(), Code{URL: "https://bridge.test", Secret: "x"}); err != nil {
		w.t.Fatal(err)
	}
	if alerts {
		if err := w.s.SetAlerts(w.t.Context(), true); err != nil {
			w.t.Fatal(err)
		}
	}
	time.Sleep(10 * time.Second)
}

func (w *world) raise(title string) {
	_ = w.s.Alerts.Send(context.Background(), alert.Alert{Kind: "operation_failed", Severity: "warning", Title: title}, "", 0)
}

func TestReportsEvery30Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		time.Sleep(time.Hour)
		if n := len(w.reports()); n != 0 {
			t.Fatalf("%d reports without a Bridge", n)
		}
		w.join(false)
		w.set_(func() { w.got = nil })
		time.Sleep(10 * time.Minute)
		if n := len(w.reports()); n < 19 || n > 21 {
			t.Errorf("%d reports in 10 minutes", n)
		}
		// Many changes at once make a few reports, not one each.
		w.set_(func() { w.got = nil })
		for range 100 {
			w.s.Soon()
			time.Sleep(200 * time.Millisecond)
		}
		if n := len(w.reports()); n < 3 || n > 5 {
			t.Errorf("%d reports in 20 busy seconds", n)
		}
	})
}

// After an outage the averages of the last day follow, each once.
func TestStatsCatchUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(false)
		w.set_(func() { w.bridge = func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(502) } })
		time.Sleep(30 * time.Hour)
		w.set_(func() { w.bridge, w.got = nil, nil })
		time.Sleep(time.Hour)
		seen := map[int64]int{}
		for _, r := range w.reports() {
			for _, x := range r.Stats {
				seen[x.T]++
			}
		}
		if len(seen) < 25*12-2 || len(seen) > 25*12+2 {
			t.Errorf("%d averages, want a day and an hour of them", len(seen))
		}
		for ts, n := range seen {
			if n != 1 {
				t.Errorf("the average of %d was sent %d times", ts, n)
			}
		}
	})
}

func TestAlertsSwitchOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(false)
		w.raise("A")
		time.Sleep(time.Minute)
		if got := w.ownTitles(); got != "A" {
			t.Errorf("own channel got %q", got)
		}
		as := w.alerts()
		if len(as) != 1 || as[0].Send || as[0].Failed || len(as[0].Channels) != 1 || as[0].Channels[0] != "webhook" {
			t.Errorf("Bridge got %+v", as)
		}
	})
}

func TestAlertsThroughBridge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(true)
		w.raise("A")
		if r := w.s.Alerts.Recent(); len(r) != 1 || !r[0].Results[0].Pending {
			t.Errorf("recent = %+v", r)
		}
		time.Sleep(time.Hour)
		if as := w.alerts(); len(as) != 1 || !as[0].Send || as[0].Title != "A" {
			t.Errorf("Bridge got %+v", as)
		}
		if got := w.ownTitles(); got != "" {
			t.Errorf("own channel got %q too", got)
		}
		if r := w.s.Alerts.Recent(); len(r) != 1 || r[0].Results[0].Pending || r[0].Results[0].Channel != "bridge" {
			t.Errorf("recent = %+v", r)
		}
	})
}

// An alert Bridge hasn't accepted in 2 minutes goes out through the
// instance's own channels, once, and Bridge hears of it later. After ten
// minutes the instance says that Bridge is gone, and once more when it is
// back.
func TestAlertsWhileBridgeIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(true)
		w.set_(func() { w.bridge = func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(502) } })
		w.raise("A")
		time.Sleep(110 * time.Second)
		if got := w.ownTitles(); got != "" {
			t.Errorf("before 2 minutes: %q", got)
		}
		time.Sleep(20 * time.Second)
		if got := w.ownTitles(); got != "A" {
			t.Errorf("after 2 minutes: %q", got)
		}
		time.Sleep(time.Hour)
		if got := w.ownTitles(); got != "A, Boatyard Bridge can't be reached" {
			t.Errorf("after an hour: %q", got)
		}
		w.set_(func() { w.bridge, w.got = nil, nil })
		time.Sleep(time.Minute)
		if got := w.ownTitles(); got != "A, Boatyard Bridge can't be reached, Boatyard Bridge is reachable again" {
			t.Errorf("when it is back: %q", got)
		}
		titles := map[string]bool{}
		for _, a := range w.alerts() {
			if a.Send {
				t.Errorf("Bridge should send %q again", a.Title)
			}
			titles[a.Title] = true
		}
		if !titles["A"] || len(titles) != 3 {
			t.Errorf("Bridge lists %v", titles)
		}
	})
}

// When the instance's own channels fail as well, Bridge still gets it.
func TestAlertNobodyTook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(true)
		w.set_(func() {
			w.ownBad = true
			w.bridge = func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(502) }
		})
		w.raise("A")
		time.Sleep(5 * time.Hour)
		w.set_(func() { w.bridge, w.got = nil, nil })
		time.Sleep(time.Minute)
		n := 0
		for _, a := range w.alerts() {
			if a.Title == "A" && a.Send {
				n++
			}
		}
		if n != 1 {
			t.Errorf("Bridge got it %d times: %+v", n, w.alerts())
		}
		w.set_(func() { w.ownBad = false })
		time.Sleep(time.Hour)
		if got := w.ownTitles(); strings.Contains(got, "A,") || got == "A" {
			t.Errorf("own channels sent it too: %q", got)
		}
	})
}

// Removed on Bridge: the instance stops reporting and sends its alerts
// itself.
func TestRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(true)
		w.set_(func() {
			w.bridge = func(rw http.ResponseWriter, _ *http.Request) {
				rw.WriteHeader(401)
				_, _ = io.WriteString(rw, `{"error":{"code":"unknown_instance","message":"x"}}`)
			}
		})
		w.raise("A")
		time.Sleep(time.Minute)
		l, _ := w.s.Link(t.Context())
		if l == nil || !l.Removed || l.Alerts {
			t.Errorf("link = %+v", l)
		}
		w.raise("B")
		time.Sleep(time.Hour)
		if got := w.ownTitles(); got != "A, B" && got != "B, A" {
			t.Errorf("own channels got %q", got)
		}
	})
}

// Something else in front of Bridge that refuses is not a removal.
func TestStrangeAnswersAreNoRemoval(t *testing.T) {
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"401":      func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) },
		"page":     func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") },
		"other":    func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") },
		"redirect": func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Location", "/login"); w.WriteHeader(302) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.join(false)
				w.set_(func() { w.bridge = h })
				time.Sleep(time.Minute)
				if l, st := w.s.Link(t.Context()); l == nil || l.Removed || st.Error == "" {
					t.Errorf("link %+v, state %+v", l, st)
				}
			})
		})
	}
}

// A Bridge without channels doesn't swallow alerts.
func TestBridgeWithoutChannels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(true)
		w.set_(func() {
			w.bridge = func(rw http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(rw, `{"accepted":true,"noChannels":true}`)
			}
		})
		w.raise("A")
		time.Sleep(20 * time.Second)
		w.raise("B")
		if got := w.ownTitles(); got != "A, B" {
			t.Errorf("own channels got %q", got)
		}
	})
}

// Alerts survive a restart of Boatyard, and Leave leaves none behind.
func TestOutboxSurvivesAndLeave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.join(true)
		w.set_(func() { w.bridge = func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(502) } })
		w.raise("A")
		again := &Sender{Settings: w.set, Alerts: alert.New(w.set, w.s.Log), Log: w.s.Log, Build: w.s.Build, Stats: w.s.Stats}
		again.Attach()
		again.init(t.Context())
		if len(again.outbox) != 1 || again.outbox[0].Title != "A" || !again.outbox[0].Send {
			t.Errorf("after a restart: %+v", again.outbox)
		}
		if err := w.s.Leave(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if got := w.ownTitles(); got != "A" {
			t.Errorf("own channels got %q", got)
		}
		if l, _ := w.s.Link(t.Context()); l != nil {
			t.Error("still connected")
		}
	})
}

func TestCode(t *testing.T) {
	c, err := ParseCode(" " + Code{URL: "https://bridge.example.com/instances", Secret: "s"}.String()[:20] + "\n" + Code{URL: "https://bridge.example.com/instances", Secret: "s"}.String()[20:])
	if err != nil || c.URL != "https://bridge.example.com" || c.Secret != "s" {
		t.Errorf("%+v, %v", c, err)
	}
	for _, bad := range []string{"", "x", "pfb_", "pfb_e30", Code{URL: "file:///etc", Secret: "s"}.String(), Code{URL: "https://a:b@c", Secret: "s"}.String()} {
		if _, err := ParseCode(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPlainHTTPOnlyPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"accepted":true}`) }))
	defer srv.Close()
	var r Reply
	if err := call(t.Context(), srv.URL, ReportPath, "t", "1", 1, &r); err != nil || !r.Accepted {
		t.Errorf("loopback: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := call(ctx, "http://203.0.113.7", ReportPath, "t", "1", 1, &r); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("public address: %v", err)
	}
}

func TestText(t *testing.T) {
	if got := Text("dial postgres://app:s3cret@db:5432/x failed, http://ok.example.com:80/a@b"); got != "dial postgres://app:…@db:5432/x failed, http://ok.example.com:80/a@b" {
		t.Error(got)
	}
	if got := Text(strings.Repeat("ż", 400)); len([]rune(got)) != 300 {
		t.Error(len([]rune(got)))
	}
}
