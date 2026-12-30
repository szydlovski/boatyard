package dns

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"boatyard/internal/oldname"
)

// After a server moved to its new name, its records are still its own and the
// tunnel leads to the proxy under its new name. Nobody else's records change,
// and a failure is tried again before any record is touched.
func TestAdoptOldName(t *testing.T) {
	m, cf := newManager(t)
	ctx := context.Background()
	calls := map[string]string{}
	refuse := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/accounts/") {
			cf.ServeHTTP(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if refuse {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":1,"message":"later"}]}`)
			return
		}
		calls[r.Method+" "+r.URL.Path] = string(b)
		_, _ = io.WriteString(w, `{"success":true,"result":{}}`)
	}))
	defer srv.Close()
	m.cfBase = srv.URL
	c, err := m.AddConnection(ctx, "cloudflare", "cf", "cf-token")
	if err != nil {
		t.Fatal(err)
	}
	tag, err := m.Tag(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(tag, "boatyard:", "passify:", 1)
	cname := func(id, name, comment string) Record {
		return Record{ID: id, Type: "CNAME", Name: name, Content: "tun1.cfargotunnel.com", Proxied: true, Comment: comment}
	}
	cf.records["z1"] = append(cf.records["z1"],
		cname("r1", "app.acme.dev", old+" s1 · managed by Passify (tunnel)"),
		cname("r2", "gone.acme.dev", old+" s9 · managed by Passify (tunnel)"),
		cname("r3", "theirs.acme.dev", "passify:another1 s1 · managed by Passify (tunnel)"))
	if err := m.putJSON(ctx, keyTunnel, Tunnel{ConnectionID: c.ID, AccountID: "a1", ID: "tun1", Name: "passify-box", Origin: "http://boatyard-caddy:8081"}); err != nil {
		t.Fatal(err)
	}
	if err := m.putJSON(ctx, oldname.DNSKey, true); err != nil {
		t.Fatal(err)
	}
	wants := []Want{{Host: "app.acme.dev", ServiceID: "s1", Proxied: true}}

	if _, err := m.Sync(ctx, wants, true); err == nil {
		t.Fatal("the tunnel couldn't be changed, and nothing said so")
	}
	if r := cf.find("z1", "app.acme.dev", "CNAME"); len(r) != 1 || !strings.HasPrefix(r[0].Comment, old) {
		t.Fatalf("a record changed before the tunnel: %+v", r)
	}

	refuse = false
	if _, err := m.Sync(ctx, wants, true); err != nil {
		t.Fatal(err)
	}
	if b := calls["PUT /accounts/a1/cfd_tunnel/tun1/configurations"]; !strings.Contains(b, `"http://boatyard-caddy:8081"`) {
		t.Errorf("the tunnel's origin: %q", b)
	}
	if b := calls["PATCH /accounts/a1/cfd_tunnel/tun1"]; !strings.Contains(b, `"boatyard-box"`) {
		t.Errorf("the tunnel's name: %q", b)
	}
	if r := cf.find("z1", "app.acme.dev", "CNAME"); len(r) != 1 || r[0].ID != "r1" || !strings.HasPrefix(r[0].Comment, tag) || strings.Contains(r[0].Comment, "Passify") {
		t.Errorf("its own record: %+v", r)
	}
	if r := cf.find("z1", "gone.acme.dev", "CNAME"); len(r) != 0 {
		t.Errorf("a record nothing wants stayed: %+v", r)
	}
	if r := cf.find("z1", "theirs.acme.dev", "CNAME"); len(r) != 1 || !strings.HasPrefix(r[0].Comment, "passify:another1") {
		t.Errorf("another server's record: %+v", r)
	}
	var tun Tunnel
	if err := m.getJSON(ctx, keyTunnel, &tun); err != nil || tun.Name != "boatyard-box" {
		t.Errorf("tunnel %+v, %v", tun, err)
	}
	// Once is enough.
	clear(calls)
	if _, err := m.Sync(ctx, wants, true); err != nil || len(calls) != 0 {
		t.Errorf("again: %v, %v", calls, err)
	}
}
