// Package oldname keeps what was set up while Boatyard was still called
// Passify working: variables, folders and files under the old name are read
// wherever the new one is missing. New things only get the new name.
//
// Names nobody types keep the old spelling for good, because running servers
// depend on them: the dev.passify.* container labels, volumes, networks and
// container names, the database file, DNS and backup markers, cookies and the
// X-Passify-* headers.
package oldname

import (
	"os"
	"strings"
)

// Env makes every PASSIFY_X of this process readable as BOATYARD_X, unless
// that is set too. Call it before reading any setting.
func Env() {
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		rest, old := strings.CutPrefix(k, "PASSIFY_")
		if !old {
			continue
		}
		if _, set := os.LookupEnv("BOATYARD_" + rest); !set {
			_ = os.Setenv("BOATYARD_"+rest, v)
		}
	}
}

// Path returns path, or old when only that exists.
func Path(path, old string) string {
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if _, err := os.Stat(old); err == nil {
		return old
	}
	return path
}
