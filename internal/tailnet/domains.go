package tailnet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/proxy"
	"boatyard/internal/spec"
)

// The owner's own domains that only open on the network. They all lead to
// this server's device, which tells them apart by name: a service's go to
// the proxy, others on to another device.

// DeviceDomain is a domain that opens something on another device, such as
// the pages of a NAS.
type DeviceDomain struct {
	Host   string `json:"host"`
	Device string `json:"device"` // its name on the network
	Port   int    `json:"port"`
	// HTTPS: the device itself speaks HTTPS on that port. Its certificate is
	// not checked, since Tailscale already proves which device answers.
	HTTPS bool `json:"https,omitempty"`
}

// Domain is a domain this server's device answers for.
type Domain struct {
	Host string
	// Cert is its certificate; without one it answers over plain HTTP, which
	// Tailscale encrypts on the way.
	Cert *tls.Certificate
	// Device is where it leads; nil: a service, through the proxy.
	Device *DeviceDomain
}

// maxDeviceDomains keeps the settings to a size a person can oversee.
const maxDeviceDomains = 100

func (c *Config) normalizeDomains() {
	for i := range c.Domains {
		d := &c.Domains[i]
		d.Host = spec.CleanHost(d.Host)
		d.Device = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d.Device), "."))
	}
}

func (c Config) validateDomains() error {
	if len(c.Domains) > maxDeviceDomains {
		return fmt.Errorf("at most %d domains for other devices", maxDeviceDomains)
	}
	seen := map[string]bool{}
	for _, d := range c.Domains {
		if err := spec.CheckPrivateHost(d.Host); err != nil {
			return err
		}
		if seen[d.Host] {
			return fmt.Errorf("%s is listed twice", d.Host)
		}
		seen[d.Host] = true
		if _, _, err := spec.ParseReach(net.JoinHostPort(d.Device, strconv.Itoa(d.Port))); err != nil {
			return fmt.Errorf("%s: %w", d.Host, err)
		}
	}
	return nil
}

// DeviceDomains are the domains that lead to other devices.
func (m *Manager) DeviceDomains() []DeviceDomain {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.cfg.Domains)
}

// Address is this server's address on the network, "" while it isn't there.
func (m *Manager) Address() string {
	n := m.mainNode()
	if n == nil {
		return ""
	}
	return n.status().address()
}

// address is the one names point at: IPv4, unless the network has none.
func (n NodeStatus) address() string {
	if n.State != StateRunning {
		return ""
	}
	for _, ip := range n.IPs {
		if !strings.Contains(ip, ":") {
			return ip
		}
	}
	if len(n.IPs) > 0 {
		return n.IPs[0]
	}
	return ""
}

// SetDomains says which domains this server's device answers for.
func (m *Manager) SetDomains(list []Domain) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.domains = list
	if m.main != nil {
		m.main.setServe(m.mainServe())
	}
}

// site is one domain on a device.
type site struct {
	http http.Handler
	cert *tls.Certificate
}

// mainServe is what this server's device answers with. Hold m.mu.
func (m *Manager) mainServe() serve {
	sv := serve{sites: map[string]site{}}
	if m.cfg.Panel {
		sv.http = m.panel
	}
	used := map[DeviceDomain]http.Handler{}
	for _, d := range m.domains {
		s := site{cert: d.Cert, http: withService(m.site, proxy.PrivateDomainKey(d.Host))}
		if d.Device != nil {
			// Kept from before, with the connections it has open.
			if s.http = m.devices[*d.Device]; s.http == nil {
				s.http = m.deviceHandler(*d.Device)
			}
			used[*d.Device] = s.http
		}
		sv.sites[d.Host] = s
	}
	m.devices = used
	return sv
}

// deviceHandler passes requests on to a device.
func (m *Manager) deviceHandler(d DeviceDomain) http.Handler {
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort(d.Device, strconv.Itoa(d.Port))}
	if d.HTTPS {
		target.Scheme = "https"
	}
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport: &http.Transport{MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second, DisableCompression: true, TLSHandshakeTimeout: 10 * time.Second,
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // see DeviceDomain.HTTPS
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				return m.DialDevice(ctx, d.Device, d.Port)
			}},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			dropOwnHeaders(r.Out.Header)
			r.SetXForwarded()
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			m.log.Debug("tailscale: a domain's device", "host", d.Host, "device", d.Device, "err", err)
			http.Error(w, fmt.Sprintf("%s doesn't answer on port %d. Check that it is on, and that Tailscale's access rules let this server reach it.", d.Device, d.Port), http.StatusBadGateway)
		},
	}
}

// dropOwnHeaders removes what only Boatyard or Tailscale may say.
func dropOwnHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(k, "X-Boatyard-") || strings.HasPrefix(k, "Tailscale-") {
			h.Del(k)
		}
	}
}

// hostOf is the host name a request is for.
func hostOf(r *http.Request) string {
	h := r.Host
	if name, _, err := net.SplitHostPort(h); err == nil {
		h = name
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}
