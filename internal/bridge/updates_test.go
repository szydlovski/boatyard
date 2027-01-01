package bridge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"boatyard/internal/bridge/self"
)

// releases is a GitHub with one repository, me/fork.
type releases map[string]string // version → binary; "" is a tag without a release

func (rs releases) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const api, web = "/repos/me/fork", "/me/fork/releases/download/bridge-v"
	switch p := r.URL.Path; {
	case p == api+"/git/matching-refs/tags/bridge-v":
		refs := []map[string]string{}
		for v := range rs {
			refs = append(refs, map[string]string{"ref": "refs/tags/bridge-v" + v})
		}
		writeJSON(w, 200, refs)
	case strings.HasPrefix(p, api+"/releases/tags/bridge-v"):
		v := strings.TrimPrefix(p, api+"/releases/tags/bridge-v")
		if rs[v] == "" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"body": "Notes of " + v, "assets": []map[string]string{{"name": asset}, {"name": asset + ".sha256"}}})
	case strings.HasPrefix(p, web):
		v, file, _ := strings.Cut(strings.TrimPrefix(p, web), "/")
		if file == asset+".sha256" {
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256([]byte(rs[v])), asset)
			return
		}
		_, _ = io.WriteString(w, rs[v])
	default:
		http.NotFound(w, r)
	}
}

func TestUpdates(t *testing.T) {
	says := func(v string) string { return "#!/bin/sh\necho " + v + "\n" }
	gh := httptest.NewServer(releases{"0.1.0": says("0.1.0"), "0.2.0": says("0.2.0"), "0.10.0": says("0.10.0"), "0.11.0": "", "0.12.0-try.1": says("x")})
	defer gh.Close()
	x := newBench(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("BRIDGE_STARTED_BY", "")
	me, err := self.Start(x.dir, "0.1.0", log)
	if err != nil {
		t.Fatal(err)
	}
	restarted := make(chan bool, 1)
	u, err := NewUpdates(x.b, me, "0.1.0", "me/fork", gh.URL, func() { restarted <- true })
	if err != nil {
		t.Fatal(err)
	}
	x.h = NewServer(x.b, Options{Token: "secret-token", Version: "0.1.0", Updates: u}).Handler()

	var in UpdateInfo
	x.admin("GET", "/api/v1/system/update", nil, &in)
	if in.Latest != "0.10.0" || len(in.Versions) != 2 || in.Versions[1].Notes != "Notes of 0.2.0" || in.Cannot != "" || in.Error != "" {
		t.Fatalf("on offer: %+v", in)
	}
	for _, v := range []string{"0.2.0", "0.11.0", ""} {
		if c := x.call("POST", "/api/v1/system/update", "secret-token", map[string]string{"version": v}, nil); c != 409 {
			t.Errorf("%q, which isn't on offer: HTTP %d", v, c)
		}
	}
	if c := x.call("POST", "/api/v1/system/update", "", map[string]string{"version": "0.10.0"}, nil); c != 401 {
		t.Errorf("without signing in: HTTP %d", c)
	}
	x.admin("POST", "/api/v1/system/update", map[string]string{"version": "0.10.0"}, nil)
	select {
	case <-restarted:
	case <-time.After(10 * time.Second):
		t.Fatalf("it didn't restart: %+v", u.Info())
	}

	// GitHub is gone: what was found stays, and says so.
	gh.Close()
	if in = u.Check(context.Background(), 0); in.Error == "" || in.Latest != "0.10.0" {
		t.Errorf("without GitHub: %+v", in)
	}
}

// An address shared with others can be refused by GitHub's API all the time.
// Then the update is found without the API; if that fails too, it says why.
func TestUpdatesWithoutAPI(t *testing.T) {
	rs := releases{"0.2.0": "b", "0.3.0": "c", "0.4.0": ""}
	gone := false
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1798761600") // 2027-01-01 00:00 UTC
			w.WriteHeader(403)
		case gone:
			w.WriteHeader(503)
		case r.URL.Path == "/me/fork.git/info/refs":
			for _, ref := range []string{"heads/main", "tags/v9.0.0", "tags/bridge-v0.1.0", "tags/bridge-v0.2.0", "tags/bridge-v0.2.0^{}", "tags/bridge-v0.3.0", "tags/bridge-v0.4.0", "tags/bridge-v0.5.0-try.1"} {
				fmt.Fprintf(w, "0042%040d refs/%s\n", 7, ref)
			}
		case r.URL.Path == "/me/fork/bridge-v0.3.0/cmd/boatyard-bridge/CHANGELOG.md":
			_, _ = io.WriteString(w, "# New\n\n## 0.3.0 (2027-01-02)\n\nThree.\n\n## 0.2.0 (2027-01-01)\n\nTwo.\n")
		case strings.Contains(r.URL.Path, "/bridge-v0.4.0/"):
			http.NotFound(w, r)
		default:
			rs.ServeHTTP(w, r)
		}
	}))
	defer gh.Close()
	x := newBench(t)
	t.Setenv("BRIDGE_STARTED_BY", "")
	me, err := self.Start(x.dir, "0.1.0", x.b.log)
	if err != nil {
		t.Fatal(err)
	}
	u, err := NewUpdates(x.b, me, "0.1.0", "me/fork", gh.URL, func() {})
	if err != nil {
		t.Fatal(err)
	}
	in := u.Check(context.Background(), 0)
	if in.Error != "" || in.Latest != "0.3.0" || len(in.Versions) != 2 || in.Versions[0].Notes != "Three." || in.Versions[1].Notes != "Two." ||
		in.Published != "2027-01-02" || in.URL != gh.URL+"/me/fork/releases/tag/bridge-v0.3.0" {
		t.Fatalf("on offer: %+v", in)
	}
	gone = true
	in = u.Check(context.Background(), 0)
	if !strings.Contains(in.Error, "shares the address. Try again after 00:01 UTC") || in.Latest != "0.3.0" {
		t.Errorf("when nothing answers: %+v", in)
	}
}

func TestUpdateWithWrongDownload(t *testing.T) {
	gh := httptest.NewServer(releases{"0.2.0": "#!/bin/sh\necho something else\n"})
	defer gh.Close()
	x := newBench(t)
	t.Setenv("BRIDGE_STARTED_BY", "")
	me, err := self.Start(x.dir, "0.1.0", x.b.log)
	if err != nil {
		t.Fatal(err)
	}
	u, err := NewUpdates(x.b, me, "0.1.0", "me/fork", gh.URL, func() { t.Error("it restarted") })
	if err != nil {
		t.Fatal(err)
	}
	u.Check(context.Background(), 0)
	if err := u.Install("0.2.0"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); u.Info().Installing != "" && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if in := u.Info(); in.Failed == nil || in.Failed.Version != "0.2.0" || in.Installing != "" {
		t.Errorf("after a wrong download: %+v", in)
	}
}
