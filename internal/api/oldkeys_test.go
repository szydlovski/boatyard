package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// What signs sessions, derives bucket secrets and marks equal variables is
// computed from these texts. Another text signs everyone out, or gives a
// running bucket another secret, so they keep the name from before Boatyard.
func TestOldKeyTextsStay(t *testing.T) {
	for file, texts := range map[string][]string{
		"session.go":          {`"passify session v1"`, `"passify session fingerprint"`},
		"../engine/bucket.go": {`"passify garage rpc "`},
		"../secret/box.go":    {`"passify fingerprint\x00"`},
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range texts {
			if !strings.Contains(string(b), s) {
				t.Errorf("%s no longer has %s", file, s)
			}
		}
	}
}

// Names on running servers: containers, volumes, cookies, headers, firewall
// rules and files that an update must find again. Tests that were renamed
// along with the code can't notice when one of them changes.
func TestNamesOnServersStay(t *testing.T) {
	gone := regexp.MustCompile(`boatyard_|dev\.boatyard|X-Boatyard|BOATYARD-(MESH|RELAY|TAILNET)|"boatyard mesh"|/boatyard\.\*|boatyard0\b|/__boatyard|` +
		`boatyard\.(db|override|checked|internal|checkout|old-git)|boatyard-(caddy|cloudflared|postgres|storage|registry|admin|sites)\b|` +
		`"/etc/caddy", "boatyard|/etc/caddy/boatyard|\.boatyard-(backups|write-test)|BOATYARD\.(key|headers)|inputs: \[boatyard\]`)
	files := 0
	for _, dir := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			files++
			b, err := os.ReadFile(p)
			for i, l := range strings.Split(string(b), "\n") {
				if m := gone.FindString(l); m != "" {
					t.Errorf("%s:%d: %q: this name keeps its old form, as running servers have it", p, i+1, m)
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Errorf("looked at %d files only", files)
	}
}
