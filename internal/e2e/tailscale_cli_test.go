package e2e

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
)

// standInTailscale is a Tailscale network on this machine, which a Boatyard
// started after it joins instead of the real one.
func standInTailscale(t *testing.T) *testcontrol.Server {
	t.Helper()
	netns.SetEnabled(false)
	quiet := func(string, ...any) {}
	c := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, quiet, "127.0.0.1"), MagicDNSDomain: "tail-test.ts.net",
		DNSConfig: &tailcfg.DNSConfig{Proxied: true}, Logf: quiet, RequireAuth: true}
	c.HTTPTestServer = httptest.NewUnstartedServer(c)
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	t.Setenv("BOATYARD_TAILSCALE_CONTROL", c.HTTPTestServer.URL)
	t.Setenv("TS_DEBUG_ACME_DIRECTORY_URL", "http://127.0.0.1:1/") // no certificates
	return c
}

// boatyard tailscale: joining with a sign-in link, and leaving.
func testTailscaleCLI(c *cliRun, net *testcontrol.Server) {
	c.t.Helper()
	c.ok(words("tailscale"), "Not on a Tailscale network")
	c.ok(words("tailscale policy"), "tag:boatyard")
	c.no(words("tailscale key"), "no key given")
	c.no([]string{"tailscale", "on", "--name", "not a name"}, "")
	out := c.ok(words("tailscale on --name e2e-box"), "sign it in at")
	link := regexp.MustCompile(`https?://\S+/auth/\S+`).FindString(out)
	if !net.CompleteAuth(link) {
		c.t.Fatalf("no sign-in link in:\n%s", out)
	}
	for range 120 {
		if out, _ = c.run("", "tailscale"); strings.Contains(out, "connected as e2e-box.tail-test.ts.net") {
			break
		}
		sleepQuarter()
	}
	if !strings.Contains(out, "connected as") {
		c.t.Errorf("not connected:\n%s", out)
	}
	c.ok(words("tailscale panel on"), "e2e-box.tail-test.ts.net")
	c.ok(words("tailscale off"), "Not on a Tailscale network")
	c.no(words("tailscale leave"), "--yes")
	c.ok(words("tailscale leave --yes"), "Not on a Tailscale network")
}
