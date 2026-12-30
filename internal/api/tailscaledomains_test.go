package api

import (
	"slices"
	"strings"
	"testing"

	"boatyard/internal/spec"
	"boatyard/internal/store"
)

func TestTailscaleDomains(t *testing.T) {
	f := fullServer(t)
	withTailscale(t, f)
	ctx := t.Context()
	f.want(200, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "apps.example.com"}, nil)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	closed := func(host string, paths ...string) map[string]any {
		return map[string]any{"domains": []any{map[string]any{"host": host, "port": 80, "paths": paths}}}
	}
	app := func(host string) map[string]any {
		return map[string]any{"kind": "app", "image": "nginx", "domains": []any{map[string]any{"host": host, "port": 80}}}
	}
	site := createService(t, f, "wiki", map[string]any{"kind": "static", "git": map[string]any{"repo": "https://example.com/x.git"}, "tailscale": closed("wiki.example.com")})
	if err := f.st.MarkDeployed(ctx, site.ID, 1, "site:1"); err != nil {
		t.Fatal(err)
	}
	shop := createService(t, f, "shop", app("shop.example.com"))

	// Nothing public: no route, and no generated address for the site either.
	routes, err := f.eng.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.ServiceID == site.ID {
			t.Errorf("public route %+v", r)
		}
	}
	var v ServiceView
	f.want(200, "GET", "/api/v1/services/"+site.ID, nil, &v)
	if len(v.URLs) != 0 {
		t.Errorf("urls %v", v.URLs)
	}

	// A name is public, or private, or the panel's, or a device's.
	clash := func(name string, sp *spec.Service, want string) {
		t.Helper()
		sp.Normalize(name)
		if err := f.s.domainClash(ctx, "", sp); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	public := func(host, path string) *spec.Service {
		return &spec.Service{Kind: spec.KindApp, Image: "nginx", Domains: []spec.Domain{{Host: host, Port: 80, Paths: []string{path}}}}
	}
	private := func(host, path string) *spec.Service {
		return &spec.Service{Kind: spec.KindApp, Image: "nginx", Tailscale: &spec.Tailscale{Domains: []spec.PrivateDomain{{Host: host, Port: 80, Paths: []string{path}}}}}
	}
	clash("public", public("wiki.example.com", "/other"), "opens on Tailscale only")
	clash("private", private("shop.example.com", "/other"), "is a public domain of")
	clash("twice", private("wiki.example.com", "/"), "already routed")
	if err := f.s.domainClash(ctx, "", private("wiki.example.com", "/api")); err != nil {
		t.Errorf("another path: %v", err)
	}
	const at = "/api/v1/system/tailscale"
	device := func(host, device string) map[string]any {
		return map[string]any{"domains": []any{map[string]any{"host": host, "device": device, "port": 5000}}}
	}
	f.want(409, "PUT", at, device("wiki.example.com", "nas"), nil)
	f.want(409, "PUT", at, device("shop.example.com", "nas"), nil)
	f.want(400, "PUT", at, device("nas", "nas"), nil)
	f.want(400, "PUT", at, device("nas.example.com", "100.64.9.9"), nil)
	var ts tailscaleView
	f.want(200, "PUT", at, device("https://NAS.example.com/", "nas"), &ts)
	if len(ts.Domains) != 2 || ts.Domains[0].Host != "nas.example.com" || ts.Domains[0].Device != "nas" || ts.Domains[0].Port != 5000 || ts.Domains[1].Service != "acme.production.wiki" {
		t.Errorf("domains %+v", ts.Domains)
	}
	if !slices.ContainsFunc(ts.Reach, func(r tailscaleReach) bool { return r.Device == "nas" && r.Port == 5000 }) {
		t.Errorf("the access rules leave the device out: %+v", ts.Reach)
	}
	f.want(200, "PUT", at, map[string]any{"hostname": "box"}, &ts) // the domains stay
	if len(ts.Domains) != 2 {
		t.Errorf("domains %+v", ts.Domains)
	}
	clash("device", public("nas.example.com", "/"), "another Tailscale device")
	clash("device, private", private("nas.example.com", "/"), "another Tailscale device")
	f.want(409, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "nas.example.com"}, nil)
	f.want(409, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "wiki.example.com"}, nil)

	// Made private, and back to the revision when it was public: it stays so.
	sp := app("shop.example.com")
	delete(sp, "domains")
	sp["tailscale"] = closed("shop.example.com")
	f.want(200, "PUT", "/api/v1/services/"+shop.ID+"/spec", map[string]any{"spec": sp, "revision": 1}, nil)
	old, err := f.st.Spec(ctx, shop.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := f.st.Service(ctx, shop.ID)
	old.KeepAccess(now.Spec)
	if len(old.Domains) != 0 || len(old.TailscaleDomains()) != 1 {
		t.Errorf("rolled back to %+v", old)
	}

	// An older Boatyard would open the site at its generated address.
	lost, err := f.s.lostSettings(ctx, "2.5.0")
	if err != nil || !strings.Contains(strings.Join(lost, "\n"), "Open to everyone at their generated address, instead of on Tailscale only: acme.production.wiki") ||
		!strings.Contains(strings.Join(lost, "\n"), "nas.example.com") {
		t.Errorf("lost: %q %v", lost, err)
	}
	if lost, _ := f.s.lostSettings(ctx, "2.6.0"); lost != nil {
		t.Errorf("2.6.0 loses %q", lost)
	}

	// Copies and previews get none of it.
	if c := previewSpec(store.Service{Spec: now.Spec}, nil, nil, nil, false, nil); c.Tailscale != nil {
		t.Errorf("a copy has %+v", c.Tailscale)
	}
}

// Whoever pushes boatyard.json can't open to everyone what its owner put on
// Tailscale only.
func TestFileCantOpenAPrivateDomain(t *testing.T) {
	f := fullServer(t)
	withTailscale(t, f)
	f.want(201, "POST", "/api/v1/projects", obj{"name": "acme"}, nil)
	createService(t, f, "wiki", obj{"kind": "app", "image": "nginx", "tailscale": obj{"domains": domain("wiki.acme.dev")}})
	for _, name := range []string{"wiki", "other"} {
		if raw := f.apply(422, obj{name: obj{"image": "nginx", "domains": domain("wiki.acme.dev")}}); !strings.Contains(raw, "wiki.acme.dev") {
			t.Errorf("%s: %s", name, raw)
		}
	}
	f.apply(200, obj{"wiki": obj{"image": "nginx:alpine"}})
	v, err := f.s.loadService(t.Context(), "acme.production.wiki")
	if err != nil || len(v.Spec.TailscaleDomains()) != 1 {
		t.Errorf("after an apply: %+v %v", v.Spec, err)
	}
}
