package cli

import (
	"strings"
	"testing"
)

func TestBridge(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /system/bridge", `{"connected":false,"alerts":false}`)
	contains(t, "not connected", mustCLI(t, "bridge"), "boatyard bridge join <code>")

	f.on("POST /system/bridge", `{"url":"https://bridge.example.com"}`)
	out, _, err := cli("bridge", "join", "pfb_x")
	if err == nil || !strings.Contains(out, "https://bridge.example.com") || !strings.Contains(out, "Never variables") || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("join without --yes: %v %q", err, out)
	}
	if b := f.bodies["POST /system/bridge"]; !strings.Contains(b, `"check":true`) {
		t.Errorf("it joined already: %s", b)
	}
	f.on("POST /system/bridge", `{"connected":true,"url":"https://bridge.example.com","alerts":false}`)
	contains(t, "joined", mustCLI(t, "bridge", "join", "pfb_x", "--yes"), "Connected to bridge.example.com", "first report")
	f.on("PUT /system/bridge", `{"connected":true,"url":"https://bridge.example.com","alerts":true}`)
	contains(t, "switch", mustCLI(t, "bridge", "alerts", "on"), "through Bridge")
	if _, _, err := cli("bridge", "leave"); err == nil || f.saw("DELETE /system/bridge?") {
		t.Error("left without --yes")
	}
}
