package engine

import (
	"context"
	"crypto/tls"
	"net/netip"
	"slices"
	"time"

	"boatyard/internal/dns"
	"boatyard/internal/proxy"
	"boatyard/internal/store"
	"boatyard/internal/tailnet"
)

// Domains that only open on the Tailscale network. Their DNS points at this
// server's address there, and their certificates come through the DNS zone
// (hostcerts.go), as nothing on the internet could answer a CA for them.
// The proxy's public ports don't know them.

// TailscaleServiceID marks the DNS records of domains that lead to other
// devices.
const TailscaleServiceID = "tailscale"

// privateHosts are all of them, sorted: the deployed services' and those of
// other devices.
func (e *Engine) privateHosts(svcs []store.Service) []string {
	var out []string
	for _, s := range svcs {
		for _, d := range s.Spec.TailscaleDomains() {
			out = append(out, d.Host)
		}
	}
	if e.main.tailnet.net != nil {
		for _, d := range e.main.tailnet.net.DeviceDomains() {
			out = append(out, d.Host)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// OnPrivateDomains runs fn, which must not wait, whenever a domain that only
// opens on the Tailscale network may need a certificate.
func (e *Engine) OnPrivateDomains(fn func()) {
	routesMu.Lock()
	defer routesMu.Unlock()
	e.main.tailnet.certSoon = fn
}

// PrivateWithoutCert are the private domains that have no certificate.
func (e *Engine) PrivateWithoutCert(ctx context.Context) ([]string, error) {
	e = e.main
	if e.tailnet.net == nil || !e.tailnet.net.Enabled() {
		return nil, nil
	}
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil {
		return nil, err
	}
	certs := e.allCerts(ctx, e.PlatformDomain(ctx))
	var out []string
	for _, h := range e.privateHosts(svcs) {
		if certFor(certs, h) == nil {
			out = append(out, h)
		}
	}
	return out, nil
}

func certFor(certs []proxy.PEMCert, host string) *proxy.PEMCert {
	for i := range certs {
		if certs[i].Covers(host) {
			return &certs[i]
		}
	}
	return nil
}

// syncPrivateDomains tells this server's device which domains it answers
// for, and what they lead to.
func (e *Engine) syncPrivateDomains(ctx context.Context, svcs []store.Service) {
	devices := map[string]*tailnet.DeviceDomain{}
	for _, d := range e.tailnet.net.DeviceDomains() {
		devices[d.Host] = &d
	}
	hosts := e.privateHosts(svcs)
	services := map[string]bool{}
	for _, s := range svcs {
		for _, d := range s.Spec.TailscaleDomains() {
			services[d.Host] = true
		}
	}
	certs := e.allCerts(ctx, e.PlatformDomain(ctx))
	list := make([]tailnet.Domain, 0, len(hosts))
	missing := false
	for _, h := range hosts {
		d := tailnet.Domain{Host: h}
		if !services[h] {
			d.Device = devices[h]
		}
		if c := certFor(certs, h); c == nil {
			missing = true
		} else if pair, err := tls.X509KeyPair([]byte(c.Cert), []byte(c.Key)); err != nil {
			e.log.Warn("tailscale: a domain's certificate", "host", h, "err", err)
		} else {
			d.Cert = &pair
		}
		list = append(list, d)
	}
	e.tailnet.net.SetDomains(list)
	if missing && e.tailnet.certSoon != nil && e.tailnet.net.Enabled() {
		e.tailnet.certSoon()
	}
}

// tailnetAddress is where the DNS of private domains points.
func (e *Engine) tailnetAddress() dns.Address {
	if e.main.tailnet.net == nil {
		return dns.Address{}
	}
	ip, err := netip.ParseAddr(e.main.tailnet.net.Address())
	switch {
	case err != nil:
		return dns.Address{}
	case ip.Is4():
		return dns.Address{IPv4: ip.String()}
	}
	return dns.Address{IPv6: ip.String()}
}

// PrivateDomain is how one of them is doing.
type PrivateDomain struct {
	Host      string `json:"host"`
	ServiceID string `json:"serviceId,omitempty"` // empty: it leads to a device
	URL       string `json:"url"`
	HTTPS     bool   `json:"https"` // it has a certificate
	// NotAfter is when the certificate ends.
	NotAfter time.Time `json:"notAfter,omitzero"`
	// CertState is issuing, error, or no_zone (Boatyard can't write the
	// domain's DNS), while there is no certificate.
	CertState string `json:"certState,omitempty"`
	CertError string `json:"certError,omitempty"`
	// DNS is the state of its record, see dns.HostStatus.
	DNS        string `json:"dns,omitempty"`
	DNSMessage string `json:"dnsMessage,omitempty"`
}

// PrivateDomains lists every deployed domain that only opens on the
// Tailscale network.
func (e *Engine) PrivateDomains(ctx context.Context) ([]PrivateDomain, error) {
	e = e.main
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil {
		return nil, err
	}
	hosts := e.privateHosts(svcs)
	if len(hosts) == 0 {
		return nil, nil
	}
	owner := map[string]string{}
	for _, s := range svcs {
		for _, d := range s.Spec.TailscaleDomains() {
			if owner[d.Host] == "" {
				owner[d.Host] = s.ID
			}
		}
	}
	certs := e.allCerts(ctx, e.PlatformDomain(ctx))
	own, err := e.HostCerts(ctx)
	if err != nil {
		return nil, err
	}
	records := map[string]dns.HostStatus{}
	if e.cfg.DNS != nil {
		for _, h := range e.cfg.DNS.Status() {
			records[h.Host] = h
		}
	}
	out := make([]PrivateDomain, 0, len(hosts))
	for _, h := range hosts {
		d := PrivateDomain{Host: h, ServiceID: owner[h], URL: "http://" + h}
		if r, ok := records[h]; ok && r.Private {
			d.DNS, d.DNSMessage = r.State, r.Message
		}
		st := own[h].Status
		if c := certFor(certs, h); c != nil {
			d.HTTPS, d.URL, d.NotAfter = true, "https://"+h, c.NotAfter
		} else if st.State == "issuing" {
			d.CertState = st.State
		} else if e.cfg.DNS == nil || !e.cfg.DNS.Covered(ctx, h) {
			d.CertState = "no_zone"
		}
		if st.State == "error" && d.CertState == "" {
			d.CertError = st.Message // a renewal that failed, too
			if !d.HTTPS {
				d.CertState = st.State
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// privateDomainURL is where a private domain answers. It is https as soon
// as Boatyard can get its certificate, which comes a moment after a deploy.
func (e *Engine) privateDomainURL(ctx context.Context, host string) string {
	e = e.main
	if certFor(e.allCerts(ctx, e.PlatformDomain(ctx)), host) != nil || e.cfg.DNS != nil && e.cfg.DNS.Covers(ctx, host) {
		return "https://" + host
	}
	return "http://" + host
}
