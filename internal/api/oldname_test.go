package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

// A repository's stack file is found under its old name, and under the new
// one once it is renamed there; releases are found under both names.
func TestOldNamesOnGitHub(t *testing.T) {
	file, asset := "passify.json", "passifyd-linux-"+runtime.GOARCH
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/contents/"+file):
			_ = json.NewEncoder(w).Encode(map[string]string{"type": "file", "encoding": "base64", "sha": "s1",
				"content": base64.StdEncoding.EncodeToString([]byte(file))})
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v9.0.0", "assets": []map[string]any{{"id": 1, "name": asset}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hs.Close()
	f := fullServer(t)
	f.gh.SetAPIBase(hs.URL)
	s := f.s
	ctx := context.Background()
	for _, linked := range []string{"passify.json", "boatyard.json", ""} {
		for _, file = range []string{"passify.json", "boatyard.json"} {
			src := stackSource{Repo: "acme/web", Path: linked}
			b, _, err := s.readStack(ctx, &src)
			if err != nil || string(b) != file || src.Path != file {
				t.Errorf("linked %q, there %q: got %q from %q, %v", linked, file, b, src.Path, err)
			}
		}
	}
	for _, asset = range []string{"passifyd-linux-" + runtime.GOARCH, "boatyard-server-linux-" + runtime.GOARCH} {
		if rel := s.checkRelease(ctx, true); rel.Error != "" || rel.Asset != asset {
			t.Errorf("release with %s: %+v", asset, rel)
		}
		if _, _, _, err := s.releaseSource(ctx, "latest"); err == nil || !strings.Contains(err.Error(), "needs boatyard-server-linux") {
			t.Errorf("without a checksum: %v", err)
		}
	}
	file = "other.json"
	src := stackSource{Repo: "acme/web", Path: "deploy/boatyard.json"}
	if _, _, err := s.readStack(ctx, &src); err == nil || !strings.Contains(err.Error(), "deploy/boatyard.json") {
		t.Errorf("a missing file: %v", err)
	}
}
