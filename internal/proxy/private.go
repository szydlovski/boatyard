package proxy

import (
	"path/filepath"
	"sort"
)

// Private services answer on the owner's Tailscale network only. boatyard-server is
// the device there; it hands requests to the proxy through a socket next to
// the admin one, which nothing else can reach, and names the service in a
// header, or the domain, for one that only opens there. The proxy's public ports know nothing of these routes, so no
// request from outside gets to one, whatever host or header it claims.

const (
	PrivateServiceHeader = "X-Boatyard-Service"
	PrivateClientHeader  = "X-Boatyard-Client"
	PrivateProtoHeader   = "X-Boatyard-Proto"

	privateSocketName = "private.sock"
)

// PrivateSocketPath is the socket inside dir, see AdminSocketPath.
func PrivateSocketPath(dir string) string { return filepath.Join(dir, privateSocketName) }

// PrivateDomainKey is what boatyard-server puts in PrivateServiceHeader for a
// request to one of the owner's domains. No service id looks like it.
func PrivateDomainKey(host string) string { return "domain:" + host }

// SetPrivate replaces the private routes: with a Host (and Paths) one of a
// domain, without one of the service's own device. Besides those only what
// they lead to counts: ServiceID, Upstream, UpstreamHost, Static and Stopped.
func (c *Caddy) SetPrivate(routes []Route) {
	rs := onePathEach(routes)
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Host != rs[j].Host {
			return rs[i].Host < rs[j].Host
		}
		if a, b := specificity(rs[i]), specificity(rs[j]); a != b {
			return a > b
		}
		return rs[i].ServiceID < rs[j].ServiceID
	})
	c.mu.Lock()
	c.private = rs
	c.mu.Unlock()
}

// privateServer is the proxy's server for them, nil without any. It needs
// the socket's directory, so there is none while the admin API is on TCP.
func (c *Caddy) privateServer() map[string]any {
	c.mu.Lock()
	rs := c.private
	c.mu.Unlock()
	if len(rs) == 0 || !c.UsesSocket() {
		return nil
	}
	var out []any
	for _, r := range rs {
		handler := toUpstream(r.Upstream)
		set := map[string]any{
			"X-Forwarded-For":   []string{"{http.request.header." + PrivateClientHeader + "}"},
			"X-Forwarded-Proto": []string{"{http.request.header." + PrivateProtoHeader + "}"},
			"X-Forwarded-Host":  []string{"{http.request.host}"},
		}
		if r.UpstreamHost != "" {
			set["Host"] = []string{r.UpstreamHost}
		}
		handler["headers"] = map[string]any{"request": map[string]any{"set": set,
			"delete": []string{PrivateServiceHeader, PrivateClientHeader, PrivateProtoHeader}}}
		switch {
		case r.Stopped:
			handler = staticResponse(503, "This service is stopped.\n")
		case r.Static != nil:
			handler = r.Static.handler()
		}
		key := r.ServiceID
		if r.Host != "" {
			key = PrivateDomainKey(r.Host)
		}
		m := map[string]any{"header": map[string]any{PrivateServiceHeader: []string{key}}}
		if ps := pathMatchers(r.Paths); r.Host != "" && len(ps) > 0 {
			m["path"] = ps
		}
		out = append(out, map[string]any{
			"match":    []any{m},
			"handle":   []any{handler},
			"terminal": true,
		})
	}
	return map[string]any{
		"listen":          []string{"unix/" + AdminSocketMount + "/" + privateSocketName + "|0666"},
		"automatic_https": map[string]any{"disable": true},
		"routes":          append(out, staticResponseRoute(404, "This service isn't running here.\n")),
	}
}

func staticResponseRoute(code int, body string) map[string]any {
	return map[string]any{"handle": []any{staticResponse(code, body)}}
}
