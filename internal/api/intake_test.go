package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"boatyard/internal/agent"
	"boatyard/internal/alert"
	"boatyard/internal/metrics"
)

// wait returns the alerts once n have come.
func (in *inbox) wait(t *testing.T, n int) []alert.Alert {
	t.Helper()
	var out []alert.Alert
	for end := time.Now().Add(5 * time.Second); len(out) < n; time.Sleep(5 * time.Millisecond) {
		if out = append(out, in.take()...); time.Now().After(end) {
			t.Fatalf("%d alerts, want %d: %+v", len(out), n, out)
		}
	}
	return out
}

// A report of another server is checked like the main server's own samples,
// by the same rules, and the alert says where.
func TestAgentReportsRaiseAlerts(t *testing.T) {
	f := fullServer(t)
	in := f.inbox(t, map[string]any{"cpuPercent": 80})
	var added struct {
		Server serverView `json:"server"`
		Token  string     `json:"token"`
	}
	f.want(201, "POST", "/api/v1/servers", map[string]any{"name": "node2"}, &added)
	report := func(res int, at time.Time, s metrics.Sample) {
		t.Helper()
		d, _ := json.Marshal(s)
		b, _ := json.Marshal(agent.Report{Samples: []agent.Sample{{Res: res, TS: at.Unix(), Data: d}}})
		if rec := f.raw("POST", "/api/v1/agent/report", added.Token, strings.NewReader(string(b)), nil); rec.Code != 204 {
			t.Fatalf("report: %d %s", rec.Code, rec.Body)
		}
	}
	now := time.Now()
	full := metrics.Sample{CPU: 85, Disks: map[string]metrics.Disk{"/": {Used: 98 << 30, Total: 100 << 30}}}
	report(300, now, full)
	got := in.wait(t, 2)
	for _, a := range got {
		if !strings.Contains(a.Title, "on node2") {
			t.Errorf("%+v doesn't say where", a)
		}
	}
	if k := kinds(got); k != "disk_low,cpu_high" && k != "cpu_high,disk_low" {
		t.Errorf("alerts %s", k)
	}
	// The same intake keeps the main server's samples, without a name.
	d, _ := json.Marshal(full)
	if err := f.s.metrics.Store.SaveMetric(context.Background(), metrics.Local, 300, now, d); err != nil {
		t.Fatal(err)
	}
	for _, a := range in.wait(t, 2) {
		if strings.Contains(a.Title, " on ") {
			t.Errorf("%+v", a)
		}
	}
	// Out of the accepted window: neither stored nor checked.
	report(300, now.Add(time.Hour), metrics.Sample{CPU: 1})
	time.Sleep(50 * time.Millisecond)
	if got := in.take(); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}
