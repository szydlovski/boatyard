package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"

	"boatyard/internal/ops"
	"boatyard/internal/proxy"
	"boatyard/internal/spec"
	"boatyard/internal/store"
	"boatyard/internal/tailnet"
)

// TestE2ETailscale: a network of the owner's with a NAS and a laptop. An app
// that may reach the NAS does, by name, also on a port this server
// publishes itself; another app doesn't. A private site and database answer
// the laptop, and nobody else.
func TestE2ETailscale(t *testing.T) {
	e := dockerEngine(t)
	if os.Geteuid() != 0 {
		t.Skip("only root can give this server the addresses apps reach devices at; tests.yml runs this test as root on its own")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, img := range []string{"caddy:2", "nginx:alpine", "redis:8-alpine"} {
		image(t, img)
	}
	if exec.Command("docker", "container", "inspect", CaddyName).Run() == nil {
		t.Skip("a Boatyard runs on this Docker; not touching it")
	}
	useCaddy(t, e)
	e.log = slog.New(slog.NewTextHandler(t.Output(), nil))
	// Some of GitHub's machines have a proxy of their own on 127.0.0.2:443,
	// which keeps Docker from publishing the port.
	https := 443
	if ln, err := net.Listen("tcp4", ":443"); err == nil {
		ln.Close()
	} else {
		https = 8443
		t.Logf("443 is taken here (%v): the proxy and the NAS use %d instead", err, https)
	}
	e.cfg.HTTPPort, e.cfg.HTTPSPort, e.cfg.AdminDir = 80, https, t.TempDir()
	e.caddy = proxy.New(proxy.Config{HTTPPort: 80, HTTPSPort: https, AdminSocket: proxy.AdminSocketPath(e.cfg.AdminDir)})

	netns.SetEnabled(false)
	envknob.Setenv("TS_DEBUG_ACME_DIRECTORY_URL", "http://127.0.0.1:1/") // no certificates
	quiet := func(string, ...any) {}
	c := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, quiet, "127.0.0.1"), MagicDNSDomain: "tail-test.ts.net",
		DNSConfig: &tailcfg.DNSConfig{Proxied: true}, Logf: quiet, DefaultNodeCapabilities: &tailcfg.NodeCapMap{}}
	c.HTTPTestServer = httptest.NewUnstartedServer(c)
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	t.Setenv("BOATYARD_TAILSCALE_CONTROL", c.HTTPTestServer.URL)
	device := func(name string) *tsnet.Server {
		s := &tsnet.Server{Dir: t.TempDir(), Hostname: name, ControlURL: c.HTTPTestServer.URL, Logf: quiet, UserLogf: quiet}
		t.Cleanup(func() { s.Close() })
		if _, err := s.Up(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	nas, laptop := device("nas"), device("laptop")
	for _, port := range []int{9000, https} {
		ln, err := nas.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			t.Fatal(err)
		}
		go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "nas on %d", port) }))
	}
	tn, err := tailnet.New(e.st, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tn.Close)
	sock := proxy.PrivateSocketPath(e.cfg.AdminDir)
	tn.SetProxy(func(ctx context.Context) (net.Conn, error) { return new(net.Dialer).DialContext(ctx, "unix", sock) })
	e.SetTailnet(tn)
	t.Cleanup(func() {
		e.tailnet.swept = false
		_ = tn.Save(context.Background(), tailnet.Config{})
		_ = e.syncReach(context.Background(), nil) // takes the addresses off again
	})
	tn.Start()
	if err := tn.Save(ctx, tailnet.Config{Enabled: true, Hostname: "boatyard"}); err != nil {
		t.Fatal(err)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("no %s", what)
	}
	until("nas", func() bool { return tn.FullName("nas") != "" })

	st := e.st
	p, err := st.CreateProject(ctx, "tails")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+LabelProject+"=tails").Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-fv", id).Run()
		}
		_ = exec.Command("docker", "rm", "-f", CaddyName).Run()
		_ = exec.Command("docker", "network", "rm", envNetwork(envs[0].ID)).Run()
	})
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		t.Fatal(err)
	}
	deploy := func(name string, sp *spec.Service) store.Service {
		t.Helper()
		sp.Normalize(name)
		sp.Upgrade()
		if err := sp.Validate(); err != nil {
			t.Fatal(err)
		}
		s, err := st.CreateService(ctx, envs[0].ID, name, "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
		return s
	}
	ask := func(ctr, url string) string {
		out, _ := exec.Command("docker", "exec", ctr, "wget", "-qO-", "-T", "10", url).CombinedOutput()
		return strings.TrimSpace(string(out))
	}

	// The pre-deploy command runs in a container of its own, before the app.
	reader := deploy("reader", &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine",
		PreDeploy: "test \"$(wget -qO- http://nas:9000)\" = 'nas on 9000'",
		Tailscale: &spec.Tailscale{Reach: []string{"nas:9000", fmt.Sprintf("nas:%d", https)}}})
	stack := deploy("stack", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: "services:\n  web:\n    image: nginx:alpine\n"},
		Tailscale: &spec.Tailscale{Reach: []string{"nas:9000"}}})
	other := deploy("other", &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine"})
	for _, x := range []struct{ url, want string }{{"http://nas:9000", "nas on 9000"}, {"http://nas.tail-test.ts.net:9000", "nas on 9000"}, {fmt.Sprintf("http://nas:%d", https), fmt.Sprintf("nas on %d", https)}} {
		if got := ask(e.Live(reader.ID), x.url); got != x.want {
			t.Errorf("reader asks %s: %q", x.url, got)
		}
	}
	out, _ := exec.Command("docker", "ps", "-q", "--filter", "label=com.docker.compose.project="+composeProject(stack)).Output()
	web := strings.TrimSpace(string(out))
	if got := ask(web, "http://nas:9000"); got != "nas on 9000" {
		t.Errorf("the stack: %q", got)
	}
	addr := ""
	list, _ := st.MeshAddrs(ctx)
	for _, m := range list {
		if m.ServiceID == deviceID("nas") {
			addr = m.Addr
		}
	}
	if addr == "" {
		t.Fatal("the nas has no address here")
	}
	// The stack may use 9000 only, the other app nothing, and nobody the
	// ports no service named.
	if got := ask(web, fmt.Sprintf("http://%s:%d", addr, https)); strings.Contains(got, "nas") {
		t.Errorf("the stack got through on %d: %q", https, got)
	}
	if got := ask(e.Live(other.ID), "http://"+addr+":9000"); strings.Contains(got, "nas") {
		t.Errorf("another app got through: %q", got)
	}

	// Private: a site and a database.
	deploy("notes", &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine", Tailscale: &spec.Tailscale{Private: &spec.Private{Name: "notes", Port: 80}}})
	deploy("cache", &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EngineRedis, Version: "8", Password: "pw"}, Tailscale: &spec.Tailscale{Private: &spec.Private{Name: "cache"}}})
	from := func(url string) string {
		hc := laptop.HTTPClient()
		hc.Timeout = 5 * time.Second
		res, err := hc.Get(url)
		if err != nil {
			return err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	got := ""
	until("private site", func() bool {
		got = from("http://notes.tail-test.ts.net/")
		return strings.Contains(got, "Welcome to nginx")
	})
	until("private database", func() bool {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		conn, err := laptop.Dial(dctx, "tcp", "cache.tail-test.ts.net:6379")
		if err != nil {
			return false
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(conn, "PING\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		return strings.Contains(line, "NOAUTH")
	})
	req, _ := http.NewRequest("GET", "http://127.0.0.1/", nil)
	req.Host = "notes.tail-test.ts.net"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("the public port answers for a private site: %d", res.StatusCode)
	}

	// Domains of the owner's lead to this server's own device: two services
	// share one by path, another opens the NAS.
	deploy("wiki", &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine", Tailscale: &spec.Tailscale{Domains: []spec.PrivateDomain{{Host: "wiki.example.com", Port: 80}}}})
	deploy("wikiapi", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: "services:\n  web:\n    image: caddy:2\n    command: caddy respond --listen :8080 api\n"},
		Tailscale: &spec.Tailscale{Domains: []spec.PrivateDomain{{Host: "wiki.example.com", Paths: []string{"/api"}, Port: 8080, Target: "web"}}}})
	if err := tn.Save(ctx, tailnet.Config{Enabled: true, Hostname: "boatyard", Domains: []tailnet.DeviceDomain{{Host: "nas.example.com", Device: "nas", Port: 9000}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.SyncRoutes(ctx); err != nil {
		t.Fatal(err)
	}
	named := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return laptop.Dial(ctx, network, net.JoinHostPort(tn.Address(), "80"))
		}}}
	for _, x := range []struct{ url, want string }{{"http://wiki.example.com/", "Welcome to nginx"}, {"http://wiki.example.com/api/x", "api"}, {"http://nas.example.com/", "nas on 9000"}} {
		until(x.url, func() bool {
			res, err := named.Get(x.url)
			if err != nil {
				return false
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			return strings.Contains(string(b), x.want)
		})
	}
	// The public port doesn't know them, nor does it for an app that asks the
	// proxy directly and claims to be Boatyard.
	for _, host := range []string{"wiki.example.com", "nas.example.com"} {
		req, _ := http.NewRequest("GET", "http://127.0.0.1/", nil)
		req.Host = host
		req.Header.Set(proxy.PrivateServiceHeader, proxy.PrivateDomainKey(host))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("the public port answers for %s: %d", host, res.StatusCode)
		}
	}
	out, _ = exec.Command("docker", "exec", e.Live(other.ID), "wget", "-qO-", "-T", "5", "--header", "Host: wiki.example.com",
		"--header", proxy.PrivateServiceHeader+": "+proxy.PrivateDomainKey("wiki.example.com"), "http://"+CaddyName+"/").CombinedOutput()
	if strings.Contains(string(out), "Welcome") {
		t.Errorf("an app got to a private domain through the proxy: %s", out)
	}
	if ds, err := e.PrivateDomains(ctx); err != nil || len(ds) != 2 || ds[0].Host != "nas.example.com" || ds[0].ServiceID != "" || ds[1].ServiceID == "" || ds[1].HTTPS {
		t.Errorf("private domains: %+v %v", ds, err)
	}

	// Switched off, the way to the NAS is shut.
	if err := tn.Save(ctx, tailnet.Config{Hostname: "boatyard"}); err != nil {
		t.Fatal(err)
	}
	if err := e.SyncRoutes(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ask(e.Live(reader.ID), "http://nas:9000"); strings.Contains(got, "nas on") {
		t.Errorf("switched off: %q", got)
	}
}
