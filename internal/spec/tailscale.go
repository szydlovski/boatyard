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

// PrivateAddress is the service's address on the Tailscale network, nil
// when it has none.
func (s *Service) PrivateAddress() *Private {
	if s == nil || s.Tailscale == nil {
		return nil
	}
	return s.Tailscale.Private
}

// Reached is every way traffic gets to the service through a port: Served,
// and its address on the Tailscale network. For the ports only: an entry
// without a host may be either.
func (s *Service) Reached() []Domain {
	p := s.PrivateAddress()
	if p == nil || s.Kind == KindDatabase {
		return s.Served()
	}
	return append(slices.Clone(s.Served()), Domain{Port: p.Port, Target: p.Target})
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
	for i, r := range t.Reach {
		t.Reach[i] = strings.ToLower(strings.TrimSpace(r))
	}
	slices.Sort(t.Reach)
	t.Reach = slices.Compact(t.Reach)
	if t.Private == nil && len(t.Reach) == 0 {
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
