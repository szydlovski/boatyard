package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/backup"
	"boatyard/internal/engine"
	"boatyard/internal/spec"
	"boatyard/internal/store"
	"boatyard/internal/tailnet"
)

// The Tailscale network (packages tailnet and engine/tailnet.go).

// tailscaleView is GET /api/v1/system/tailscale. The key itself never leaves.
type tailscaleView struct {
	Enabled  bool     `json:"enabled"`
	Hostname string   `json:"hostname"`
	KeyKind  string   `json:"keyKind"` // "", auth or oauth
	Tags     []string `json:"tags"`
	Panel    bool     `json:"panel"`
	PanelURL string   `json:"panelUrl,omitempty"`
	tailnet.Status
	Services []tailscaleService `json:"services"`
	// Domains are the owner's own that only open there.
	Domains []tailscaleDomain `json:"domains"`
	// Reach is what Boatyard and its services connect to there.
	Reach []tailscaleReach `json:"reach"`
	// Policy is an access policy that allows that and nothing else.
	Policy string `json:"policy"`
}

type tailscaleService struct {
	tailnet.NodeStatus
	Service string `json:"service"` // project.environment.name
	URL     string `json:"url,omitempty"`
}

// tailscaleDomain leads to a service, or to another device.
type tailscaleDomain struct {
	engine.PrivateDomain
	Service     string `json:"service,omitempty"` // project.environment.name
	Device      string `json:"device,omitempty"`
	Port        int    `json:"port,omitempty"` // of the device
	DeviceHTTPS bool   `json:"deviceHttps,omitempty"`
}

type tailscaleReach struct {
	From   string `json:"from"` // a service, or "backups to <location>"
	Device string `json:"device"`
	Port   int    `json:"port"`
	Known  bool   `json:"known"` // such a device is there
}

func (s *Server) tailscaleOff() error {
	if s.tailnet == nil {
		return errf(503, "tailscale_unavailable", "", "Tailscale is not available on this server")
	}
	return nil
}

func (s *Server) getTailscale(w http.ResponseWriter, r *http.Request) error {
	if err := s.tailscaleOff(); err != nil {
		return err
	}
	v, err := s.tailscale(r.Context())
	if err != nil {
		return err
	}
	if readOnly(r) { // whoever opens a link decides whose network it joins
		v.Main.LoginURL = ""
		for i := range v.Services {
			v.Services[i].LoginURL = ""
		}
	}
	writeJSON(w, 200, v)
	return nil
}

func nodeURL(n tailnet.NodeStatus) string {
	switch {
	case n.Name == "":
		return ""
	case n.HTTPS:
		return "https://" + n.Name
	}
	return "http://" + n.Name
}

func (s *Server) tailscale(ctx context.Context) (tailscaleView, error) {
	c := s.tailnet.Config()
	v := tailscaleView{Enabled: c.Enabled, Hostname: c.Hostname, KeyKind: c.KeyKind(), Tags: c.Tags, Panel: c.Panel, Status: s.tailnet.Status(),
		Services: []tailscaleService{}, Domains: []tailscaleDomain{}, Reach: []tailscaleReach{}}
	if c.Panel {
		v.PanelURL = nodeURL(v.Main)
	}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return v, err
	}
	if svcs, err = s.st.WithSpecs(ctx, svcs, func(v store.Service) int { return v.Revision }); err != nil {
		return v, err
	}
	byID := map[string]store.Service{}
	for _, x := range svcs {
		byID[x.ID] = x
	}
	for _, n := range v.Status.Services {
		x := tailscaleService{NodeStatus: n, Service: target(byID[n.ServiceID]), URL: nodeURL(n)}
		if byID[n.ServiceID].Kind == spec.KindDatabase {
			x.URL = "" // see its connection details
		}
		v.Services = append(v.Services, x)
	}
	find := func(host string) (tailnet.Device, bool) {
		for _, d := range v.Devices {
			if host == d.Name || host == d.Full || slices.Contains(d.IPs, host) {
				return d, true
			}
		}
		return tailnet.Device{}, false
	}
	add := func(from, host string, port int) {
		d, known := find(host)
		if known {
			host = d.Name
		}
		v.Reach = append(v.Reach, tailscaleReach{From: from, Device: host, Port: port, Known: known})
	}
	if s.backups != nil {
		ls, err := s.backups.Locations(ctx)
		if err != nil {
			return v, err
		}
		for _, l := range ls {
			host, port := locationAddr(l)
			if _, known := find(host); known || tailnet.Inside(host) {
				add("backups to "+l.Name, host, port)
			}
		}
	}
	for _, x := range svcs {
		if x.Spec == nil || x.Spec.Tailscale == nil {
			continue
		}
		for _, e := range x.Spec.Tailscale.Reach {
			if d, p, err := spec.ParseReach(e); err == nil {
				add(target(x), d, p)
			}
		}
	}
	devices := map[string]tailnet.DeviceDomain{}
	for _, d := range c.Domains {
		devices[d.Host] = d
		add("whoever opens "+d.Host, d.Device, d.Port)
	}
	ds, err := s.eng.PrivateDomains(ctx)
	if err != nil {
		return v, err
	}
	for _, d := range ds {
		x := tailscaleDomain{PrivateDomain: d}
		if d.ServiceID != "" {
			x.Service = target(byID[d.ServiceID])
		} else if to, ok := devices[d.Host]; ok {
			x.Device, x.Port, x.DeviceHTTPS = to.Device, to.Port, to.HTTPS
		}
		v.Domains = append(v.Domains, x)
	}
	v.Policy = accessPolicy(c.Tags, v.Reach, find)
	return v, nil
}

// locationAddr is where a storage location is reached; "" for a folder.
func locationAddr(l backup.Location) (host string, port int) {
	switch l.Kind() {
	case backup.TypeSFTP:
		if l.SFTP != nil {
			return strings.ToLower(l.SFTP.Host), l.SFTP.Port
		}
	case backup.TypeS3:
		u, err := url.Parse(l.Endpoint)
		if err != nil {
			return "", 0
		}
		port, _ := strconv.Atoi(u.Port())
		if port == 0 {
			port = 443
			if u.Scheme == "http" {
				port = 80
			}
		}
		return strings.ToLower(u.Hostname()), port
	}
	return "", 0
}

// accessPolicy is a Tailscale access policy that keeps a server that was
// broken into from getting any further than the devices it needs. Tailscale
// allows everything until its default rule is gone, and rules only add up,
// so the snippet is the whole list of grants.
func accessPolicy(tags []string, reach []tailscaleReach, find func(string) (tailnet.Device, bool)) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	var b strings.Builder
	b.WriteString("{\n\t\"tagOwners\": {\n")
	for _, t := range tags {
		fmt.Fprintf(&b, "\t\t%s: [\"autogroup:admin\"],\n", q(t))
	}
	b.WriteString("\t},\n\t\"grants\": [\n\t\t// Your own devices reach everything, Boatyard's private services too.\n")
	b.WriteString("\t\t{\"src\": [\"autogroup:member\"], \"dst\": [\"*\"], \"ip\": [\"*\"]},\n")
	ports := map[string][]int{}
	var order []string
	for _, r := range reach {
		if ports[r.Device] == nil {
			order = append(order, r.Device)
		}
		if !slices.Contains(ports[r.Device], r.Port) {
			ports[r.Device] = append(ports[r.Device], r.Port)
		}
	}
	slices.Sort(order)
	if len(order) == 0 {
		b.WriteString("\t\t// Boatyard itself reaches nothing: no backups or services go to a device yet.\n")
	}
	var src []string
	for _, t := range tags {
		src = append(src, q(t))
	}
	for _, name := range order {
		dst := ""
		if d, ok := find(name); ok {
			for _, ip := range d.IPs {
				if a, err := netip.ParseAddr(ip); err == nil && a.Is4() {
					dst = ip
				}
			}
		} else if _, err := netip.ParseAddr(name); err == nil {
			dst = name
		}
		if dst == "" {
			fmt.Fprintf(&b, "\t\t// %s isn't on the network yet: no rule for it.\n", strings.ReplaceAll(name, "\n", " "))
			continue
		}
		slices.Sort(ports[name])
		var ps []string
		for _, p := range ports[name] {
			ps = append(ps, q(fmt.Sprintf("tcp:%d", p)))
		}
		fmt.Fprintf(&b, "\t\t// Boatyard reaches %s there, and nothing else.\n\t\t{\"src\": [%s], \"dst\": [%s], \"ip\": [%s]},\n", name, strings.Join(src, ", "), q(dst), strings.Join(ps, ", "))
	}
	b.WriteString("\t],\n}\n")
	return b.String()
}

// putTailscale: PUT /api/v1/system/tailscale {"enabled"?, "hostname"?,
// "key"?, "tags"?, "panel"?, "domains"?}. What is left out stays; "key": ""
// forgets it, and domains is the whole list of those that lead to devices.
func (s *Server) putTailscale(w http.ResponseWriter, r *http.Request) error {
	if err := s.tailscaleOff(); err != nil {
		return err
	}
	var req struct {
		Enabled  *bool     `json:"enabled"`
		Hostname *string   `json:"hostname"`
		Key      *string   `json:"key"`
		Tags     *[]string `json:"tags"`
		Panel    *bool     `json:"panel"`

		Domains *[]tailnet.DeviceDomain `json:"domains"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	c := s.tailnet.Config()
	if req.Enabled != nil {
		c.Enabled = *req.Enabled
	}
	if req.Hostname != nil {
		c.Hostname = *req.Hostname
	}
	if req.Key != nil {
		c.Key = *req.Key
	}
	if req.Tags != nil {
		c.Tags = *req.Tags
	}
	if req.Panel != nil {
		c.Panel = *req.Panel
	}
	if req.Domains != nil {
		c.Domains = *req.Domains
	}
	c.Normalize()
	if req.Domains != nil {
		if err := s.checkDeviceDomains(r.Context(), c.Domains); err != nil {
			return err
		}
	}
	if err := c.Validate(); err != nil {
		return errf(400, "invalid_tailscale", "", "%s", err)
	}
	if name, err := s.privateNameTaken(r.Context(), "", c.Hostname); err != nil {
		return err
	} else if name != "" {
		return errf(409, "name_taken", "", "%s is the private address of %s; pick another device name", c.Hostname, name)
	}
	if err := s.tailnet.Save(r.Context(), c); err != nil {
		return err
	}
	s.log.Info("tailscale settings saved", "enabled", c.Enabled, "panel", c.Panel, "by", actor(r))
	return s.getTailscale(w, r)
}

// checkDeviceDomains refuses domains that something else has, and turns an
// address of a device into its name, which stays when the address changes.
func (s *Server) checkDeviceDomains(ctx context.Context, ds []tailnet.DeviceDomain) error {
	all, err := s.st.OtherServices(ctx, "")
	if err != nil {
		return err
	}
	owner := map[string]string{}
	if h := s.eng.PanelHost(ctx); h != "" {
		owner[strings.ToLower(h)] = "the Boatyard panel"
	}
	for _, o := range all {
		specs := []*spec.Service{o.Spec}
		if o.DeployedRevision > 0 && o.DeployedRevision != o.Revision {
			live, err := s.st.Spec(ctx, o.ID, o.DeployedRevision)
			if err != nil {
				return err
			}
			specs = append(specs, live)
		}
		for _, sp := range specs {
			for _, d := range everyDomain(sp) {
				owner[d.Host] = target(o)
			}
		}
	}
	devices := s.tailnet.Status().Devices
	for i := range ds {
		d := &ds[i]
		if o := owner[d.Host]; d.Host != "" && o != "" {
			return errf(409, "domain_taken", "remove it there first", "%s already belongs to %s", d.Host, o)
		}
		if _, err := netip.ParseAddr(d.Device); err != nil {
			continue
		}
		at := slices.IndexFunc(devices, func(x tailnet.Device) bool { return slices.Contains(x.IPs, d.Device) })
		if at < 0 {
			return errf(400, "invalid_tailscale", "check the address, and that Tailscale's access rules let this server see the device", "there is no device at %s on the Tailscale network that this server may see", d.Device)
		}
		d.Device = devices[at].Name
	}
	return nil
}

// deleteTailscale: DELETE /api/v1/system/tailscale
func (s *Server) deleteTailscale(w http.ResponseWriter, r *http.Request) error {
	if err := s.tailscaleOff(); err != nil {
		return err
	}
	if err := s.tailnet.Disconnect(context.WithoutCancel(r.Context())); err != nil {
		return err
	}
	s.log.Info("disconnected from tailscale", "by", actor(r))
	return s.getTailscale(w, r)
}

// privateNameTaken names the service, other than self, with that device
// name; "" for none.
func (s *Server) privateNameTaken(ctx context.Context, selfID, name string) (string, error) {
	all, err := s.st.OtherServices(ctx, selfID)
	if err != nil {
		return "", err
	}
	for _, o := range all {
		if p := o.Spec.PrivateAddress(); p != nil && engine.PrivateNameOf(o, p) == name {
			return target(o), nil
		}
	}
	return "", nil
}

// privateClash refuses a device name another service or this server has:
// Tailscale would quietly add a number to one of them.
func (s *Server) privateClash(ctx context.Context, selfID string, sp *spec.Service) error {
	p := sp.PrivateAddress()
	if p == nil || p.Name == "" {
		return nil // the default is the service's own
	}
	taken, err := s.privateNameTaken(ctx, selfID, p.Name)
	if err != nil {
		return err
	}
	if taken == "" && s.tailnet != nil && s.tailnet.Config().Hostname == p.Name {
		taken = "this server itself"
	}
	if taken != "" {
		return errf(409, "name_taken", "pick another tailscale.private.name", "%s already has the Tailscale name %s", taken, p.Name)
	}
	return nil
}

// tailscaleWarnings are the parts of a service's Tailscale settings that
// won't work yet, or don't do what someone may expect.
func (s *Server) tailscaleWarnings(ctx context.Context, sp *spec.Service) []string {
	if sp == nil || sp.Tailscale == nil {
		return nil
	}
	if s.tailnet == nil || !s.tailnet.Enabled() {
		return []string{"this server isn't connected to Tailscale (Settings → Tailscale), so its Tailscale settings do nothing yet"}
	}
	var out []string
	if s.dns != nil {
		var plain []string
		for _, d := range sp.TailscaleDomains() {
			if !s.dns.Covers(ctx, d.Host) && !slices.Contains(plain, d.Host) {
				plain = append(plain, d.Host)
			}
		}
		if len(plain) > 0 {
			out = append(out, fmt.Sprintf("no connected DNS zone covers %s: point it at this server's Tailscale address (%s) yourself. It opens over http://, as a certificate needs the zone too", strings.Join(plain, ", "), firstNonEmpty(s.tailnet.Address(), "once it has one")))
		}
	}
	if sp.OnTailscale() {
		var hosts []string
		for _, d := range sp.Served() {
			if d.Platform() {
				hosts = append(hosts, "the generated address")
			} else {
				hosts = append(hosts, d.Host)
			}
		}
		if len(hosts) > 0 {
			out = append(out, "it opens on Tailscale, but stays open on the internet too, at "+strings.Join(hosts, ", "))
		}
		for _, port := range sp.Ports {
			if port.Public > 0 || port.V6() > 0 {
				out = append(out, fmt.Sprintf("it opens on Tailscale, but its port %d stays open on the internet too", port.Port))
			}
		}
	}
	if st := s.tailnet.Status(); st.Main.State == tailnet.StateRunning {
		for _, e := range sp.Tailscale.Reach {
			d, _, err := spec.ParseReach(e)
			if err == nil && !slices.ContainsFunc(st.Devices, func(x tailnet.Device) bool { return x.Name == d || x.Full == d }) {
				out = append(out, "there is no device called "+d+" on the Tailscale network that this server may see")
			}
		}
	}
	return out
}

// privateURL is the service's address on the Tailscale network.
func (s *Server) privateURL(v store.Service, nodes map[string]tailnet.NodeStatus) string {
	p := v.Spec.PrivateAddress()
	n := nodes[v.ID]
	if p == nil || n.Name == "" {
		return ""
	}
	if v.Kind == spec.KindDatabase {
		return net.JoinHostPort(n.Name, strconv.Itoa(p.Port))
	}
	return nodeURL(n)
}

// privateURLs adds to a service's view where it opens on the network.
func (s *Server) privateURLs(ctx context.Context) func(*ServiceView) {
	nodes := s.tailscaleNodes()
	var domains []engine.PrivateDomain
	if s.tailnet != nil && s.tailnet.Enabled() {
		var err error
		if domains, err = s.eng.PrivateDomains(ctx); err != nil {
			s.log.Warn("domains on the tailscale network", "err", err)
		}
	}
	return func(sv *ServiceView) {
		sv.PrivateURL = s.privateURL(sv.Service, nodes)
		// By name: several services may share a host by path.
		for _, x := range sv.Spec.TailscaleDomains() {
			i := slices.IndexFunc(domains, func(d engine.PrivateDomain) bool { return d.Host == x.Host && d.ServiceID != "" })
			if i < 0 {
				continue // not deployed yet
			}
			d := domains[i]
			d.ServiceID = sv.ID
			if len(x.Paths) > 0 {
				d.URL += strings.TrimSuffix(x.Paths[0], "/")
			}
			sv.PrivateDomains = append(sv.PrivateDomains, d)
		}
		if len(sv.PrivateDomains) > 0 {
			sv.PrivateURL = sv.PrivateDomains[0].URL
		}
	}
}

func (s *Server) tailscaleNodes() map[string]tailnet.NodeStatus {
	out := map[string]tailnet.NodeStatus{}
	if s.tailnet != nil {
		for _, n := range s.tailnet.Status().Services {
			out[n.ServiceID] = n
		}
	}
	return out
}

// attentionTailscale: devices and domains that need a person.
func (s *Server) attentionTailscale(ctx context.Context, svcs []ServiceView, now time.Time) []attentionItem {
	if s.tailnet == nil || !s.tailnet.Enabled() {
		return nil
	}
	st := s.tailnet.Status()
	var out []attentionItem
	look := func(n tailnet.NodeStatus, what, id string) {
		it := attentionItem{Kind: "tailscale", Level: levelWarn, What: what, ServiceID: id}
		switch {
		case n.State == tailnet.StateLogin:
			it.Message = what + " isn't signed in to Tailscale: open the link in Settings → Tailscale"
		case n.State == tailnet.StateApproval:
			it.Message = what + " waits for approval in Tailscale's admin console"
		case n.State == tailnet.StateError:
			it.Message = what + " can't connect to Tailscale: " + n.Error
		case n.State == tailnet.StateRunning && n.Unsaved:
			it.Message = "the Tailscale sign-in of " + what + " isn't saved, so it ends with the next restart or update: turn Tailscale off and on there and sign in again"
		case n.State == tailnet.StateRunning && n.KeyExpiry != nil && n.KeyExpiry.Sub(now) < 14*24*time.Hour:
			it.Message = fmt.Sprintf("the Tailscale sign-in of %s ends on %s: turn off key expiry for it in Tailscale's admin console, or connect with an OAuth client", what, n.KeyExpiry.Local().Format("2 January"))
		default:
			return
		}
		out = append(out, it)
	}
	look(st.Main, "this server", "")
	names := map[string]string{}
	for _, v := range svcs {
		names[v.ID] = target(v.Service)
	}
	for _, n := range st.Services {
		if names[n.ServiceID] != "" {
			look(n, names[n.ServiceID], n.ServiceID)
		}
	}
	ds, err := s.eng.PrivateDomains(ctx)
	if err != nil {
		s.log.Warn("domains on the tailscale network", "err", err)
	}
	for _, d := range ds {
		it := attentionItem{Kind: "tailscale", Level: levelWarn, What: d.Host, ServiceID: d.ServiceID}
		switch {
		case d.DNS == "conflict" || d.DNS == "error":
			it.Message = d.Host + " doesn't lead to its Tailscale address: " + d.DNSMessage
		case d.CertError != "" && !d.HTTPS:
			it.Message = "no certificate for " + d.Host + " yet, so it opens over http://: " + d.CertError
		case d.HTTPS && d.NotAfter.Sub(now) < 14*24*time.Hour:
			it.Message = fmt.Sprintf("the certificate of %s ends on %s", d.Host, d.NotAfter.Local().Format("2 January"))
			if d.CertError != "" {
				it.Message += " and couldn't be renewed: " + d.CertError
			}
		default:
			continue
		}
		out = append(out, it)
	}
	return out
}

// tailnetChanged runs when a device got its name or state, or the network
// was switched on or off: addresses in variables and apps' ways to devices
// follow.
func (s *Server) tailnetChanged() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.eng.SyncRoutes(ctx); err != nil {
		s.log.Warn("routes after a change of the tailscale network", "err", err)
	}
	if s.bridge != nil {
		s.bridge.Soon()
	}
}
