package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tailscale.com/envknob"

	"boatyard/internal/proxy"
	"boatyard/internal/store"
)

// Service is a service with an address on the network.
type Service struct {
	ID   string
	Name string // the device's name
	// Port and Dial are a database's: connections there go to Dial. A
	// website (Port 0) goes through the proxy.
	Port int
	Dial func(ctx context.Context) (net.Conn, error)
}

// Manager runs Boatyard's devices.
type Manager struct {
	st  *store.Store
	dir string
	log *slog.Logger
	ctx context.Context
	end context.CancelFunc

	applyMu sync.Mutex // one change of the devices at a time
	namesMu sync.Mutex // one write of the names at a time
	saved   map[string]string

	mu       sync.Mutex
	cfg      Config
	started  bool
	main     *node
	nodes    map[string]*node // by service id
	services []Service
	known    map[string]bool // every service there is, see SetServices
	names    map[string]string
	panel    http.Handler
	site     http.Handler
	siteDial func(ctx context.Context) (net.Conn, error)
	domains  []Domain
	devices  map[DeviceDomain]http.Handler // see mainServe
	onChange func()
}

// New reads the settings; Start joins the network.
func New(st *store.Store, dataDir string, log *slog.Logger) (*Manager, error) {
	envknob.SetNoLogsNoSupport() // send Tailscale no logs of this server
	ctx, end := context.WithCancel(context.Background())
	m := &Manager{st: st, dir: filepath.Join(dataDir, "tailscale"), log: log, ctx: ctx, end: end, nodes: map[string]*node{}, names: map[string]string{}}
	cfg, err := loadConfig(ctx, st)
	if err != nil {
		end()
		return nil, fmt.Errorf("tailscale settings: %w", err)
	}
	m.cfg = cfg
	if b, err := st.Setting(ctx, keyNames); err == nil {
		_ = json.Unmarshal(b, &m.names)
		m.saved = maps.Clone(m.names)
	}
	return m, nil
}

// SetPanel is what the server's own device serves when the panel is on.
func (m *Manager) SetPanel(h http.Handler) {
	m.mu.Lock()
	m.panel = h
	m.mu.Unlock()
	m.apply()
}

// SetProxy says how to reach the proxy, which answers for private services.
func (m *Manager) SetProxy(dial func(ctx context.Context) (net.Conn, error)) {
	m.mu.Lock()
	m.siteDial = dial
	m.site = nil
	m.mu.Unlock()
}

// OnChange runs fn when a device's name or state changed.
func (m *Manager) OnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

// Start joins the network, if that is on. It doesn't wait for it.
func (m *Manager) Start() {
	m.mu.Lock()
	m.started = true
	m.mu.Unlock()
	m.apply()
}

// Close takes every device offline.
func (m *Manager) Close() {
	m.end()
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	all := slices.Collect(maps.Values(m.nodes))
	if m.main != nil {
		all = append(all, m.main)
	}
	m.main, m.nodes, m.started = nil, map[string]*node{}, false
	m.mu.Unlock()
	each(all, (*node).stop)
}

func each(ns []*node, f func(*node)) {
	var wg sync.WaitGroup
	for _, n := range ns {
		wg.Add(1)
		go func() { defer wg.Done(); f(n) }()
	}
	wg.Wait()
}

// Config is the current settings, the key included.
func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cfg
	c.Tags = slices.Clone(c.Tags)
	c.Domains = slices.Clone(c.Domains)
	return c
}

// Save stores new settings and applies them.
func (m *Manager) Save(ctx context.Context, c Config) error {
	c.Normalize()
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := m.st.SetSetting(ctx, keyConfig, b); err != nil {
		return err
	}
	m.mu.Lock()
	m.cfg = c
	m.mu.Unlock()
	m.apply()
	m.changed()
	return nil
}

// Disconnect signs every device out and forgets the settings. Tailscale
// keeps listing them as expired until someone removes them there.
func (m *Manager) Disconnect(ctx context.Context) error {
	if err := m.st.SetSetting(ctx, keyConfig, nil); err != nil {
		return err
	}
	m.applyMu.Lock()
	m.mu.Lock()
	all := slices.Collect(maps.Values(m.nodes))
	if m.main != nil {
		all = append(all, m.main)
	}
	m.main, m.nodes, m.names = nil, map[string]*node{}, map[string]string{}
	m.cfg = Config{}
	m.cfg.Normalize()
	m.mu.Unlock()
	each(all, (*node).leave)
	err := os.RemoveAll(m.dir)
	m.applyMu.Unlock()
	m.saveNames()
	m.changed()
	return err
}

// SetServices says which services have an address on the network, and which
// services there are at all: a deleted one's device leaves the network, one
// that is only switched off keeps its name for later.
func (m *Manager) SetServices(list []Service, known map[string]bool) {
	m.mu.Lock()
	m.services, m.known = list, known
	m.mu.Unlock()
	m.apply()
}

func (m *Manager) apply() {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	if !m.started || m.ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	cfg := m.cfg
	key, tags := cfg.authKey()
	if m.site == nil && m.siteDial != nil {
		m.site = siteHandler(m.siteDial)
	}
	var stop, leave []*node
	var gone []string // directories
	wants := map[string]want{}
	serves := map[string]serve{}
	if cfg.Enabled {
		for _, s := range m.services {
			wants[s.ID] = want{id: s.ID, hostname: s.Name, key: key, tags: strings.Join(tags, ","), raw: s.Port}
			serves[s.ID] = serve{http: withService(m.site, s.ID), dial: s.Dial}
		}
	}
	for id, n := range m.nodes {
		if w, ok := wants[id]; ok && same(n, w) {
			n.setServe(serves[id])
			continue
		}
		if m.known != nil && !m.known[id] {
			leave = append(leave, n)
		} else {
			stop = append(stop, n)
		}
		delete(m.nodes, id)
	}
	if m.known != nil {
		if ds, err := os.ReadDir(filepath.Join(m.dir, "services")); err == nil {
			for _, d := range ds {
				if !m.known[d.Name()] {
					gone = append(gone, d.Name())
				}
			}
		}
	}
	mw := want{hostname: cfg.Hostname, key: key, tags: strings.Join(tags, ",")}
	if m.main != nil && (!cfg.Enabled || !same(m.main, mw)) {
		stop = append(stop, m.main)
		m.main = nil
	}
	if m.main != nil {
		m.main.setServe(m.mainServe())
	}
	m.mu.Unlock()

	// Two may not use one device's state at once.
	each(stop, (*node).stop)
	each(leave, (*node).leave)
	forget := false
	for _, id := range gone {
		if err := os.RemoveAll(filepath.Join(m.dir, "services", id)); err != nil {
			m.log.Warn("tailscale: remove a deleted service's device", "err", err)
		}
		forget = true
	}

	m.mu.Lock()
	for _, id := range gone {
		delete(m.names, id)
	}
	if cfg.Enabled && m.main == nil {
		m.main = startNode(m.ctx, mw, filepath.Join(m.dir, "server"), m.mainServe(), m.log, m.nodeChanged)
	}
	for id, w := range wants {
		if m.nodes[id] == nil {
			m.nodes[id] = startNode(m.ctx, w, filepath.Join(m.dir, "services", id), serves[id], m.log, m.nodeChanged)
		}
	}
	m.mu.Unlock()
	if forget {
		m.saveNames()
	}
}

// same: the node needs no restart to be what w says. A new key is for
// devices that aren't signed in yet.
func same(n *node, w want) bool {
	if n.status().State == StateRunning {
		w.key, w.tags = n.want.key, n.want.tags
	}
	return n.want == w
}

// nodeChanged runs on a node's goroutine, which apply may be waiting for.
func (m *Manager) nodeChanged() {
	go func() {
		m.saveNames()
		m.changed()
	}()
}

func (m *Manager) changed() {
	m.mu.Lock()
	fn := m.onChange
	m.mu.Unlock()
	if fn != nil && m.ctx.Err() == nil {
		fn()
	}
}

func (m *Manager) saveNames() {
	m.namesMu.Lock()
	defer m.namesMu.Unlock()
	m.mu.Lock()
	for id, n := range m.nodes {
		if name := n.status().Name; name != "" {
			m.names[id] = name
		}
	}
	now := maps.Clone(m.names)
	m.mu.Unlock()
	if maps.Equal(m.saved, now) || m.ctx.Err() != nil {
		return
	}
	var b []byte // none: forget the setting
	if len(now) > 0 {
		b, _ = json.Marshal(now)
	}
	if err := m.st.SetSetting(m.ctx, keyNames, b); err != nil {
		m.log.Warn("tailscale: note the devices' names", "err", err)
		return
	}
	m.saved = now
}

// ---- status ----

// Status is everything about the network, for the panel.
type Status struct {
	Main     NodeStatus   `json:"device"`
	Services []NodeStatus `json:"services"`
	Devices  []Device     `json:"devices"`
	// Network is the name every device's full name ends with.
	Network string `json:"network,omitempty"`
}

// Status of every device. Boatyard's own services are not among Devices.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{Main: NodeStatus{Hostname: m.cfg.Hostname, State: StateOff}, Services: []NodeStatus{}, Devices: []Device{}}
	mine := map[string]bool{}
	for _, n := range m.nodes {
		st := n.status()
		s.Services = append(s.Services, st)
		mine[st.Name] = true
	}
	slices.SortFunc(s.Services, func(a, b NodeStatus) int { return strings.Compare(a.Hostname, b.Hostname) })
	if m.main != nil {
		s.Main = m.main.status()
		m.main.mu.Lock()
		s.Network = m.main.suffix
		for _, d := range m.main.peers {
			if !mine[d.Full] {
				s.Devices = append(s.Devices, d)
			}
		}
		m.main.mu.Unlock()
	}
	return s
}

// Enabled reports whether Boatyard should be on the network.
func (m *Manager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.Enabled
}

// Name is a service's full name on the network, as last known, "" when it
// never had one.
func (m *Manager) Name(serviceID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.names[serviceID]
}

// FullName is a device's full name, "" when it isn't known.
func (m *Manager) FullName(device string) string {
	if n := m.mainNode(); n != nil {
		if d, ok := n.find(device); ok {
			return d.Full
		}
	}
	return ""
}

func (m *Manager) mainNode() *node {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.main
}

// ---- dialing ----

// joinWait is how long a dial waits for the device to be on the network:
// right after a start it isn't yet.
var joinWait = 15 * time.Second

var errOff = errors.New("this server isn't connected to Tailscale (Settings → Tailscale)")

// DialDevice connects to a port of a device on the network, and never to
// anything else.
func (m *Manager) DialDevice(ctx context.Context, device string, port int) (net.Conn, error) {
	n := m.mainNode()
	if n == nil {
		return nil, fmt.Errorf("%s: %w", device, errOff)
	}
	if !n.wait(ctx, joinWait) {
		return nil, fmt.Errorf("%s: %w", device, notYet(n))
	}
	d, ok := n.find(device)
	if !ok {
		return nil, fmt.Errorf("there is no device called %s on the Tailscale network that this server may see", device)
	}
	return n.dialDevice(ctx, d, fmt.Sprint(port))
}

func notYet(n *node) error {
	st := n.status()
	switch {
	case st.State == StateLogin:
		return errors.New("this server isn't signed in to Tailscale yet (Settings → Tailscale)")
	case st.State == StateApproval:
		return errors.New("this server waits for approval in Tailscale's admin console")
	case st.Error != "":
		return errors.New("this server can't connect to Tailscale: " + st.Error)
	}
	return errors.New("this server isn't on the Tailscale network yet")
}

var ownRanges = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// Inside reports whether host can only be on a Tailscale network: a name
// under ts.net, or an address of its ranges.
func Inside(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if strings.HasSuffix(host, ".ts.net") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && slices.ContainsFunc(ownRanges, func(p netip.Prefix) bool { return p.Contains(ip.Unmap()) })
}

// ownTailscale: the server itself runs Tailscale, next to Boatyard. Without
// it an address that is only meant for that network leads who knows where.
var ownTailscale = func() bool {
	_, err := net.InterfaceByName("tailscale0")
	return err == nil
}

// Dial connects to addr: over the Tailscale network when it is a device
// there, else as usual.
func (m *Manager) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	usual := net.Dialer{Timeout: 15 * time.Second}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	n := m.mainNode()
	if n == nil {
		if Inside(host) && !ownTailscale() {
			return nil, fmt.Errorf("%s: %w", host, errOff)
		}
		return usual.DialContext(ctx, network, addr)
	}
	if Inside(host) || !strings.Contains(host, ".") && host != "localhost" {
		joined := n.wait(ctx, joinWait)
		if d, ok := n.find(host); ok {
			return n.dialDevice(ctx, d, port)
		}
		if Inside(host) {
			switch {
			case ownTailscale():
				return usual.DialContext(ctx, network, addr)
			case !joined:
				return nil, fmt.Errorf("%s: %w", host, notYet(n))
			}
			return nil, fmt.Errorf("there is no device %s on the Tailscale network that this server may see: check the name and the access rules", host)
		}
	} else if ip, err := netip.ParseAddr(host); err != nil && !ip.IsValid() {
		// A name of one's own may point at a device there.
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, _ := net.DefaultResolver.LookupNetIP(rctx, "ip", host)
		cancel()
		for _, ip := range ips {
			if !Inside(ip.Unmap().String()) {
				continue
			}
			n.wait(ctx, joinWait)
			if d, ok := n.find(ip.Unmap().String()); ok {
				return n.dialDevice(ctx, d, port)
			}
		}
	}
	return usual.DialContext(ctx, network, addr)
}

// ---- private services, through the proxy ----

// serviceKey holds a service's id, or a domain's key (proxy.PrivateDomainKey).
type serviceKey struct{}

func withService(h http.Handler, id string) http.Handler {
	if h == nil {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), serviceKey{}, id)))
	})
}

// siteHandler passes requests to the proxy's own entrance for private
// services, which only boatyard-server can reach, and says there who asks for what.
func siteHandler(dial func(ctx context.Context) (net.Conn, error)) http.Handler {
	target := &url.URL{Scheme: "http", Host: "private"}
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport: &http.Transport{MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second, DisableCompression: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			dropOwnHeaders(r.Out.Header)
			id, _ := r.In.Context().Value(serviceKey{}).(string)
			from, _, _ := net.SplitHostPort(r.In.RemoteAddr)
			scheme := "http"
			if r.In.TLS != nil {
				scheme = "https"
			}
			r.Out.Header.Set(proxy.PrivateServiceHeader, id)
			r.Out.Header.Set(proxy.PrivateClientHeader, from)
			r.Out.Header.Set(proxy.PrivateProtoHeader, scheme)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "The proxy doesn't answer. Try again in a minute.", http.StatusBadGateway)
		},
	}
}
