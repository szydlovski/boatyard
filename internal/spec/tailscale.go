package spec

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Tailscale is what a service has to do with the owner's Tailscale network.
// Whoever is on that network are the owner's own devices, so like host mounts
// it is only set in the panel, the CLI or the API, never by a stack file or
// a preview.
type Tailscale struct {
	// Private gives the service an address there, next to its domains or
	// instead of them.
	Private *Private `json:"private,omitempty"`
	// Domains are the owner's own names for it that only open there. They
	// lead to this server's device, so the service needs none of its own.
	// They are kept apart from the service's public domains: whatever
	// doesn't know of them, an older Boatyard too, opens nothing to the
	// internet.
	Domains []PrivateDomain `json:"domains,omitempty"`
	// Reach are devices there the service may connect to, each with a port:
	// "nas:9000". Nothing else on that network can be reached.
	Reach []string `json:"reach,omitempty"`
}

// Private is a service's address on the Tailscale network: a device of its
// own, https://<name>.<network>.ts.net, or <name>:<port> for a database.
type Private struct {
	// Name of the device. Default: <service>-<environment>-<project>.
	Name string `json:"name,omitempty"`
	// Port inside the container. A database's is its own.
	Port int `json:"port,omitempty"`
	// Target is the compose service that receives the traffic.
	Target string `json:"target,omitempty"`
}

// PrivateDomain is one of the owner's domains, open on the Tailscale network
// only.
type PrivateDomain struct {
	Host  string   `json:"host"`
	Paths []string `json:"paths,omitempty"` // prefixes like "/api"; empty = everything
	Port  int      `json:"port"`
	// Target is the compose service that receives the traffic.
	Target string `json:"target,omitempty"`
}

// TailscaleDomains are the service's domains that only open on the Tailscale
// network.
func (s *Service) TailscaleDomains() []PrivateDomain {
	if s == nil || s.Tailscale == nil {
		return nil
	}
	return s.Tailscale.Domains
}

// OnTailscale reports whether the service can be opened on the Tailscale
// network, at a device of its own or at a domain.
func (s *Service) OnTailscale() bool {
	return s.PrivateAddress() != nil || len(s.TailscaleDomains()) > 0
}

// PrivateAddress is the service's address on the Tailscale network, nil
// when it has none.
func (s *Service) PrivateAddress() *Private {
	if s == nil || s.Tailscale == nil {
		return nil
	}
	return s.Tailscale.Private
}

// Reached is every way traffic gets to the service through a port: Served,
// and its addresses on the Tailscale network. For the ports only: an entry
// without a host may be either.
func (s *Service) Reached() []Domain {
	if s.Kind == KindDatabase || !s.OnTailscale() {
		return s.Served()
	}
	out := slices.Clone(s.Served())
	if p := s.PrivateAddress(); p != nil {
		out = append(out, Domain{Port: p.Port, Target: p.Target})
	}
	for _, d := range s.TailscaleDomains() {
		out = append(out, Domain{Port: d.Port, Target: d.Target})
	}
	return out
}

var deviceRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// ParseReach reads "nas:9000" or "nas.tail1234.ts.net:9000".
func ParseReach(s string) (device string, port int, err error) {
	host, p, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, fmt.Errorf("%q must be a device and a port, such as nas:9000", s)
	}
	port, err = strconv.Atoi(p)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("%q: the port must be 1-65535", s)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", 0, fmt.Errorf("%q: use the device's name instead of its address", s)
	}
	if !deviceRe.MatchString(host) || host == "localhost" || len(host) > 253 {
		return "", 0, fmt.Errorf("%q: %q is not a device name", s, host)
	}
	return host, port, nil
}

// CleanHost is a host name as a person may have typed it, without what
// doesn't belong to it.
func CleanHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	return strings.TrimSuffix(strings.TrimSuffix(h, "/"), ".")
}

// CheckPrivateHost says why h can't be a domain that opens on the Tailscale
// network only.
func CheckPrivateHost(h string) error {
	_, ip := netip.ParseAddr(h)
	switch {
	case strings.HasPrefix(h, "*"):
		return fmt.Errorf("%s: a wildcard can't open on Tailscale only; list the names one by one", h)
	case !hostRe.MatchString(h) || !strings.Contains(h, ".") || ip == nil || len(h) > 253:
		return fmt.Errorf("%q is not a domain such as wiki.example.com", h)
	case strings.HasSuffix(h, ".ts.net"):
		return fmt.Errorf("%s: names under ts.net belong to Tailscale; use a domain of yours, or give the service a device of its own", h)
	case strings.HasSuffix(h, ".localhost"):
		return fmt.Errorf("%s only leads to one's own computer", h)
	}
	return nil
}

func (s *Service) normalizeTailscale() {
	t := s.Tailscale
	if t == nil {
		return
	}
	if p := t.Private; p != nil {
		p.Name = strings.ToLower(strings.TrimSpace(p.Name))
		switch {
		case s.Kind == KindDatabase && s.Database != nil:
			p.Port, p.Target = s.Database.Port(), ""
		case s.Kind == KindStatic:
			p.Port, p.Target = 80, ""
		case s.Kind == KindBucket && p.Port == 0:
			p.Port = BucketAPIPort
		}
	}
	for i := range t.Domains {
		d := &t.Domains[i]
		d.Host = CleanHost(d.Host)
		slices.Sort(d.Paths)
		switch {
		case s.Kind == KindStatic:
			d.Port, d.Target = 80, ""
		case s.Kind == KindBucket && d.Port == 0:
			d.Port = BucketAPIPort
		}
	}
	for i, r := range t.Reach {
		t.Reach[i] = strings.ToLower(strings.TrimSpace(r))
	}
	slices.Sort(t.Reach)
	t.Reach = slices.Compact(t.Reach)
	if t.Private == nil && len(t.Reach) == 0 && len(t.Domains) == 0 {
		s.Tailscale = nil
	}
}

func (s *Service) checkTailscale(add func(string, ...any)) {
	t := s.Tailscale
	if t == nil {
		return
	}
	if p := t.Private; p != nil {
		if p.Name != "" && (!deviceRe.MatchString(p.Name) || strings.Contains(p.Name, ".")) {
			add("tailscale.private.name: %q must be lowercase letters, digits and dashes", p.Name)
		}
		if p.Port < 1 || p.Port > 65535 {
			add("tailscale.private.port: the port the service listens on, 1-65535")
		}
		if s.Kind == KindCompose && p.Target == "" {
			add("tailscale.private.target: name the compose service that receives the traffic")
		}
		if s.Kind != KindCompose && p.Target != "" {
			add("tailscale.private.target is only for compose stacks")
		}
		if s.Kind == KindBucket && p.Port != BucketAPIPort && p.Port != BucketWebPort {
			add("tailscale.private.port: %d (S3 API) or %d (public files)", BucketAPIPort, BucketWebPort)
		}
		if s.IsShared() {
			add("tailscale.private: a shared database has no server of its own to give an address; use a dedicated one")
		}
	}
	s.checkPrivateDomains(add)
	if len(t.Reach) > 0 && s.Kind != KindApp && s.Kind != KindCompose {
		add("tailscale.reach: only apps, workers and compose stacks connect to other devices")
	}
	if len(t.Reach) > 50 {
		add("tailscale.reach: at most 50 entries")
	}
	for i, r := range t.Reach {
		if _, _, err := ParseReach(r); err != nil {
			add("tailscale.reach[%d]: %v", i, err)
		}
	}
}

func (s *Service) checkPrivateDomains(add func(string, ...any)) {
	ds := s.TailscaleDomains()
	if len(ds) == 0 {
		return
	}
	if s.Kind == KindDatabase {
		add("tailscale.domains: a domain can't lead to a database, which several could share a port with; use tailscale.private")
		return
	}
	if len(ds) > 50 {
		add("tailscale.domains: at most 50 entries")
	}
	public := map[string]bool{}
	for _, d := range s.Domains {
		public[strings.ToLower(d.Host)] = true
	}
	seen := map[string]bool{}
	for i, d := range ds {
		if err := CheckPrivateHost(d.Host); err != nil {
			add("tailscale.domains[%d]: %v", i, err)
			continue
		}
		if public[d.Host] {
			add("tailscale.domains[%d]: %s is one of the service's public domains too; it can only be one of them", i, d.Host)
		}
		if d.Port < 1 || d.Port > 65535 {
			add("tailscale.domains[%d]: port must be 1-65535", i)
		}
		if s.Kind == KindBucket && d.Port != BucketAPIPort && d.Port != BucketWebPort {
			add("tailscale.domains[%d]: port %d (S3 API) or %d (public files)", i, BucketAPIPort, BucketWebPort)
		}
		if s.Kind == KindCompose && d.Target == "" {
			add("tailscale.domains[%d]: target (compose service) is required", i)
		}
		if s.Kind != KindCompose && d.Target != "" {
			add("tailscale.domains[%d]: target is only for compose stacks", i)
		}
		paths := d.Paths
		if len(paths) == 0 {
			paths = []string{"/"}
		}
		for _, p := range paths {
			if !strings.HasPrefix(p, "/") {
				add("tailscale.domains[%d]: path %q must start with /", i, p)
			}
			if seen[d.Host+p] {
				add("tailscale.domains[%d]: %s%s is listed twice", i, d.Host, p)
			}
			seen[d.Host+p] = true
		}
	}
}
