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
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

// States of a device.
const (
	StateOff      = "off"
	StateStarting = "starting"
	StateLogin    = "login"    // someone has to open LoginURL
	StateApproval = "approval" // signed in, waits for an admin's approval
	StateRunning  = "running"
	StateError    = "error" // Boatyard keeps trying
)

// NodeStatus is one device Boatyard runs.
type NodeStatus struct {
	// ServiceID is empty for this server's own device.
	ServiceID string `json:"serviceId,omitempty"`
	Hostname  string `json:"hostname"`
	State     string `json:"state"`
	// LoginURL signs the device in.
	LoginURL string `json:"loginUrl,omitempty"`
	// Name is its full name there (the network adds a number when the
	// hostname is taken).
	Name string   `json:"name,omitempty"`
	IPs  []string `json:"ips,omitempty"`
	// HTTPS: it has a certificate. Without one, websites answer over plain
	// HTTP, which Tailscale encrypts on the way.
	HTTPS bool `json:"https"`
	// HTTPSOff: the network gives its devices no certificates.
	HTTPSOff bool `json:"httpsOff,omitempty"`
	// CertError is why it has none although it should.
	CertError string   `json:"certError,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	// KeyExpiry is when it has to sign in again; tagged devices never do.
	KeyExpiry *time.Time `json:"keyExpiry,omitempty"`
	Error     string     `json:"error,omitempty"`
	// Unsaved: it is signed in, but only until the next restart.
	Unsaved bool `json:"unsaved,omitempty"`
}

// Device is another device on the network.
type Device struct {
	Name   string   `json:"name"`     // nas
	Full   string   `json:"fullName"` // nas.tail1234.ts.net
	OS     string   `json:"os,omitempty"`
	IPs    []string `json:"ips,omitempty"`
	Online bool     `json:"online"`
	Tags   []string `json:"tags,omitempty"`
}

// want is what a node should be; a change of it restarts the node.
type want struct {
	id       string // service id, "" for the main one
	hostname string
	key      string
	tags     string
	// raw: a TCP port that goes to dial, instead of a website.
	raw int
}

// serve is what answers on a node; it may change while the node runs.
type serve struct {
	http http.Handler
	dial func(ctx context.Context) (net.Conn, error)
	// sites are the domains it answers for besides its own name.
	sites map[string]site
}

// node runs one device until it is stopped.
type node struct {
	want   want
	dir    string
	log    *slog.Logger
	change func() // its name or state changed

	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	srv    *tsnet.Server
	lc     *local.Client
	st     NodeStatus
	suffix string
	peers  []Device
	serve  serve
	conns  map[net.Conn]struct{}
	ready  chan struct{} // closed while running
}

func startNode(ctx context.Context, w want, dir string, sv serve, log *slog.Logger, change func()) *node {
	ctx, cancel := context.WithCancel(ctx)
	n := &node{want: w, dir: dir, log: log.With("device", w.hostname), change: change, cancel: cancel, done: make(chan struct{}),
		st: NodeStatus{ServiceID: w.id, Hostname: w.hostname, State: StateStarting}, serve: sv, conns: map[net.Conn]struct{}{}, ready: make(chan struct{})}
	go n.run(ctx)
	return n
}

// stop ends the node. It stays a device of the network, offline.
func (n *node) stop() {
	n.cancel()
	<-n.done
}

// leave ends the node and removes it from the network.
func (n *node) leave() {
	n.mu.Lock()
	lc := n.lc
	n.mu.Unlock()
	if lc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := lc.Logout(ctx); err != nil {
			n.log.Warn("tailscale: sign out", "err", err)
		}
		cancel()
	}
	n.stop()
}

func (n *node) status() NodeStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

func (n *node) setServe(s serve) {
	n.mu.Lock()
	n.serve = s
	n.mu.Unlock()
}

func (n *node) set(edit func(*NodeStatus)) {
	n.mu.Lock()
	was := n.st
	edit(&n.st)
	if running := n.st.State == StateRunning; running != (was.State == StateRunning) {
		if running {
			close(n.ready)
		} else {
			n.ready = make(chan struct{})
		}
	}
	changed := was.Name != n.st.Name || was.address() != n.st.address() || was.State != n.st.State || was.HTTPS != n.st.HTTPS
	n.mu.Unlock()
	if changed {
		n.change()
	}
}

// errSignIn asks for a new session that signs in with the key.
var errSignIn = errors.New("signed out")

func (n *node) run(ctx context.Context) {
	defer close(n.done)
	pause := 5 * time.Second
	// The key is for a device that isn't signed in: with an OAuth client
	// secret using it takes a call to Tailscale, which a start shouldn't need.
	_, err := os.Stat(filepath.Join(n.dir, "tailscaled.state"))
	useKey := err != nil
	for {
		began := time.Now()
		err := n.session(ctx, useKey && n.want.key != "")
		if ctx.Err() != nil {
			n.set(func(s *NodeStatus) { *s = NodeStatus{ServiceID: s.ServiceID, Hostname: s.Hostname, State: StateOff} })
			return
		}
		if errors.Is(err, errSignIn) && !useKey {
			useKey = true
			continue
		}
		useKey = errors.Is(err, errSignIn) || useKey
		if time.Since(began) > 10*time.Minute {
			pause = 5 * time.Second
		}
		n.log.Warn("tailscale: device stopped, trying again", "err", err, "in", pause)
		n.set(func(s *NodeStatus) { s.State, s.Error, s.LoginURL = StateError, plain(err), "" })
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
		pause = min(pause*2, 5*time.Minute)
	}
}

// session runs the device until ctx ends or it has to start afresh.
func (n *node) session(ctx context.Context, useKey bool) error {
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		return err
	}
	srv := &tsnet.Server{Dir: n.dir, Hostname: n.want.hostname, ControlURL: os.Getenv("BOATYARD_TAILSCALE_CONTROL"),
		UserLogf: func(f string, a ...any) { n.log.Debug("tailscale: " + fmt.Sprintf(f, a...)) },
		Logf:     func(string, ...any) {}}
	if useKey {
		// Here and not in tsnet, which can't be stopped while it asks.
		key, err := deviceKey(ctx, n.want.key, strings.Split(n.want.tags, ","))
		if err != nil {
			return err
		}
		srv.AuthKey = key
	}
	if n.want.tags != "" {
		srv.AdvertiseTags = strings.Split(n.want.tags, ",")
	}
	defer func() {
		n.mu.Lock()
		n.srv, n.lc, n.peers = nil, nil, nil
		for c := range n.conns {
			_ = c.Close()
		}
		n.mu.Unlock()
		_ = srv.Close()
	}()
	if err := srv.Start(); err != nil {
		return err
	}
	lc, err := srv.LocalClient()
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.srv, n.lc = srv, lc
	n.mu.Unlock()
	stop, err := n.listen(srv, lc)
	if err != nil {
		return err
	}
	defer stop()

	// What Tailscale answers to a sign-in that fails is only told here.
	said := make(chan string, 1)
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if w, err := lc.WatchIPNBus(wctx, ipn.NotifyInitialState); err == nil {
		defer w.Close()
		go func() {
			for {
				nt, err := w.Next()
				if err != nil {
					return
				}
				if nt.ErrMessage != nil {
					select {
					case said <- *nt.ErrMessage:
					default:
					}
				}
			}
		}()
	}

	started, ranBefore, asked, told := time.Now(), false, false, false
	var since time.Time // it runs
	failed := 0
	certs := certTry{}
	for {
		st, err := lc.Status(ctx)
		if err != nil {
			if failed++; failed > 5 {
				return err
			}
		} else {
			failed = 0
			n.take(st)
		}
		select {
		case msg := <-said:
			n.set(func(s *NodeStatus) {
				if s.State != StateRunning {
					s.Error = msg
				}
			})
			if useKey && st != nil && st.BackendState != ipn.Running.String() {
				return fmt.Errorf("Tailscale refused to sign it in: %s", msg)
			}
		default:
		}
		wait := time.Second
		if st != nil {
			switch st.BackendState {
			case ipn.Running.String():
				ranBefore, asked, told = true, false, false
				wait = 15 * time.Second
				if since.IsZero() {
					since = time.Now()
				}
				n.checkSaved(time.Since(since) > savedWait)
				if n.want.raw == 0 && len(st.CertDomains) > 0 {
					certs.next(func() bool { return n.certificate(ctx, lc) })
				}
			case ipn.NeedsLogin.String():
				since = time.Time{}
				if st.AuthURL != "" && !told {
					told = true
					n.log.Warn("tailscale: device waits for someone to sign it in (Settings → Tailscale)")
				}
				switch {
				case n.want.key != "" && !useKey, ranBefore && useKey:
					return errSignIn
				case useKey && time.Since(started) > time.Minute:
					if why := loginProblem(st); why != "" {
						return fmt.Errorf("Tailscale refused to sign it in: %s", why)
					}
				case !useKey && st.AuthURL == "" && !asked && time.Since(started) > 5*time.Second:
					asked = true
					_ = lc.StartLoginInteractive(ctx)
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// savedWait is how long a sign-in may take to reach the disk.
var savedWait = 10 * time.Second

// checkSaved notes whether the sign-in is on disk. tsnet leaves one it can't
// save in memory and says so nowhere, so the next restart would lose it.
func (n *node) checkSaved(late bool) {
	unsaved := !signedIn(filepath.Join(n.dir, "tailscaled.state"))
	if unsaved && !late {
		return
	}
	if unsaved && !n.status().Unsaved {
		n.log.Warn("tailscale: the sign-in isn't saved; the device has to sign in again after the next restart")
	}
	n.set(func(s *NodeStatus) { s.Unsaved = unsaved })
}

// signedIn: the state file has a sign-in, not only the device's own key.
func signedIn(file string) bool {
	b, err := os.ReadFile(file)
	var st map[ipn.StateKey][]byte
	return err == nil && json.Unmarshal(b, &st) == nil && len(st[ipn.CurrentProfileStateKey]) > 0
}

// certTry asks for the certificate until there is one, at growing intervals:
// Let's Encrypt limits how often a name may try.
type certTry struct {
	mu   sync.Mutex
	busy bool
	have bool
	at   time.Time
	wait time.Duration
}

func (c *certTry) next(get func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busy || c.have || time.Now().Before(c.at) {
		return
	}
	c.busy = true
	go func() {
		ok := get()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.busy, c.have = false, ok
		c.wait = min(max(2*c.wait, 2*time.Minute), 6*time.Hour)
		c.at = time.Now().Add(c.wait)
	}()
}

// getCert is the device's certificate, new or as kept. Tests replace it.
var getCert = func(ctx context.Context, lc *local.Client, name string) (*tls.Certificate, error) {
	cert, key, err := lc.CertPair(ctx, name)
	if err != nil {
		return nil, err
	}
	c, err := tls.X509KeyPair(cert, key)
	return &c, err
}

// certificate gets the device's certificate; from then on it is renewed as
// it is used.
func (n *node) certificate(ctx context.Context, lc *local.Client) bool {
	name := n.status().Name
	if name == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	_, err := getCert(ctx, lc, name)
	if ctx.Err() != nil && err == nil {
		return false
	}
	n.set(func(s *NodeStatus) {
		s.HTTPS, s.CertError = err == nil, ""
		if err != nil {
			s.CertError = err.Error()
		}
	})
	if err != nil {
		n.log.Warn("tailscale: get a certificate", "name", name, "err", err)
	}
	return err == nil
}

func loginProblem(st *ipnstate.Status) string {
	for _, h := range st.Health {
		if strings.Contains(h, "login") || strings.Contains(h, "logged") {
			return h
		}
	}
	return ""
}

// take puts what the device says about itself into its status.
func (n *node) take(st *ipnstate.Status) {
	var peers []Device
	suffix := ""
	if st.CurrentTailnet != nil {
		suffix = strings.ToLower(st.CurrentTailnet.MagicDNSSuffix)
	}
	for _, p := range st.Peer {
		full := strings.ToLower(strings.TrimSuffix(p.DNSName, "."))
		if p.ShareeNode || full == "" || p.Expired {
			continue
		}
		d := Device{Full: full, Name: full, OS: p.OS, Online: p.Online}
		if short, ok := strings.CutSuffix(full, "."+suffix); ok && suffix != "" {
			d.Name = short
		}
		for _, ip := range p.TailscaleIPs {
			d.IPs = append(d.IPs, ip.String())
		}
		if p.Tags != nil {
			d.Tags = p.Tags.AsSlice()
		}
		peers = append(peers, d)
	}
	slices.SortFunc(peers, func(a, b Device) int { return strings.Compare(a.Name, b.Name) })
	n.mu.Lock()
	n.peers, n.suffix = peers, suffix
	n.mu.Unlock()
	n.set(func(s *NodeStatus) {
		s.LoginURL = ""
		switch st.BackendState {
		case ipn.Running.String():
			s.State, s.Error = StateRunning, ""
		case ipn.NeedsLogin.String():
			s.State = StateStarting
			if st.AuthURL != "" {
				s.State, s.LoginURL, s.Error = StateLogin, st.AuthURL, ""
			}
		case ipn.NeedsMachineAuth.String():
			s.State, s.Error = StateApproval, ""
		default:
			s.State = StateStarting
		}
		if self := st.Self; self != nil && s.State == StateRunning {
			s.Name = strings.ToLower(strings.TrimSuffix(self.DNSName, "."))
			s.KeyExpiry = self.KeyExpiry
			s.Tags = nil
			if self.Tags != nil {
				s.Tags = self.Tags.AsSlice()
			}
			s.IPs = nil
			for _, ip := range st.TailscaleIPs {
				s.IPs = append(s.IPs, ip.String())
			}
			if s.HTTPSOff = len(st.CertDomains) == 0; s.HTTPSOff {
				s.HTTPS, s.CertError = false, ""
			}
		}
	})
}

// plain takes the wrapping off tsnet's errors.
func plain(err error) string {
	s := err.Error()
	for _, p := range []string{"tsnet: ", "error resolving auth key: ", "starting backend: "} {
		s = strings.TrimPrefix(s, p)
	}
	if strings.Contains(s, "oauth2:") || strings.Contains(s, "Unauthorized") {
		return "Tailscale doesn't accept the OAuth client secret: check that it still exists and may write auth keys (" + s + ")"
	}
	return s
}

// ---- what answers on the device ----

func (n *node) listen(srv *tsnet.Server, lc *local.Client) (stop func(), err error) {
	if n.want.raw > 0 {
		ln, err := srv.Listen("tcp", ":"+strconv.Itoa(n.want.raw))
		if err != nil {
			return nil, err
		}
		go n.forward(ln)
		return func() { _ = ln.Close() }, nil
	}
	plainLn, err := srv.Listen("tcp", ":80")
	if err != nil {
		return nil, err
	}
	tlsLn, err := srv.Listen("tcp", ":443")
	if err != nil {
		_ = plainLn.Close()
		return nil, err
	}
	hs := &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, Handler: http.HandlerFunc(n.answer),
		ErrorLog: slog.NewLogLogger(n.log.Handler(), slog.LevelDebug)}
	go func() { _ = hs.Serve(plainLn) }()
	go func() {
		get := func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			n.mu.Lock()
			st := n.st
			d, ok := n.serve.sites[strings.ToLower(h.ServerName)]
			n.mu.Unlock()
			if ok {
				if d.cert == nil {
					return nil, errors.New("no certificate for this domain yet")
				}
				return d.cert, nil
			}
			if !st.HTTPS {
				return nil, errors.New("no certificate yet")
			}
			return getCert(h.Context(), lc, st.Name)
		}
		_ = hs.Serve(tls.NewListener(tlsLn, &tls.Config{GetCertificate: get, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}))
	}()
	return func() { _ = hs.Close() }, nil
}

func (n *node) answer(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	st, h := n.st, n.serve.http
	d, ok := n.serve.sites[hostOf(r)]
	n.mu.Unlock()
	if ok {
		switch {
		case r.TLS == nil && d.cert != nil:
			http.Redirect(w, r, "https://"+hostOf(r)+r.URL.RequestURI(), http.StatusPermanentRedirect)
		case d.http == nil:
			http.Error(w, "The proxy isn't ready. Try again in a minute.", http.StatusBadGateway)
		default:
			d.http.ServeHTTP(w, r)
		}
		return
	}
	if h == nil {
		http.Error(w, "Nothing is served here.", http.StatusNotFound)
		return
	}
	if r.TLS == nil && st.HTTPS && st.Name != "" {
		http.Redirect(w, r, "https://"+st.Name+r.URL.RequestURI(), http.StatusPermanentRedirect)
		return
	}
	h.ServeHTTP(w, r)
}

func (n *node) forward(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer n.track(c)()
			n.mu.Lock()
			dial := n.serve.dial
			n.mu.Unlock()
			if dial == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			up, err := dial(ctx)
			cancel()
			if err != nil {
				n.log.Debug("tailscale: connection refused", "err", err)
				return
			}
			defer n.track(up)()
			pipe(c, up)
		}()
	}
}

// track closes the connection when the device stops, or with the func.
func (n *node) track(c net.Conn) func() {
	n.mu.Lock()
	n.conns[c] = struct{}{}
	n.mu.Unlock()
	return func() {
		n.mu.Lock()
		delete(n.conns, c)
		n.mu.Unlock()
		_ = c.Close()
	}
}

// pipe copies both ways until both sides are done.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}

// ---- dialing ----

// find is the device by its short name, full name or address.
func (n *node) find(host string) (Device, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, d := range n.peers {
		if host == d.Name || host == d.Full || slices.Contains(d.IPs, host) {
			return d, true
		}
	}
	return Device{}, false
}

// wait waits until the device is on the network.
func (n *node) wait(ctx context.Context, max time.Duration) bool {
	n.mu.Lock()
	ready := n.ready
	n.mu.Unlock()
	t := time.NewTimer(max)
	defer t.Stop()
	select {
	case <-ready:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

func (n *node) dialDevice(ctx context.Context, d Device, port string) (net.Conn, error) {
	n.mu.Lock()
	srv := n.srv
	n.mu.Unlock()
	if srv == nil || len(d.IPs) == 0 {
		return nil, fmt.Errorf("%s can't be reached: this server isn't on the Tailscale network right now", d.Name)
	}
	ip := d.IPs[0]
	for _, a := range d.IPs {
		if p, err := netip.ParseAddr(a); err == nil && p.Is4() {
			ip = a
			break
		}
	}
	c, err := srv.Dial(ctx, "tcp", net.JoinHostPort(ip, port))
	if err != nil {
		switch {
		case strings.Contains(err.Error(), "refused"):
			return nil, fmt.Errorf("%s answers over Tailscale, but nothing listens on port %s there: %w", d.Name, port, err)
		case !d.Online:
			return nil, fmt.Errorf("%s is offline on Tailscale: %w", d.Name, err)
		}
		return nil, fmt.Errorf("%s doesn't answer on port %s over Tailscale; an access rule there may not let this server in: %w", d.Name, port, err)
	}
	return c, nil
}
