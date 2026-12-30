package tailnet

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"

	"boatyard/internal/proxy"
	"boatyard/internal/secret"
	"boatyard/internal/store"
)

func TestMain(m *testing.M) {
	netns.SetEnabled(false)
	getCert = func(context.Context, *local.Client, string) (*tls.Certificate, error) {
		return nil, errors.New("no certificates in tests")
	}
	os.Exit(m.Run())
}

// network is a stand-in for Tailscale's servers, on this machine.
func network(t *testing.T) *testcontrol.Server {
	t.Helper()
	quiet := func(string, ...any) {}
	c := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, quiet, "127.0.0.1"), MagicDNSDomain: "tail-test.ts.net",
		DNSConfig: &tailcfg.DNSConfig{Proxied: true}, Logf: quiet}
	c.HTTPTestServer = httptest.NewUnstartedServer(c)
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	t.Setenv("BOATYARD_TAILSCALE_CONTROL", c.HTTPTestServer.URL)
	return c
}

// device is another device of the owner's.
func device(t *testing.T, c *testcontrol.Server, name string) *tsnet.Server {
	t.Helper()
	s := &tsnet.Server{Dir: t.TempDir(), Hostname: name, ControlURL: c.HTTPTestServer.URL, Logf: func(string, ...any) {}, UserLogf: func(string, ...any) {}}
	t.Cleanup(func() { s.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := s.Up(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func manager(t *testing.T) (*Manager, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "p.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return open(t, st, dir), st, dir
}

func open(t *testing.T, st *store.Store, dir string) *Manager {
	t.Helper()
	m, err := New(st, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("no %s", what)
}

func running(t *testing.T, m *Manager) {
	t.Helper()
	until(t, "running device", func() bool { return m.Status().Main.State == StateRunning })
}

func on() Config { return Config{Enabled: true, Hostname: "boatyard-test"} }

func get(t *testing.T, from *tsnet.Server, url string) (*http.Response, string) {
	t.Helper()
	cl := from.HTTPClient()
	cl.Timeout = 20 * time.Second
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := cl.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestDialsDevicesAndNothingElse(t *testing.T) {
	c := network(t)
	nas := device(t, c, "nas")
	ln, err := nas.Listen("tcp", ":2222")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fmt.Fprint(c, "hello from the nas")
			c.Close()
		}
	}()
	m, _, _ := manager(t)

	// Off: a device can't be reached, and the message says why.
	if _, err := m.DialDevice(t.Context(), "nas", 2222); err == nil || !strings.Contains(err.Error(), "Settings → Tailscale") {
		t.Fatalf("off: %v", err)
	}
	m.Start()
	if st := m.Status(); st.Main.State != StateOff {
		t.Fatalf("not off by default: %+v", st)
	}
	if err := m.Save(t.Context(), on()); err != nil {
		t.Fatal(err)
	}
	ip4, _ := nas.TailscaleIPs()
	// The first dial comes while the device still connects, and waits.
	for _, host := range []string{"nas", "nas.tail-test.ts.net", "NAS.tail-test.ts.net", ip4.String()} {
		until(t, "connection to "+host, func() bool {
			conn, err := m.Dial(t.Context(), "tcp", net.JoinHostPort(host, "2222"))
			if err != nil {
				return false // the network may not have told it of the other device yet
			}
			defer conn.Close()
			b, _ := io.ReadAll(conn)
			return string(b) == "hello from the nas"
		})
	}
	if _, err := m.DialDevice(t.Context(), "printer", 9); err == nil || !strings.Contains(err.Error(), "no device called printer") {
		t.Errorf("unknown device: %v", err)
	}
	// Anything else goes the usual way, and never when an app asks.
	local := httptest.NewServer(http.NotFoundHandler())
	defer local.Close()
	addr := strings.TrimPrefix(local.URL, "http://")
	if conn, err := m.Dial(t.Context(), "tcp", addr); err != nil {
		t.Errorf("local address: %v", err)
	} else {
		conn.Close()
	}
	if _, err := m.DialDevice(t.Context(), "127.0.0.1", local.Listener.Addr().(*net.TCPAddr).Port); err == nil {
		t.Error("an app reached the server's own loopback")
	}
	if st := m.Status(); len(st.Devices) != 1 || st.Devices[0].Name != "nas" || st.Network != "tail-test.ts.net" {
		t.Errorf("status: %+v", st)
	}
	if m.FullName("nas") != "nas.tail-test.ts.net" {
		t.Error("full name", m.FullName("nas"))
	}
}

func TestSignInByLink(t *testing.T) {
	c := network(t)
	c.RequireAuth = true
	m, st, dir := manager(t)
	m.Start()
	if err := m.Save(t.Context(), on()); err != nil {
		t.Fatal(err)
	}
	until(t, "sign-in link", func() bool { s := m.Status().Main; return s.State == StateLogin && s.LoginURL != "" })
	if !c.CompleteAuth(m.Status().Main.LoginURL) {
		t.Fatal("the link isn't one of the network's")
	}
	running(t, m)
	if s := m.Status().Main; s.LoginURL != "" || s.Name != "boatyard-test.tail-test.ts.net" {
		t.Fatalf("%+v", s)
	}
	// After a restart it is still signed in, without a link.
	m.Close()
	m = open(t, st, dir)
	m.Start()
	running(t, m)
}

func TestUnsavedSignIn(t *testing.T) {
	was := savedWait
	savedWait = 0
	t.Cleanup(func() { savedWait = was })
	network(t)
	m, _, dir := manager(t)
	m.Start()
	if err := m.Save(t.Context(), on()); err != nil {
		t.Fatal(err)
	}
	running(t, m)
	until(t, "saved sign-in", func() bool { return !m.Status().Main.Unsaved })
	m.Close()
	// What a device has that never signed in: only its own key.
	file := filepath.Join(dir, "tailscale", "server", "tailscaled.state")
	b, err := os.ReadFile(file)
	if err != nil || !signedIn(file) {
		t.Fatal("a signed-in device looks unsaved", err)
	}
	var all map[string][]byte
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string][]byte{"_machinekey": all["_machinekey"]})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if signedIn(file) {
		t.Fatal("a machine key alone counts as a sign-in")
	}
	n := &node{dir: filepath.Dir(file), log: m.log, change: func() {}}
	n.checkSaved(false)
	if n.status().Unsaved {
		t.Error("warned before the sign-in had time to be saved")
	}
	n.checkSaved(true)
	if !n.status().Unsaved {
		t.Error("no warning")
	}
}

func TestKey(t *testing.T) {
	c := network(t)
	c.RequireAuthKey = "tskey-auth-good"
	m, _, _ := manager(t)
	m.Start()
	cfg := on()
	cfg.Key = "tskey-auth-expired"
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	until(t, "refusal", func() bool {
		s := m.Status().Main
		return s.State == StateError && strings.Contains(s.Error, "invalid authkey")
	})
	cfg.Key = "tskey-auth-good"
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	running(t, m)
	// Another key is for the devices to come: this one stays as it is.
	n := m.main
	cfg.Key = "tskey-auth-next"
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if m.main != n {
		t.Error("a signed-in device was restarted for a new key")
	}
}

func TestPrivateServices(t *testing.T) {
	c := network(t)
	laptop := device(t, c, "laptop")
	m, st, dir := manager(t)

	seen := make(chan http.Header, 10)
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Clone()
		h.Set("Host", r.Host)
		seen <- h
		fmt.Fprint(w, "the notes app")
	}))
	m.SetProxy(func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", sock) })
	m.SetPanel(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "the panel") }))
	db := func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() { fmt.Fprint(b, "database"); b.Close() }()
		return a, nil
	}
	svcs := []Service{{ID: "svc_1", Name: "notes"}, {ID: "svc_2", Name: "db", Port: 5432, Dial: db}}
	known := map[string]bool{"svc_1": true, "svc_2": true}
	m.SetServices(svcs, known)
	m.Start()
	if err := m.Save(t.Context(), on()); err != nil {
		t.Fatal(err)
	}
	running(t, m)
	until(t, "names", func() bool { return m.Name("svc_1") != "" && m.Name("svc_2") != "" })
	if m.Name("svc_1") != "notes.tail-test.ts.net" {
		t.Fatal(m.Name("svc_1"))
	}

	req, _ := http.NewRequest("GET", "http://notes.tail-test.ts.net/a?b=c", nil)
	req.Header.Set(proxy.PrivateServiceHeader, "svc_2")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("Tailscale-User-Login", "boss@example.com")
	until(t, "answer", func() bool { return reach(laptop, "notes.tail-test.ts.net:80") })
	res, err := laptop.HTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	h := <-seen
	ip4, _ := laptop.TailscaleIPs()
	if string(b) != "the notes app" || len(h.Values(proxy.PrivateServiceHeader)) != 1 || h.Get(proxy.PrivateServiceHeader) != "svc_1" ||
		h.Get(proxy.PrivateClientHeader) != ip4.String() || h.Get("X-Forwarded-For") != "" || h.Get("Tailscale-User-Login") != "" || h.Get("Host") != "notes.tail-test.ts.net" {
		t.Errorf("%q with %v", b, h)
	}
	conn, err := laptop.Dial(t.Context(), "tcp", "db.tail-test.ts.net:5432")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(conn)
	conn.Close()
	if string(b) != "database" {
		t.Errorf("database says %q", b)
	}

	// The panel only answers once it is switched on.
	if res, _ := get(t, laptop, "http://boatyard-test.tail-test.ts.net/"); res.StatusCode != 404 {
		t.Errorf("panel off: %d", res.StatusCode)
	}
	cfg := m.Config()
	cfg.Panel = true
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, laptop, "http://boatyard-test.tail-test.ts.net/"); body != "the panel" {
		t.Errorf("panel: %q", body)
	}

	// Switched off, a service keeps its device for later; deleted, it doesn't.
	m.SetServices(nil, map[string]bool{"svc_1": true})
	if len(m.Status().Services) != 0 {
		t.Error("devices still run")
	}
	if _, err := os.Stat(filepath.Join(dir, "tailscale", "services", "svc_1")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tailscale", "services", "svc_2")); err == nil {
		t.Error("a deleted service's device is still here")
	}
	var names map[string]string
	b, _ = st.Setting(t.Context(), keyNames)
	if json.Unmarshal(b, &names); len(names) != 1 {
		t.Errorf("names: %s", b)
	}
	if err := m.Disconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tailscale")); err == nil || m.Config().Enabled || m.Status().Main.State != StateOff {
		t.Error("still connected")
	}
}

func TestHTTPS(t *testing.T) {
	was := getCert
	defer func() { getCert = was }()
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS()
	defer ts.Close()
	getCert = func(_ context.Context, _ *local.Client, name string) (*tls.Certificate, error) {
		if name != "boatyard-test.tail-test.ts.net" {
			return nil, errors.New("not its name: " + name)
		}
		return &ts.TLS.Certificates[0], nil
	}
	c := network(t)
	laptop := device(t, c, "laptop")
	m, _, _ := manager(t)
	defer m.Close()
	m.SetPanel(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "secure: ", r.TLS != nil) }))
	m.Start()
	cfg := on()
	cfg.Panel = true
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	until(t, "certificate", func() bool { return m.Status().Main.HTTPS })
	until(t, "answer", func() bool { return reach(laptop, "boatyard-test:80") })
	res, _ := get(t, laptop, "http://boatyard-test/x?y=1")
	if res.StatusCode != 308 || res.Header.Get("Location") != "https://boatyard-test.tail-test.ts.net/x?y=1" {
		t.Errorf("%d to %s", res.StatusCode, res.Header.Get("Location"))
	}
	cl := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: laptop.Dial, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer cl.CloseIdleConnections()
	res, err := cl.Get("https://boatyard-test.tail-test.ts.net/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); string(b) != "secure: true" {
		t.Errorf("%q", b)
	}
}

func reach(from *tsnet.Server, addr string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := from.Dial(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func TestConfig(t *testing.T) {
	c := Config{Hostname: " My-Server ", Key: "tskey-client-abc-def", Tags: []string{"backup", "tag:x", "backup"}}
	c.Normalize()
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
	if key, tags := c.authKey(); key != "tskey-client-abc-def" || strings.Join(tags, " ") != "tag:backup tag:x" {
		t.Error(key, tags)
	}
	// An auth key carries its own tags.
	c.Key = "tskey-auth-abc"
	if key, tags := c.authKey(); key != "tskey-auth-abc" || tags != nil {
		t.Error(key, tags)
	}
	for _, bad := range []Config{{Hostname: "a.b"}, {Key: "secret"}, {Key: "tskey-api-x"}, {Tags: []string{"tag:1 2"}}, {Key: "tskey-client-x?baseURL=http://evil"}} {
		bad.Normalize()
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for host, want := range map[string]bool{"nas.tail1.ts.net": true, "100.101.1.2": true, "100.1.1.1": false, "nas": false, "example.com": false, "fd7a:115c:a1e0::1": true} {
		if Inside(host) != want {
			t.Error(host, !want)
		}
	}
}

// The owner's domains answer on this server's device: a service's through
// the proxy, others from another device, each with its own certificate.
func TestDomains(t *testing.T) {
	c := network(t)
	laptop, nas := device(t, c, "laptop"), device(t, c, "nas")
	ln, err := nas.Listen("tcp", ":5000")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "nas for %s over %s, %s%s", r.Host, r.Header.Get("X-Forwarded-Proto"), r.Header.Get("Tailscale-User-Login"), r.Header.Get("X-Boatyard-Service"))
	}))
	secure, err := nas.Listen("tcp", ":5001")
	if err != nil {
		t.Fatal(err)
	}
	own := httptest.NewUnstartedServer(nil)
	own.StartTLS() // for its certificate, which nobody trusts
	defer own.Close()
	go http.Serve(tls.NewListener(secure, &tls.Config{Certificates: own.TLS.Certificates}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "nas, encrypted") }))

	m, _, _ := manager(t)
	sock := filepath.Join(t.TempDir(), "p.sock")
	pl, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(pl, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header.Values(proxy.PrivateServiceHeader), r.Header.Get(proxy.PrivateProtoHeader))
	}))
	m.SetProxy(func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", sock) })
	m.SetPanel(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "the panel") }))
	m.Start()
	cfg := on()
	cfg.Panel = true
	cfg.Domains = []DeviceDomain{{Host: "nas.example.com", Device: "nas", Port: 5000}, {Host: "safe.example.com", Device: "nas", Port: 5001, HTTPS: true}}
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	running(t, m)
	until(t, "nas", func() bool { return m.FullName("nas") != "" })
	until(t, "answer", func() bool { return reach(laptop, m.Address()+":80") })
	cert := &own.TLS.Certificates[0]
	list := []Domain{{Host: "wiki.example.com", Cert: cert}, {Host: "plain.example.com"}}
	for _, d := range m.DeviceDomains() {
		list = append(list, Domain{Host: d.Host, Cert: cert, Device: &d})
	}
	m.SetDomains(list)

	// The names lead to this server's device, as their DNS would say.
	cl := http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				_, port, _ := net.SplitHostPort(addr)
				return laptop.Dial(ctx, network, net.JoinHostPort(m.Address(), port))
			}}}
	ask := func(url string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set(proxy.PrivateServiceHeader, "svc_other")
		req.Header.Set("Tailscale-User-Login", "boss@example.com")
		res, err := cl.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b) + res.Header.Get("Location")
	}
	for _, x := range []struct {
		url  string
		code int
		want string
	}{
		{"https://wiki.example.com/", 200, "[domain:wiki.example.com] https"},
		{"http://WIKI.example.com/a?b=c", 308, "https://wiki.example.com/a?b=c"},
		{"http://plain.example.com/", 200, "[domain:plain.example.com] http"},
		{"https://plain.example.com/", 0, ""}, // no certificate, and not another name's
		{"https://nas.example.com/", 200, "nas for nas.example.com over https, "},
		{"https://safe.example.com/", 200, "nas, encrypted"},
		{"http://" + m.Status().Main.Name + "/", 200, "the panel"},
	} {
		if code, body := ask(x.url); code != x.code || code != 0 && !strings.Contains(strings.ReplaceAll(body, "]", "] "), x.want) && body != x.want {
			t.Errorf("%s: %d %q, want %d %q", x.url, code, body, x.code, x.want)
		}
	}
	// Taken away, it is gone.
	m.SetDomains(nil)
	if _, body := ask("http://plain.example.com/"); body != "the panel" {
		t.Errorf("a removed domain: %q", body)
	}
}
