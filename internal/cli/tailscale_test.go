package cli

import (
	"strings"
	"testing"
)

func TestTailscale(t *testing.T) {
	f := newFakeAPI(t)
	const path = "/system/tailscale"
	f.on("GET "+path, `{"enabled":false,"device":{"state":"off"}}`)
	contains(t, "off", mustCLI(t, "tailscale"), "passify tailscale on")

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
