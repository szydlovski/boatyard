package proxy

import (
	"path/filepath"
	"sort"
)

// Private services answer on the owner's Tailscale network only. passifyd is
// the device there; it hands requests to the proxy through a socket next to
// the admin one, which nothing else can reach, and names the service in a
// header. The proxy's public ports know nothing of these routes, so no
// request from outside gets to one, whatever host or header it claims.

const (
	PrivateServiceHeader = "X-Passify-Service"
	PrivateClientHeader  = "X-Passify-Client"
	PrivateProtoHeader   = "X-Passify-Proto"

	privateSocketName = "private.sock"
)

// PrivateSocketPath is the socket inside dir, see AdminSocketPath.
func PrivateSocketPath(dir string) string { return filepath.Join(dir, privateSocketName) }

// SetPrivate replaces the private routes. Only what they lead to counts:
// ServiceID, Upstream, UpstreamHost, Static and Stopped.
func (c *Caddy) SetPrivate(routes []Route) {
	rs := append([]Route(nil), routes...)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].ServiceID < rs[j].ServiceID })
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
		out = append(out, map[string]any{
			"match":    []any{map[string]any{"header": map[string]any{PrivateServiceHeader: []string{r.ServiceID}}}},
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
