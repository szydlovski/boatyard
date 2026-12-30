// Package oldname takes over what was set up while Boatyard was still called
// Passify: Move gives a server the new name once, and variables and files that
// people wrote are read under the old name where the new one is missing. It
// goes once every server has moved. The move itself isn't part of the CLI on
// Windows, which has no servers.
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
