// Package oldname takes over what was set up while Boatyard was still called
// Passify: Move gives a server the new name once, and variables and files that
// people wrote are read under the old name where the new one is missing. It
// goes once every server has moved.
package oldname

import (
	"fmt"
	"os"
	"path/filepath"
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

// Unmoved says why a server can't start on data that Move left where it was,
// such as a folder of its own choosing. It would come up empty otherwise.
func Unmoved(data string) error {
	if exists(filepath.Join(data, "passify.db")) && !exists(filepath.Join(data, "boatyard.db")) {
		return fmt.Errorf("%s holds a server from before the name Boatyard that this version can't move: only one installed in %s is", data, oldDir)
	}
	return nil
}
