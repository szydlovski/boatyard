package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"

	"boatyard/internal/proxy"
	"boatyard/internal/spec"
	"boatyard/internal/tailnet"
)

// withTailscale gives the server a Tailscale network of its own to join.
func withTailscale(t *testing.T, f *full) *testcontrol.Server {
	t.Helper()
	netns.SetEnabled(false)
	envknob.Setenv("TS_DEBUG_ACME_DIRECTORY_URL", "http://127.0.0.1:1/") // no certificates
	quiet := func(string, ...any) {}
	c := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, quiet, "127.0.0.1"), MagicDNSDomain: "tail-test.ts.net",
		DNSConfig: &tailcfg.DNSConfig{Proxied: true}, Logf: quiet, DefaultNodeCapabilities: &tailcfg.NodeCapMap{}}
	c.HTTPTestServer = httptest.NewUnstartedServer(c)
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	t.Setenv("BOATYARD_TAILSCALE_CONTROL", c.HTTPTestServer.URL)
	tn, err := tailnet.New(f.st, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tn.Close)
	f.s.tailnet = tn
	f.eng.SetTailnet(tn)
	t.Cleanup(f.eng.CloseTailnet)
	tn.OnChange(f.s.tailnetChanged)
	tn.Start()
	return c
}

func TestTailscaleSettings(t *testing.T) {
	f := fullServer(t)
	c := withTailscale(t, f)
	c.RequireAuth = true
	const at = "/api/v1/system/tailscale"
	var v tailscaleView
	f.want(200, "GET", at, nil, &v)
	if v.Enabled || v.Panel || v.Main.State != tailnet.StateOff || !strings.Contains(v.Policy, "reaches nothing") {
		t.Fatalf("%+v", v)
	}
	f.want(400, "PUT", at, map[string]any{"hostname": "not a name"}, nil)
	f.want(400, "PUT", at, map[string]any{"key": "hunter2"}, nil)
	_, raw := f.do("PUT", at, map[string]any{"key": "tskey-client-secret-1"}, &v)
	if v.KeyKind != "oauth" || strings.Contains(raw, "secret-1") {
		t.Fatalf("key: %s", raw)
	}
	f.want(200, "PUT", at, map[string]any{"panel": true}, &v) // the key stays
	if v.KeyKind != "oauth" || !v.Panel {
		t.Fatalf("%+v", v)
	}
	f.want(200, "PUT", at, map[string]any{"key": "", "enabled": true, "hostname": "boatyard-x"}, &v)
	for end := time.Now().Add(30 * time.Second); v.Main.LoginURL == "" && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		f.want(200, "GET", at, nil, &v)
	}
	if v.Main.State != tailnet.StateLogin || v.KeyKind != "" {
		t.Fatalf("%+v", v.Main)
	}
	if out := f.s.attentionTailscale(t.Context(), nil, time.Now()); len(out) != 1 || !strings.Contains(out[0].Message, "isn't signed in") {
		t.Errorf("attention: %+v", out)
	}
	if !c.CompleteAuth(v.Main.LoginURL) {
		t.Fatal("not a link of that network")
	}
	for end := time.Now().Add(30 * time.Second); v.Main.State != tailnet.StateRunning && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		f.want(200, "GET", at, nil, &v)
	}
	if v.PanelURL != "http://boatyard-x.tail-test.ts.net" || v.Network != "tail-test.ts.net" {
		t.Errorf("%+v", v)
	}
	f.want(200, "DELETE", at, nil, &v)
	if v.Enabled || v.Main.State != tailnet.StateOff {
		t.Errorf("%+v", v)
	}
}

func TestAccessPolicy(t *testing.T) {
	find := func(h string) (tailnet.Device, bool) {
		return tailnet.Device{Name: "nas", IPs: []string{"fd7a:115c:a1e0::1", "100.64.0.9"}}, h == "nas"
	}
	got := accessPolicy([]string{"tag:boatyard"}, []tailscaleReach{{From: "a", Device: "nas", Port: 9000}, {Device: "nas", Port: 22}, {Device: "nas", Port: 9000}, {Device: "gone", Port: 1}}, find)
	for _, want := range []string{`"tag:boatyard": ["autogroup:admin"]`, `{"src": ["autogroup:member"], "dst": ["*"], "ip": ["*"]}`,
		`{"src": ["tag:boatyard"], "dst": ["100.64.0.9"], "ip": ["tcp:22", "tcp:9000"]}`, "// gone isn't on the network yet"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if strings.Count(got, `"dst": ["*"]`) != 1 {
		t.Error("Boatyard may reach everything")
	}
}

// A service that is only open on the Tailscale network has no public route,
// and its private one is not where the proxy answers the internet.
func TestPrivateServiceIsNotPublic(t *testing.T) {
	f := fullServer(t)
	withTailscale(t, f)
	f.want(200, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "apps.example.com"}, nil)
	// A static site without domains would otherwise get a generated address.
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	private := map[string]any{"private": map[string]any{"name": "notes"}}
	s := createService(t, f, "notes", map[string]any{"kind": "static", "git": map[string]any{"repo": "https://example.com/x.git"}, "tailscale": private})
	if err := f.st.MarkDeployed(t.Context(), s.ID, 1, "site:1"); err != nil {
		t.Fatal(err)
	}
	v, _ := f.st.Service(t.Context(), s.ID)
	sp := v.Spec
	if sp.Tailscale == nil || sp.Tailscale.Private.Port != 80 {
		t.Fatalf("saved %+v", sp.Tailscale)
	}
	routes, err := f.eng.Routes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.ServiceID == s.ID {
			t.Errorf("public route %+v", r)
		}
	}
	// A second service can't take the name, nor can this server.
	var apiErr struct{ Error struct{ Code string } }
	f.want(409, "PUT", "/api/v1/system/tailscale", map[string]any{"hostname": "notes"}, &apiErr)
	other := &spec.Service{Kind: spec.KindApp, Image: "nginx", Tailscale: &spec.Tailscale{Private: &spec.Private{Name: "notes", Port: 80}}}
	other.Normalize("other")
	if err := f.s.privateClash(t.Context(), "", other); err == nil {
		t.Error("two services with one name")
	}
	if ws := f.s.tailscaleWarnings(t.Context(), sp); len(ws) != 1 || !strings.Contains(ws[0], "isn't connected") {
		t.Errorf("%v", ws)
	}
	if lost, err := f.s.lostSettings(t.Context(), "2.4.0"); err != nil || len(lost) != 2 || !strings.Contains(lost[0], "Open to everyone") || !strings.Contains(lost[1], "notes") {
		t.Errorf("going back to 2.4.0: %v %v", lost, err)
	}
}

func TestCaddyPrivateRoutes(t *testing.T) {
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("set CADDY_BIN to a caddy binary")
	}
	dir, err := os.MkdirTemp("", "pfy") // short: a socket's path may have 108 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s for=%s proto=%s fhost=%s service=%q", r.Host, r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Forwarded-Proto"),
			r.Header.Get("X-Forwarded-Host"), r.Header.Get(proxy.PrivateServiceHeader)+r.Header.Get(proxy.PrivateClientHeader))
	}))
	defer app.Close()
	port := freePort(t)
	c := proxy.New(proxy.Config{HTTPPort: port, HTTPSPort: freePort(t), AdminSocket: proxy.AdminSocketPath(dir)})
	c.SetPrivate([]proxy.Route{{ServiceID: "svc_1", Upstream: strings.TrimPrefix(app.URL, "http://")}, {ServiceID: "svc_2", Stopped: true}})
	b, _ := json.Marshal(c.Render(nil))
	file := filepath.Join(dir, "c.json")
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(b), proxy.AdminSocketMount, dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "--config", file)
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	sock := proxy.PrivateSocketPath(dir)
	private := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", sock)
	}}}
	ask := func(cl *http.Client, base, id string) string {
		req, _ := http.NewRequest("GET", base+"/", nil)
		req.Host = "notes.tail-test.ts.net"
		req.Header.Set(proxy.PrivateServiceHeader, id)
		req.Header.Set(proxy.PrivateClientHeader, "100.64.0.7")
		req.Header.Set(proxy.PrivateProtoHeader, "https")
		req.Header.Set("X-Forwarded-For", "6.6.6.6")
		res, err := cl.Do(req)
		if err != nil {
			return err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return fmt.Sprintf("%d %s", res.StatusCode, b)
	}
	want := `200 host=notes.tail-test.ts.net for=100.64.0.7 proto=https fhost=notes.tail-test.ts.net service=""`
	got := ""
	for range 200 {
		if got = ask(private, "http://private", "svc_1"); got == want {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := ask(private, "http://private", "svc_2"); !strings.HasPrefix(got, "503") {
		t.Error("stopped:", got)
	}
	if got := ask(private, "http://private", "svc_3"); !strings.HasPrefix(got, "404") {
		t.Error("unknown:", got)
	}
	// From the internet the same request finds nothing.
	if got := ask(http.DefaultClient, fmt.Sprintf("http://127.0.0.1:%d", port), "svc_1"); got != "404 " {
		t.Error("public port:", got)
	}
}
