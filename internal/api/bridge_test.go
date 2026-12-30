package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"boatyard/internal/metrics"
	"boatyard/internal/report"
	"boatyard/internal/spec"
)

// fakeBridge takes reports and keeps them.
func fakeBridge(t *testing.T) (*httptest.Server, chan report.Report) {
	got := make(chan report.Report, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case report.JoinPath:
			_, _ = io.WriteString(w, `{"instance":"ins_1","token":"pfr_secret"}`)
		case report.ReportPath:
			z, _ := gzip.NewReader(r.Body)
			var x report.Report
			if err := json.NewDecoder(z).Decode(&x); err != nil {
				t.Error(err)
			}
			got <- x
			fallthrough
		default:
			_, _ = io.WriteString(w, `{"accepted":true}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func TestBridgeConnection(t *testing.T) {
	f := fullServer(t)
	srv, got := fakeBridge(t)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { f.s.BridgeLoop(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	const at = "/api/v1/system/bridge"
	code := report.Code{URL: srv.URL, Secret: "s"}.String()

	f.want(409, "PUT", at, map[string]any{"alerts": true}, nil) // only once connected
	f.want(400, "POST", at, map[string]any{"code": "nonsense"}, nil)
	var check struct{ URL string }
	f.want(200, "POST", at, map[string]any{"code": code, "check": true}, &check)
	var v bridgeView
	if f.want(200, "GET", at, nil, &v); check.URL != srv.URL || v.Connected {
		t.Fatalf("checking a code connected: %+v %+v", check, v)
	}
	raw := f.want(200, "POST", at, map[string]any{"code": code}, &v)
	if !v.Connected || v.Alerts || v.URL != srv.URL || strings.Contains(raw, "pfr_") {
		t.Fatalf("joined: %s", raw)
	}
	select {
	case r := <-got:
		if r.Instance.Version != "1.4.0" || len(r.Servers) != 1 || r.ThroughBridge {
			t.Errorf("first report: %+v", r)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report after joining")
	}
	if f.want(200, "PUT", at, map[string]any{"alerts": true}, &v); !v.Alerts {
		t.Error("the switch didn't turn on")
	}
	v = bridgeView{}
	if f.want(200, "DELETE", at, nil, &v); v.Connected || v.Alerts {
		t.Errorf("after disconnecting: %+v", v)
	}
}

// A report has what the design lists, and nothing that is secret.
func TestReportHoldsNoSecrets(t *testing.T) {
	f := fullServer(t)
	ctx := t.Context()
	p, err := f.st.CreateProject(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	env := p.Environments[0]
	sp := &spec.Service{Image: "nginx:1", Env: map[string]string{"API_KEY": "SECRET-env"}, Domains: []spec.Domain{{Host: "www.example.com", Port: 80}}}
	v, err := f.st.CreateService(ctx, env.ID, "web", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{time.Now().Add(-20 * time.Minute), time.Now().Add(-10 * time.Minute)} {
		b, _ := json.Marshal(metrics.Sample{T: at.Unix(), CPU: 12, MemUsed: 1, MemTotal: 4, Disks: map[string]metrics.Disk{"/a": {Used: 1, Total: 10}, "/b": {Used: 9, Total: 10}},
			Services: map[string]metrics.Usage{v.ID: {CPU: 3, Memory: 5}}})
		if err := f.st.SaveMetric(ctx, metrics.Local, 300, at, b); err != nil {
			t.Fatal(err)
		}
	}
	r, err := f.s.buildReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	if s := string(b); strings.Contains(s, "SECRET") || strings.Contains(s, "API_KEY") {
		t.Errorf("a secret left: %s", s)
	}
	i := slices.IndexFunc(r.Services, func(x report.Service) bool { return x.ID == v.ID })
	if i < 0 || r.Services[i].Server != report.Main || r.Services[i].Name != "web" || r.Services[i].Project != "acme" {
		t.Errorf("services = %+v", r.Services)
	}
	st, err := f.s.reportStats(ctx, map[string]int64{}, time.Now().Add(-time.Hour))
	if err != nil || len(st) != 2 || st[0].DiskUsed != 9 || st[0].T >= st[1].T {
		t.Errorf("stats = %+v, %v", st, err)
	}
	if st, _ = f.s.reportStats(ctx, map[string]int64{report.Main: st[0].T}, time.Now().Add(-time.Hour)); len(st) != 1 {
		t.Errorf("after the first was accepted: %+v", st)
	}
}

// The fields a report may have. Adding one here is a decision: the panel
// says what is sent, and must say so for the new one too
// (web/src/pages/settings/bridge.tsx).
func TestReportFieldsAreChosen(t *testing.T) {
	want := `Report: format boot at throughBridge instance servers services attention backups sites alerts stats
Instance: name version newer panel
Server: id name status lastSeen os docker cpus memory containers now
Stat: server t cpu load memUsed memTotal diskUsed diskTotal netRx netTx
Service: id project environment name kind server desired state health busy urls lastDeploy undeployed cpu memory
Item: kind level what message service server
Backups: jobs storage warnings
BackupJob: what service lastSuccess lastFailure error
Storage: name failingSince error
Site: host service checked down certUntil certError
Alert: id at kind severity title message link send channels failed`
	var got []string
	for _, x := range []any{report.Report{}, report.Instance{}, report.Server{}, report.Stat{}, report.Service{}, report.Item{}, report.Backups{}, report.BackupJob{}, report.Storage{}, report.Site{}, report.Alert{}} {
		ty := reflect.TypeOf(x)
		line := ty.Name() + ":"
		for i := range ty.NumField() {
			name, _, _ := strings.Cut(ty.Field(i).Tag.Get("json"), ",")
			line += " " + name
		}
		got = append(got, line)
	}
	if g := strings.Join(got, "\n"); g != want {
		t.Errorf("a report's fields changed:\n%s", g)
	}
}
