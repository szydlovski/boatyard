package tailnet

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func tailscaleAPI(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	was, wait := apiURL, apiWait
	apiURL = srv.URL
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close(); apiURL, apiWait = was, wait })
}

// With an OAuth client secret Boatyard makes the device's key itself.
func TestOAuthKey(t *testing.T) {
	c := network(t)
	c.RequireAuthKey = "tskey-auth-made"
	refuse := true
	tailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/oauth/token":
			if r.FormValue("client_secret") != "tskey-client-x" || r.FormValue("grant_type") != "client_credentials" || refuse {
				refuse = false
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"message":"API token invalid"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"t1","token_type":"Bearer","expires_in":3600}`))
		case "/api/v2/tailnet/-/keys":
			var b struct {
				Capabilities struct {
					Devices struct {
						Create struct {
							Ephemeral, Preauthorized bool
							Tags                     []string
						}
					}
				}
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			d := b.Capabilities.Devices.Create
			if r.Header.Get("Authorization") != "Bearer t1" || d.Ephemeral || !d.Preauthorized || len(d.Tags) != 1 || d.Tags[0] != "tag:boatyard" {
				t.Errorf("asked for %+v", d)
			}
			_, _ = w.Write([]byte(`{"id":"k","key":"tskey-auth-made"}`))
		default:
			w.WriteHeader(404)
		}
	})
	m, _, _ := manager(t)
	m.Start()
	cfg := on()
	cfg.Key = "tskey-client-x"
	if err := m.Save(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	until(t, "refusal", func() bool {
		s := m.Status().Main
		return s.State == StateError && strings.Contains(s.Error, "doesn't accept the OAuth client secret")
	})
	running(t, m)
}

// Tailscale's API takes requests and never answers: whatever changes the
// devices, such as a deploy, doesn't wait for it.
func TestAPIHangs(t *testing.T) {
	network(t)
	asked := make(chan struct{}, 100)
	tailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // or the server doesn't notice who goes away
		asked <- struct{}{}
		<-r.Context().Done()
	})
	m, _, _ := manager(t)
	m.Start()
	cfg := on()
	cfg.Key = "tskey-client-x"
	quick := func(what string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); fn() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s hangs", what)
		}
	}
	save := func() {
		if err := m.Save(t.Context(), cfg); err != nil {
			t.Error(err)
		}
	}
	quick("switching it on", save)
	<-asked
	cfg.Hostname = "other"
	quick("another name", save)
	<-asked
	svc := []Service{{ID: "svc_1", Name: "one"}}
	quick("a service", func() { m.SetServices(svc, map[string]bool{"svc_1": true}) })
	<-asked
	svc[0].Name = "two"
	quick("a renamed service", func() { m.SetServices(svc, map[string]bool{"svc_1": true}) })
	quick("a deleted service", func() { m.SetServices(nil, map[string]bool{}) })
	cfg.Enabled = false
	quick("switching it off", save)
	apiWait = 200 * time.Millisecond
	cfg.Enabled = true
	quick("switching it on again", save)
	until(t, "error", func() bool { return strings.Contains(m.Status().Main.Error, "doesn't answer") })
	quick("ending", m.Close)
}
