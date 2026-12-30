package engine

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

// fakeContainerAPI serves /containers/json for a fixed set of containers,
// honouring the "label" filter the way Docker does.
func fakeContainerAPI(t *testing.T, containers []string) *client.Client {
	t.Helper()
	// each entry: "label=value;label=value|ip"
	type ctr struct {
		labels map[string]string
		ip     string
	}
	var all []ctr
	for _, c := range containers {
		spec, ip, _ := strings.Cut(c, "|")
		lb := map[string]string{}
		for _, p := range strings.Split(spec, ";") {
			k, v, _ := strings.Cut(p, "=")
			lb[k] = v
		}
		all = append(all, ctr{lb, ip})
	}
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/containers/json") {
			http.NotFound(w, r)
			return
		}
		// The label the caller filtered on, e.g. {"label":["dev.boatyard.oneoff"]}.
		want := ""
		if f := r.URL.Query().Get("filters"); f != "" {
			if dec, err := url.QueryUnescape(f); err == nil {
				f = dec
			}
			switch {
			case strings.Contains(f, LabelOneOff):
				want = LabelOneOff
			case strings.Contains(f, LabelService):
				want = LabelService
			}
		}
		var b strings.Builder
		b.WriteString("[")
		first := true
		for _, c := range all {
			if want != "" {
				if _, ok := c.labels[want]; !ok {
					continue
				}
			}
			if !first {
				b.WriteString(",")
			}
			first = false
			b.WriteString(`{"Id":"x","Labels":{`)
			fl := true
			for k, v := range c.labels {
				if !fl {
					b.WriteString(",")
				}
				fl = false
				b.WriteString(`"` + k + `":"` + v + `"`)
			}
			b.WriteString(`},"NetworkSettings":{"Networks":{"edge":{"IPAddress":"` + c.ip + `"}}}}`)
		}
		b.WriteString("]")
		_, _ = io.WriteString(w, b.String())
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	dc, err := client.New(client.WithHost("unix://"+sock), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return dc
}

// TestCallerIgnoresForgedOneOffLabel checks that a container's own pinned
// service label (dev.boatyard.service) decides who it is, and an image- or
// compose-supplied dev.boatyard.oneoff label on the same container cannot
// make it pass for another service. A genuine one-off (oneoff label, no
// service label) still resolves. Regression for the Tailscale device-reach
// finding.
func TestCallerIgnoresForgedOneOffLabel(t *testing.T) {
	e, _ := testEngine(t, Config{})
	e.docker = fakeContainerAPI(t, []string{
		// attacker app: Boatyard pinned service=svc_attacker; the image also
		// carries a forged oneoff=svc_victim.
		LabelService + "=svc_attacker;" + LabelOneOff + "=svc_victim|172.18.0.5",
		// the real victim service, which was granted device reach.
		LabelService + "=svc_victim|172.18.0.9",
		// a genuine one-off (cron/pre-deploy): oneoff only, no service.
		LabelOneOff + "=svc_cron|172.18.0.6",
	})
	ctx := context.Background()

	if got := e.caller(ctx, netip.MustParseAddr("172.18.0.5")); got != "svc_attacker" {
		t.Fatalf("attacker container resolved as %q; the forged oneoff label must not win (want svc_attacker)", got)
	}
	if got := e.caller(ctx, netip.MustParseAddr("172.18.0.9")); got != "svc_victim" {
		t.Fatalf("victim service resolved as %q, want svc_victim", got)
	}
	if got := e.caller(ctx, netip.MustParseAddr("172.18.0.6")); got != "svc_cron" {
		t.Fatalf("genuine one-off resolved as %q, want svc_cron (fix must not break real one-offs)", got)
	}
}
