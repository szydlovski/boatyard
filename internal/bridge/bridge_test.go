package bridge

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"boatyard/internal/report"
	"boatyard/internal/secret"
)

// bench is a Bridge with a clock of its own and a webhook that listens.
type bench struct {
	*testing.T
	dir   string
	st    *Store
	b     *Bridge
	h     http.Handler
	mu    sync.Mutex
	clock time.Time
	heard []string // titles
	names []string // instances
	deaf  bool     // the webhook answers 500
	hook  *httptest.Server
}

func newBench(t *testing.T) *bench {
	x := &bench{T: t, dir: t.TempDir(), clock: time.Now().UTC().Truncate(time.Second)}
	x.hook = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Title, Instance string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		x.mu.Lock()
		defer x.mu.Unlock()
		if x.deaf {
			w.WriteHeader(500)
			return
		}
		x.heard, x.names = append(x.heard, m.Title), append(x.names, m.Instance)
	}))
	t.Cleanup(x.hook.Close)
	x.start()
	t.Cleanup(func() { x.st.Close() })
	return x
}

func (x *bench) start() {
	x.Helper()
	box, err := secret.Open(filepath.Join(x.dir, "master.key"))
	if err != nil {
		x.Fatal(err)
	}
	if x.st, err = OpenStore(filepath.Join(x.dir, "bridge.db"), box); err != nil {
		x.Fatal(err)
	}
	if err := Setup(context.Background(), x.st); err != nil {
		x.Fatal(err)
	}
	if x.b, err = New(context.Background(), x.st, "", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		x.Fatal(err)
	}
	x.b.now = func() time.Time { return x.clock }
	x.b.grace = x.clock
	x.h = NewServer(x.b, Options{Token: "secret-token", Version: "0.1.0"}).Handler()
}

func (x *bench) restart() { x.st.Close(); x.start() }

func (x *bench) call(method, path, token string, in, out any) int {
	x.Helper()
	var body bytes.Buffer
	if in != nil {
		_ = json.NewEncoder(&body).Encode(in)
	}
	r := httptest.NewRequest(method, path, &body)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			x.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
	return w.Code
}

func (x *bench) admin(method, path string, in, out any) {
	x.Helper()
	if c := x.call(method, path, "secret-token", in, out); c/100 != 2 {
		x.Fatalf("%s %s: HTTP %d", method, path, c)
	}
}

func (x *bench) listen() {
	x.Helper()
	x.admin("PUT", "/api/v1/system/alerts", map[string]any{"webhookUrl": x.hook.URL}, nil)
}

type joined struct{ id, token, name string }

func (x *bench) join(name string) joined {
	x.Helper()
	var c struct{ Code string }
	x.admin("POST", "/api/v1/join-codes", map[string]string{"url": "https://bridge.example.com"}, &c)
	code, err := report.ParseCode(c.Code)
	if err != nil || code.URL != "https://bridge.example.com" {
		x.Fatalf("code %q: %v", c.Code, err)
	}
	var w report.Welcome
	if s := x.call("POST", report.JoinPath, "", report.Hello{Secret: code.Secret, Name: name}, &w); s != 200 {
		x.Fatalf("join: HTTP %d", s)
	}
	if s := x.call("POST", report.JoinPath, "", report.Hello{Secret: code.Secret, Name: name}, nil); s != 403 {
		x.Fatalf("a join code worked twice: HTTP %d", s)
	}
	return joined{w.Instance, w.Token, name}
}

func (x *bench) report(j joined, change ...func(*report.Report)) report.Reply {
	x.Helper()
	r := report.Report{Format: 1, Boot: "boot-1", At: x.clock, Instance: report.Instance{Name: j.name, Version: "2.2.0", Panel: "https://panel.example.com"}}
	for _, f := range change {
		f(&r)
	}
	var ans report.Reply
	if s := x.call("POST", report.ReportPath, j.token, r, &ans); s != 200 || !ans.Accepted {
		x.Fatalf("report of %s: HTTP %d %+v", j.name, s, ans)
	}
	return ans
}

// pass lets time go by in steps of 10 seconds; those named report every 30.
func (x *bench) pass(d time.Duration, up ...joined) {
	x.Helper()
	for i := 0; i < int(d/(10*time.Second)); i++ {
		x.clock = x.clock.Add(10 * time.Second)
		if x.clock.Unix()/10%3 == 0 {
			for _, j := range up {
				x.report(j)
			}
		}
		x.b.watch(context.Background())
		x.b.deliver(context.Background())
	}
}

func (x *bench) expect(titles ...string) {
	x.Helper()
	x.mu.Lock()
	defer x.mu.Unlock()
	if !slices.Equal(x.heard, titles) {
		x.Fatalf("alerts sent:\n  %q\nwant:\n  %q", x.heard, titles)
	}
	x.heard, x.names = nil, nil
}

func TestOneInstanceGoesQuiet(t *testing.T) {
	x := newBench(t)
	x.listen()
	a, b := x.join("Alpha"), x.join("Beta")
	x.pass(5*time.Minute, a, b)
	x.expect()
	x.pass(3*time.Minute, b)
	x.expect("Alpha is quiet")
	x.pass(23*time.Hour, b)
	x.expect()
	x.pass(2*time.Hour, b)
	x.expect("Alpha is quiet") // once a day
	x.restart()                // which doesn't make it forget
	x.pass(5*time.Minute, b)
	x.expect()
	x.pass(5*time.Minute, a, b)
	x.expect("Alpha reports again")

	var got struct{ Alerts []alertRow }
	x.admin("GET", "/api/v1/alerts?instance="+a.id, nil, &got)
	if len(got.Alerts) != 3 || got.Alerts[0].Kind != "instance_back" || got.Alerts[0].State != stateSent || got.Alerts[0].Link != "https://bridge.example.com/instances/"+a.id {
		t.Fatalf("alerts kept: %+v", got.Alerts)
	}
}

func TestOnlyInstanceGoesQuiet(t *testing.T) {
	x := newBench(t)
	x.listen()
	a := x.join("Alpha")
	x.pass(time.Minute, a)
	x.pass(3 * time.Minute)
	x.expect("Alpha is quiet")
	x.pass(time.Minute, a)
	x.expect("Alpha reports again")
}

func TestEveryInstanceGoesQuiet(t *testing.T) {
	x := newBench(t)
	x.listen()
	a, b, c := x.join("Alpha"), x.join("Beta"), x.join("Gamma")
	x.pass(time.Minute, a, b, c)
	x.report(b)
	x.pass(3 * time.Minute)
	x.expect("Every instance went quiet at once")
	x.pass(10 * time.Minute)
	x.expect()
	// One of them doesn't come back.
	x.pass(time.Minute, a, b)
	x.expect("Instances report to Bridge again")
	x.pass(3*time.Minute, a, b)
	x.expect("Gamma is quiet")
	// It is known to be quiet, so the other two are "every instance" now.
	x.pass(5 * time.Minute)
	x.expect("Every instance went quiet at once")
}

func TestQuietOneAfterAnother(t *testing.T) {
	x := newBench(t)
	x.listen()
	a, b := x.join("Alpha"), x.join("Beta")
	x.pass(time.Minute, a, b)
	x.pass(time.Minute, b)
	x.pass(5 * time.Minute) // both, a minute apart
	x.expect("Every instance went quiet at once")
}

func TestRestartIsNotSilence(t *testing.T) {
	x := newBench(t)
	x.listen()
	a, b := x.join("Alpha"), x.join("Beta")
	x.report(a)
	x.report(b)
	x.clock = x.clock.Add(time.Hour) // Bridge was off
	x.restart()
	x.pass(time.Minute)
	x.pass(time.Minute, a, b)
	x.expect()
}

func alertsOf(as ...report.Alert) func(*report.Report) {
	return func(r *report.Report) { r.ThroughBridge, r.Alerts = true, as }
}

func TestSendsAnInstancesAlerts(t *testing.T) {
	x := newBench(t)
	a := x.join("Alpha")
	al := report.Alert{ID: "alr_1", At: x.clock, Kind: "disk_low", Severity: "critical", Title: "Disk is filling up", Send: true}
	if r := x.report(a, alertsOf(al)); !r.NoChannels {
		t.Fatal("Bridge took an alert it can't send")
	}
	x.listen()
	if r := x.report(a, alertsOf(al)); r.NoChannels {
		t.Fatal("Bridge says it has no channels")
	}
	x.report(a, alertsOf(al)) // the answer was lost: it asks again
	x.b.deliver(context.Background())
	if !slices.Equal(x.names, []string{"Alpha"}) {
		t.Fatalf("the alert is said to be from %q", x.names)
	}
	x.expect("Disk is filling up")
	x.report(a, alertsOf(al))
	x.b.deliver(context.Background())
	x.expect()

	// One the instance sent itself is only listed.
	x.report(a, alertsOf(report.Alert{ID: "alr_2", At: x.clock, Kind: "backup_failed", Severity: "warning", Title: "Backup failed", Failed: true}))
	x.b.deliver(context.Background())
	x.expect()
	var got struct{ Alerts []alertRow }
	x.admin("GET", "/api/v1/alerts", nil, &got)
	how := map[string]string{}
	for _, y := range got.Alerts {
		how[y.ID] = y.Via + " " + y.State + " " + strings.Join(y.Channels, ",")
	}
	if len(how) != 2 || how["alr_1"] != "bridge sent webhook" || how["alr_2"] != "instance failed " {
		t.Fatalf("%v", how)
	}
}

func TestAcceptedAlertSurvives(t *testing.T) {
	x := newBench(t)
	x.listen()
	a := x.join("Alpha")
	x.deaf = true
	x.report(a, alertsOf(report.Alert{ID: "alr_1", At: x.clock, Title: "Deploy failed", Send: true}))
	x.b.deliver(context.Background())
	x.restart()
	x.b.deliver(context.Background())
	x.expect()
	x.deaf = false
	x.pass(2*time.Minute, a)
	x.expect("Deploy failed")

	// One that can't be sent for long is given up, and shown as such.
	x.deaf = true
	x.report(a, alertsOf(report.Alert{ID: "alr_2", At: x.clock, Title: "Deploy failed", Send: true}))
	x.pass(time.Hour, a)
	list, err := x.st.queryAlerts(context.Background(), `WHERE id='alr_2'`)
	if err != nil || len(list) != 1 || list[0].State != stateFailed || list[0].Error == "" {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestTwoMachinesAsOne(t *testing.T) {
	x := newBench(t)
	a := x.join("Alpha")
	boot := func(s string) func(*report.Report) { return func(r *report.Report) { r.Boot = s } }
	twice := func() bool {
		var v instanceView
		x.admin("GET", "/api/v1/instances/"+a.id, nil, &v)
		return v.Twice
	}
	x.report(a, boot("one"))
	x.report(a, boot("two")) // a restart
	x.report(a, boot("two"))
	if twice() {
		t.Fatal("a restart looks like two machines")
	}
	x.report(a, boot("one"))
	if !twice() {
		t.Fatal("two machines weren't noticed")
	}
	x.clock = x.clock.Add(2 * time.Hour)
	x.report(a, boot("one"))
	if twice() {
		t.Fatal("the warning stays for good")
	}
}

func TestRemovedInstance(t *testing.T) {
	x := newBench(t)
	x.listen()
	a, b := x.join("Alpha"), x.join("Beta")
	x.report(a, func(r *report.Report) { r.Stats = []report.Stat{{Server: "local", T: x.clock.Unix(), CPU: 5}} })
	x.report(b)
	x.admin("DELETE", "/api/v1/instances/"+a.id, nil, nil)
	var e struct{ Error struct{ Code string } }
	if s := x.call("POST", report.ReportPath, a.token, report.Report{}, &e); s != 401 || e.Error.Code != report.CodeRemoved {
		t.Fatalf("HTTP %d %+v", s, e)
	}
	if s := x.call("POST", report.LeavePath, b.token, struct{}{}, nil); s != 200 {
		t.Fatalf("leave: HTTP %d", s)
	}
	x.restart()
	x.pass(5 * time.Minute)
	x.expect()
	var n int
	if err := x.st.db.QueryRow(`SELECT (SELECT count(*) FROM stats)+(SELECT count(*) FROM instances)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows left: %v", n, err)
	}
}

func TestReportIsTidied(t *testing.T) {
	x := newBench(t)
	a := x.join("Alpha")
	x.report(a, func(r *report.Report) {
		r.Instance.Panel = "javascript:alert(1)"
		r.Instance.Name = "Al\npha\u202e" + strings.Repeat("x", 500)
		for i := range maxServers + 5 {
			r.Servers = append(r.Servers, report.Server{ID: fmt.Sprint(i), Now: &report.Stat{DiskUsed: 1 << 63, DiskTotal: 1 << 63}})
		}
		r.Services = []report.Service{{ID: "s", URLs: []string{"javascript:alert(1)", "https://ok.example.com"}}}
		r.Alerts = []report.Alert{{ID: "1", Title: "Up", Link: "data:text/html,x", At: x.clock.Add(99 * time.Hour)}, {ID: "", Title: "nameless"}}
		r.Stats = []report.Stat{{Server: "local", T: 1}, {Server: "local", T: x.clock.Unix() + 1e6}, {Server: "local", T: x.clock.Unix(), DiskUsed: 1 << 63}}
	})
	var v struct {
		instanceView
		Servers  []report.Server
		Services []report.Service
		Alerts   []alertRow
	}
	x.admin("GET", "/api/v1/instances/"+a.id, nil, &v)
	if v.Panel != "" || strings.ContainsAny(v.Name, "\n\u202e") || len([]rune(v.Name)) != 80 {
		t.Errorf("name %q, panel %q", v.Name, v.Panel)
	}
	if len(v.Servers) != maxServers || !slices.Equal(v.Services[0].URLs, []string{"https://ok.example.com"}) {
		t.Errorf("%d servers, %q", len(v.Servers), v.Services[0].URLs)
	}
	if len(v.Alerts) != 1 || v.Alerts[0].Link != "" || !v.Alerts[0].At.Equal(x.clock) {
		t.Errorf("alerts %+v", v.Alerts)
	}
	var st struct{ Points []report.Stat }
	x.admin("GET", "/api/v1/instances/"+a.id+"/stats?server=local&hours=720", nil, &st)
	if len(st.Points) != 1 {
		t.Errorf("points %+v", st.Points)
	}
}

func TestReportLimits(t *testing.T) {
	x := newBench(t)
	a := x.join("Alpha")
	var bomb bytes.Buffer
	z := gzip.NewWriter(&bomb)
	for range 64 {
		_, _ = z.Write(make([]byte, 1<<20))
	}
	_ = z.Close()
	r := httptest.NewRequest("POST", report.ReportPath, &bomb)
	r.Header.Set("Authorization", "Bearer "+a.token)
	r.Header.Set("Content-Encoding", "gzip")
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatalf("a report that unpacks to 64 MB: HTTP %d", w.Code)
	}
	last := 0
	for range reportBurst + 1 {
		last = x.call("POST", report.ReportPath, a.token, report.Report{}, nil)
	}
	if last != 429 {
		t.Fatalf("too many reports: HTTP %d", last)
	}
	x.clock = x.clock.Add(time.Minute)
	x.report(a)
}

func TestExpiredJoinCode(t *testing.T) {
	x := newBench(t)
	var c struct{ Code string }
	x.admin("POST", "/api/v1/join-codes", map[string]string{"url": "https://bridge.example.com"}, &c)
	code, _ := report.ParseCode(c.Code)
	x.clock = x.clock.Add(time.Hour)
	if s := x.call("POST", report.JoinPath, "", report.Hello{Secret: code.Secret}, nil); s != 403 {
		t.Fatalf("HTTP %d", s)
	}
}

func TestPrune(t *testing.T) {
	x := newBench(t)
	a := x.join("Alpha")
	x.report(a, func(r *report.Report) {
		r.Stats = []report.Stat{{Server: "local", T: x.clock.Unix()}}
		r.Alerts = []report.Alert{{ID: "1", Title: "Old", At: x.clock}}
	})
	count := func() (stats, alerts int) {
		_ = x.st.db.QueryRow(`SELECT (SELECT count(*) FROM stats),(SELECT count(*) FROM alerts)`).Scan(&stats, &alerts)
		return
	}
	for _, y := range []struct {
		after         time.Duration
		stats, alerts int
	}{{29 * 24 * time.Hour, 1, 1}, {31 * 24 * time.Hour, 0, 1}, {91 * 24 * time.Hour, 0, 0}} {
		if err := x.st.prune(context.Background(), x.clock.Add(y.after)); err != nil {
			t.Fatal(err)
		}
		if s, n := count(); s != y.stats || n != y.alerts {
			t.Errorf("after %s: %d stats, %d alerts", y.after, s, n)
		}
	}
}

// Reports aren't all written to the disk, but nothing may get lost by that.
func TestWhatIsStored(t *testing.T) {
	x := newBench(t)
	x.listen()
	a := x.join("Alpha")
	stored := func() (name string, seen time.Time) {
		t.Helper()
		rows, err := x.st.instances(context.Background())
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rows[0].Name, rows[0].LastSeen
	}
	named := func(n string) func(*report.Report) { return func(r *report.Report) { r.Instance.Name = n } }
	x.report(a, named("one"))
	x.clock = x.clock.Add(30 * time.Second)
	x.report(a, named("two"))
	if n, _ := stored(); n != "one" {
		t.Errorf("stored %q right away", n)
	}
	x.clock = x.clock.Add(30 * time.Second)
	x.report(a, named("three"), func(r *report.Report) {
		r.Alerts = []report.Alert{{ID: "alr_1", At: x.clock, Title: "Deploy failed", Send: true}}
	})
	if n, _ := stored(); n != "three" {
		t.Errorf("an alert came, but %q is stored", n)
	}
	x.clock = x.clock.Add(30 * time.Second)
	x.report(a, named("four"))
	x.b.store() // Bridge stops
	if n, seen := stored(); n != "four" || !seen.Equal(x.clock) {
		t.Errorf("after stopping, %q of %s is stored", n, seen)
	}
	x.clock = x.clock.Add(storeEvery)
	x.report(a, named("five"))
	if n, _ := stored(); n != "five" {
		t.Errorf("after %s, %q is stored", storeEvery, n)
	}
}
