package engine

import (
	"testing"

	"github.com/moby/moby/api/types/container"

	"boatyard/internal/spec"
)

func TestPGMajor(t *testing.T) {
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"PATH=/bin", "PG_MAJOR=17", "PG_VERSION=17.9"}, "17"},
		{[]string{"PG_MAJOR=18"}, "18"},
		{[]string{"PG_MAJOR=soon"}, ""},
		{nil, ""},
	} {
		if got := pgMajor(&container.Config{Env: c.env}); got != c.want {
			t.Errorf("%v: %q, want %q", c.env, got, c.want)
		}
	}
	if pgMajor(nil) != "" {
		t.Error("no config has a version")
	}
}

// The data of every server that has no version saved is Postgres 17's. This
// must never follow the version that new servers get.
func TestOldSharedServersAreOn17(t *testing.T) {
	if sharedPGLegacy != "17-alpine" {
		t.Errorf("an old server's data would be opened by %s", sharedPGLegacy)
	}
	if spec.PostgresDataDir(sharedPGLegacy) != "/var/lib/postgresql/data" {
		t.Errorf("and looked for in %s", spec.PostgresDataDir(sharedPGLegacy))
	}
}
