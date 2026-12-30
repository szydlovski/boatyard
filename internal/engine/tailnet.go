package engine

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"boatyard/internal/mesh"
	"boatyard/internal/ops"
	"boatyard/internal/proxy"
	"boatyard/internal/spec"
	"boatyard/internal/store"
	"boatyard/internal/tailnet"
	"boatyard/internal/tcpfwd"
)

// The owner's Tailscale network (package tailnet). Services with a private
// address answer there: websites through the proxy's private entrance,
// databases directly. And apps reach the devices their settings name: each
// such device gets an address of this server's own, which its name points to
// in the app's containers. boatyard-server listens on it, checks which service a
// connection comes from, and passes it on over Tailscale. Containers
// themselves are never on the Tailscale network.

// Tailnet is what the engine needs from package tailnet.
type Tailnet interface {
	Enabled() bool
	// Name is a service's full name there, "" when not known yet.
	Name(serviceID string) string
	// FullName is a device's, "" when it isn't known.
	FullName(device string) string
	DialDevice(ctx context.Context, device string, port int) (net.Conn, error)
	SetServices(list []tailnet.Service, known map[string]bool)
	// Address is this server's there, "" while it has none.
	Address() string
	// DeviceDomains are the owner's domains that lead to other devices.
	DeviceDomains() []tailnet.DeviceDomain
	SetDomains(list []tailnet.Domain)
}

type tailnetState struct {
	net Tailnet // nil: none
	// certSoon: a private domain may need a certificate; may be nil.
	certSoon func()

	mu sync.Mutex
	// early is what services on their way (a deploy that runs now) may
	// reach, next to what is deployed.
	early map[string][]reach

	syncMu sync.Mutex // one syncReach at a time
	fwd    *tcpfwd.Forwarder
	nat    mesh.Redirects
	warned time.Time
	swept  bool

	callerMu sync.Mutex
	callers  map[netip.Addr]string // container address → service id
	seen     int64                 // changes, when callers was read
	read     time.Time
}

// SetTailnet connects the engine to the Tailscale network.
func (e *Engine) SetTailnet(t Tailnet) {
	e.tailnet.net = t
	e.tailnet.fwd = tcpfwd.New(e.log)
	e.tailnet.nat.Chain = "BOATYARD-TAILNET"
}

// CloseTailnet ends the apps' connections to devices.
func (e *Engine) CloseTailnet() {
	if e.tailnet.fwd != nil {
		e.tailnet.fwd.Close()
	}
}

// ---- private addresses ----

// PrivateName is the device name a service gets by default.
func PrivateName(s store.Service) string {
	return strings.TrimSuffix(PlatformHost(s.Name, s.Environment, s.Project, ""), ".")
}

// PrivateNameOf is the device name of a service with a private address.
func PrivateNameOf(s store.Service, p *spec.Private) string {
	if p.Name != "" {
		return p.Name
	}
	return PrivateName(s)
}

// privateHost is the service's full name on the Tailscale network, "" when
// it isn't known.
func (e *Engine) privateHost(serviceID string) string {
	if e.main.tailnet.net == nil {
		return ""
	}
	return e.main.tailnet.net.Name(serviceID)
}

// syncPrivate gives the proxy the private routes, and the Tailscale side the
// services that have an address there.
func (e *Engine) syncPrivate(ctx context.Context, svcs []store.Service) {
	e = e.main
	if e.tailnet.net == nil {
		return
	}
	addrs := e.meshAddrs(ctx)
	var list []tailnet.Service
	for _, s := range svcs {
		p := s.Spec.PrivateAddress()
		if p == nil {
			continue
		}
		v := tailnet.Service{ID: s.ID, Name: PrivateNameOf(s, p)}
		if s.Kind == spec.KindDatabase {
			up := e.upstream(s, spec.Port{Port: p.Port})
			v.Port = p.Port
			v.Dial = func(ctx context.Context) (net.Conn, error) {
				addr, err := up(ctx)
				if err != nil {
					return nil, err
				}
				return new(net.Dialer).DialContext(ctx, "tcp", addr)
			}
		}
		list = append(list, v)
	}
	e.caddy.SetPrivate(e.privateRoutes(ctx, svcs, addrs))
	e.syncPrivateDomains(ctx, svcs)
	all, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return // a device is only removed when its service surely is
	}
	known := map[string]bool{}
	for _, s := range all {
		known[s.ID] = true
	}
	e.tailnet.net.SetServices(list, known)
}

func (e *Engine) privateRoutes(ctx context.Context, svcs []store.Service, addrs map[string]store.MeshAddr) []proxy.Route {
	var out []proxy.Route
	for _, s := range svcs {
		if s.Kind == spec.KindDatabase {
			continue
		}
		add := func(target string, port int, host string, paths []string) {
			r, ok := e.routeTo(ctx, s, target, port, addrs)
			if !ok {
				return
			}
			if s.Kind == spec.KindBucket && port == spec.BucketWebPort {
				r.UpstreamHost = bucketWebHost(s.Spec.Bucket) // the only name the storage server has for it
			}
			r.Host, r.Paths = host, paths
			out = append(out, r)
		}
		if p := s.Spec.PrivateAddress(); p != nil {
			add(p.Target, p.Port, "", nil)
		}
		for _, d := range s.Spec.TailscaleDomains() {
			add(d.Target, d.Port, d.Host, d.Paths)
		}
	}
	return out
}

// ---- devices apps reach ----

// reach is one port of one device.
type reach struct {
	device string
	port   int
}

func reaches(sp *spec.Service) []reach {
	if sp == nil || sp.Tailscale == nil {
		return nil
	}
	var out []reach
	for _, r := range sp.Tailscale.Reach {
		if d, p, err := spec.ParseReach(r); err == nil {
			out = append(out, reach{d, p})
		}
	}
	return out
}

const devicePrefix = "tailnet:"

// deviceID is the pseudo service id of a device's address.
func deviceID(device string) string { return devicePrefix + device }

func isDeviceID(id string) bool { return strings.HasPrefix(id, devicePrefix) }

// reachOf is what a service may reach: what runs, and what is being
// deployed. The list's services come without specs.
func (e *Engine) reachOf(ctx context.Context, s store.Service) []reach {
	e = e.main
	e.tailnet.mu.Lock()
	out := slices.Clone(e.tailnet.early[s.ID])
	e.tailnet.mu.Unlock()
	if s.DeployedRevision == 0 || s.Kind != spec.KindApp && s.Kind != spec.KindCompose {
		return out
	}
	if sp, err := e.st.Spec(ctx, s.ID, s.DeployedRevision); err == nil {
		out = append(out, reaches(sp)...)
	}
	return out
}

// allowReach lets the service sp describes through before its containers
// start, so its first connection already works.
func (e *Engine) allowReach(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) {
	want := reaches(sp)
	e.tailnet.mu.Lock()
	if e.tailnet.early == nil {
		e.tailnet.early = map[string][]reach{}
	}
	had := len(e.tailnet.early[s.ID]) > 0
	if len(want) > 0 {
		e.tailnet.early[s.ID] = want
	} else {
		delete(e.tailnet.early, s.ID)
	}
	e.tailnet.mu.Unlock()
	if len(want) == 0 && !had {
		return
	}
	if len(want) > 0 {
		if e.tailnet.net == nil || !e.tailnet.net.Enabled() {
			rep.Logf("warning: %s can't reach %s: this server isn't connected to Tailscale (Settings → Tailscale)", s.Name, strings.Join(sp.Tailscale.Reach, ", "))
		} else {
			rep.Logf("may reach %s over Tailscale", strings.Join(sp.Tailscale.Reach, ", "))
		}
	}
	if svcs, err := e.st.AllDeployed(ctx); err == nil {
		if err := e.syncReach(ctx, svcs); err != nil {
			rep.Logf("warning: %s can't reach devices on Tailscale: %v", s.Name, err)
		}
	}
}

// syncReach gives every device that services reach an address on this
// server, and listens there on their ports.
func (e *Engine) syncReach(ctx context.Context, svcs []store.Service) error {
	e = e.main
	t := &e.tailnet
	if t.fwd == nil {
		return nil
	}
	t.syncMu.Lock()
	defer t.syncMu.Unlock()
	users := map[reach]map[string]bool{}
	add := func(id string, rs []reach) {
		for _, r := range rs {
			if users[r] == nil {
				users[r] = map[string]bool{}
			}
			users[r][id] = true
		}
	}
	if t.net != nil && t.net.Enabled() {
		for _, s := range svcs {
			add(s.ID, reaches(s.Spec))
		}
		t.mu.Lock()
		for id, rs := range t.early {
			add(id, rs)
		}
		t.mu.Unlock()
	}
	ports := map[string][]int{}
	for r := range users {
		ports[r.device] = append(ports[r.device], r.port)
	}
	var addrs []string
	var rules []tcpfwd.Rule
	aside := mesh.CanRedirect()
	for device, ps := range ports {
		slices.Sort(ps)
		a, err := e.ensureMeshAddr(ctx, deviceID(device), ps)
		if err != nil {
			e.log.Warn("tailscale: an address for a device", "device", device, "err", err)
			continue
		}
		addrs = append(addrs, a)
		for _, p := range ps {
			r := reach{device, p}
			who := users[r]
			rules = append(rules, tcpfwd.Rule{Network: "tcp4", Host: a, Port: p, ServiceID: deviceID(device), Label: fmt.Sprintf("%s:%d", device, p),
				// Or the proxy couldn't start again while an app reaches port 443.
				Aside: aside, Elsewhere: true,
				Allow: func(from net.Addr) bool { return e.mayReach(from, who) },
				Dial: func(ctx context.Context) (net.Conn, error) {
					c, err := t.net.DialDevice(ctx, r.device, r.port)
					if err != nil {
						e.noteUnreached(r, err)
					}
					return c, err
				}})
		}
	}
	// Containers that still name an address nobody uses find it closed.
	if list, err := e.st.MeshAddrs(ctx); err == nil {
		for _, m := range list {
			if isDeviceID(m.ServiceID) && ports[strings.TrimPrefix(m.ServiceID, devicePrefix)] == nil && (t.net == nil || t.net.Enabled()) {
				_ = e.st.DeleteMeshAddr(ctx, m.ServiceID)
			}
		}
	}
	if len(rules) == 0 && len(t.fwd.Statuses()) == 0 && t.swept {
		return nil
	}
	t.swept = true // what a Boatyard that was cut off left is gone
	if err := mesh.LocalAddrs(addrs); err != nil {
		if time.Since(t.warned) > 10*time.Minute {
			t.warned = time.Now()
			e.log.Warn("tailscale: apps can't reach devices", "err", err)
		}
		return err
	}
	t.fwd.Sync(rules)
	t.nat.Sync(t.fwd.Statuses(), e.log)
	return nil
}

func (e *Engine) noteUnreached(r reach, err error) {
	e.log.Log(context.Background(), slog.LevelWarn, "tailscale: an app's connection to a device failed", "device", r.device, "port", r.port, "err", err)
}

// mayReach reports whether a connection comes from a container of one of the
// services. One from another server arrives with that server's address in the
// mesh; there the firewall knows its containers, so it counts when one of
// the services runs there.
func (e *Engine) mayReach(from net.Addr, services map[string]bool) bool {
	ap, err := netip.ParseAddrPort(from.String())
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if mesh.Prefix.Contains(ip) {
		for id := range services {
			srv := e.Placement(id)
			if srv == "" {
				continue
			}
			if i, err := e.meshIndex(ctx, srv); err == nil && i > 0 && mesh.NodeAddr(i) == ip {
				return true
			}
		}
		return false
	}
	// A container that has only just started may not be on Docker's list yet.
	for try := 0; ; try++ {
		id := e.caller(ctx, ip)
		if id != "" || try == 5 {
			return services[id]
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return false
		}
	}
}

// caller is the service whose container has the address, "" for none. A
// cron job's or a pre-deploy command's container counts too.
func (e *Engine) caller(ctx context.Context, ip netip.Addr) string {
	t := &e.tailnet
	t.callerMu.Lock()
	defer t.callerMu.Unlock()
	now := changes.Load()
	// Docker's events come a moment late: a container that just started is
	// looked for again, and so is one whose address just changed hands.
	if t.callers != nil && e.here.watched.Load() && t.seen == now && time.Since(t.read) < 5*time.Second {
		if id := t.callers[ip]; id != "" {
			return id
		}
	}
	found := map[netip.Addr]string{}
	for _, label := range []string{LabelService, LabelOneOff} {
		res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("label", label)})
		if err != nil {
			e.log.Warn("tailscale: who connects", "err", err)
			return ""
		}
		for _, c := range res.Items {
			if c.NetworkSettings == nil {
				continue
			}
			// Boatyard sets LabelService itself at create, so it names the
			// real service; LabelOneOff can also come from an image or a
			// compose file, so it is trusted only on a container that has
			// no LabelService (a genuine one-off; see oneOff). Otherwise an
			// app could carry LabelOneOff=<another service> and be taken
			// for that service here.
			if label == LabelOneOff && c.Labels[LabelService] != "" {
				continue
			}
			for _, ep := range c.NetworkSettings.Networks {
				if ep != nil && ep.IPAddress.IsValid() {
					found[ep.IPAddress.Unmap()] = c.Labels[label]
				}
			}
		}
	}
	t.callers, t.seen, t.read = found, now, time.Now()
	return found[ip]
}

// deviceHosts point the names of the devices a service reaches at their
// addresses here. A service of its environment keeps its name.
func (e *Engine) deviceHosts(ctx context.Context, s store.Service, env []store.Service) []string {
	if e.tailnet.net == nil {
		return nil
	}
	rs := e.reachOf(ctx, s)
	if len(rs) == 0 {
		return nil
	}
	list, err := e.st.MeshAddrs(ctx)
	if err != nil {
		return nil
	}
	addrs := map[string]string{}
	for _, m := range list {
		if isDeviceID(m.ServiceID) {
			addrs[strings.TrimPrefix(m.ServiceID, devicePrefix)] = m.Addr
		}
	}
	taken := map[string]bool{}
	for _, o := range env {
		taken[o.Name] = true
	}
	var out []string
	add := func(name, addr string) {
		if name != "" && !taken[name] {
			taken[name] = true
			out = append(out, name+":"+addr)
		}
	}
	for _, r := range rs {
		if a := addrs[r.device]; a != "" {
			add(r.device, a)
			add(e.tailnet.net.FullName(r.device), a)
		}
	}
	return out
}
