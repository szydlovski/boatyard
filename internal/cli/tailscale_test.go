package cli

import (
	"strings"
	"testing"
)

func TestTailscale(t *testing.T) {
	f := newFakeAPI(t)
	const path = "/system/tailscale"
	f.on("GET "+path, `{"enabled":false,"device":{"state":"off"}}`)
	contains(t, "off", mustCLI(t, "tailscale"), "boatyard tailscale on")

	f.on("PUT "+path, `{"enabled":true,"device":{"state":"starting"}}`)
	f.on("GET "+path, `{"enabled":true,"device":{"state":"login","loginUrl":"https://login.example.com/a/1"}}`)
	contains(t, "on", mustCLI(t, "tailscale", "on", "--name", "box"), "sign it in at https://login.example.com/a/1")
	if b := f.bodies["PUT "+path]; !strings.Contains(b, `"hostname":"box"`) || !strings.Contains(b, `"enabled":true`) {
		t.Errorf("on sent %s", b)
	}

	const up = `{"enabled":true,"panel":true,"panelUrl":"https://box.tail-test.ts.net","device":{"state":"running","name":"box.tail-test.ts.net"},
		"services":[{"state":"running","name":"wiki.tail-test.ts.net","service":"acme.production.wiki"}],
		"devices":[{"name":"nas","os":"linux","online":true}],
		"reach":[{"from":"backups to NAS","device":"nas","port":22,"known":true},{"from":"acme.production.api","device":"old","port":80}],"policy":"{ grants }"}`
	f.on("GET "+path, up)
	contains(t, "status", mustCLI(t, "tailscale"), "connected as box.tail-test.ts.net", "Panel: https://box", "acme.production.wiki: connected as wiki",
		"nas", "online", "backups to NAS → nas:22\n", "old:80 (not on the network)")
	contains(t, "policy", mustCLI(t, "tailscale", "policy"), "{ grants }")

	f.on("PUT "+path, up)
	if _, _, err := cli("tailscale", "key"); err == nil {
		t.Error("an empty key was sent")
	}
	mustCLI(t, "tailscale", "key", "--remove")
	if b := f.bodies["PUT "+path]; !strings.Contains(b, `"key":""`) {
		t.Errorf("remove sent %s", b)
	}
	if _, _, err := cli("tailscale", "leave"); err == nil || f.saw("DELETE "+path+"?") {
		t.Error("left without --yes")
	}
}

func TestTailscaleDomains(t *testing.T) {
	f := newFakeAPI(t)
	const svc, put = "/services/acme.production.wiki", "PUT /services/acme.production.wiki/spec"
	f.on("GET "+svc, `{"revision":3,"spec":{"kind":"app","domains":[{"host":"wiki.example.com","port":8080,"access":"password"},{"host":"www.example.com","port":80}],"tailscale":{"reach":["nas:22"]}}}`)
	f.on(put, `{}`)
	mustCLI(t, "domains", "add", "acme.production.wiki", "wiki.example.com", "--tailscale")
	b := f.bodies[put]
	for _, want := range []string{`"domains":[{"host":"www.example.com","port":80}]`, `"tailscale":{"domains":[{"host":"wiki.example.com","port":8080}],"reach":["nas:22"]}`} {
		if !strings.Contains(b, want) {
			t.Errorf("sent %s, want %s", b, want)
		}
	}
	f.on("GET "+svc, `{"revision":4,"privateUrl":"https://wiki.example.com","privateDomains":[{"host":"wiki.example.com","certState":"issuing","dns":"ok"}],"spec":{"kind":"app","tailscale":{"domains":[{"host":"wiki.example.com","port":8080}]}}}`)
	contains(t, "list", mustCLI(t, "domains", "acme.production.wiki"), "Tailscale only", "https://wiki.example.com (Tailscale only)", "certificate is on the way")
	if _, _, err := cli("domains", "add", "acme.production.wiki", "wiki.example.com"); err == nil || !strings.Contains(err.Error(), "Tailscale only") {
		t.Errorf("made public by the way: %v", err)
	}
	if _, _, err := cli("domains", "set", "acme.production.wiki", "wiki.example.com", "--access", "password"); err == nil {
		t.Error("an option that does nothing there was taken")
	}
	mustCLI(t, "domains", "remove", "acme.production.wiki", "wiki.example.com")
	if b := f.bodies[put]; strings.Contains(b, "wiki.example.com") {
		t.Errorf("removed: %s", b)
	}

	const path = "/system/tailscale"
	f.on("GET "+path, `{"enabled":true,"device":{"state":"running","name":"box"},"domains":[{"host":"cam.example.com","url":"https://cam.example.com","device":"cam","port":80},{"host":"wiki.example.com","url":"https://wiki.example.com","service":"acme.production.wiki"}]}`)
	f.on("PUT "+path, `{"enabled":true,"device":{"state":"running","name":"box"}}`)
	contains(t, "status", mustCLI(t, "tailscale"), "https://cam.example.com → cam:80", "https://wiki.example.com → acme.production.wiki")
	mustCLI(t, "tailscale", "domain", "add", "nas.example.com", "nas:5001", "--https")
	if b := f.bodies["PUT "+path]; !strings.Contains(b, `"host":"cam.example.com"`) || !strings.Contains(b, `"device":"nas","host":"nas.example.com","https":true,"port":5001`) || strings.Contains(b, "wiki") {
		t.Errorf("sent %s", b)
	}
	if _, _, err := cli("tailscale", "domain", "remove", "wiki.example.com"); err == nil || !strings.Contains(err.Error(), "boatyard domains") {
		t.Errorf("a service's domain: %v", err)
	}
	mustCLI(t, "tailscale", "domain", "remove", "cam.example.com")
	if b := f.bodies["PUT "+path]; !strings.Contains(b, `"domains":[]`) {
		t.Errorf("sent %s", b)
	}
}
