package oldname

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnv(t *testing.T) {
	t.Setenv("PASSIFY_A", "old")
	t.Setenv("PASSIFY_B", "old=1")
	t.Setenv("BOATYARD_B", "")
	t.Setenv("BOATYARD_A", "")
	os.Unsetenv("BOATYARD_A")
	Env()
	if v := os.Getenv("BOATYARD_A"); v != "old" {
		t.Errorf("BOATYARD_A = %q", v)
	}
	if v := os.Getenv("BOATYARD_B"); v != "" {
		t.Errorf("a set variable was replaced by %q", v)
	}
}

func TestPath(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "new"), filepath.Join(dir, "old")
	if got := Path(a, b); got != a {
		t.Errorf("neither exists: %s", got)
	}
	_ = os.WriteFile(b, nil, 0o600)
	if got := Path(a, b); got != b {
		t.Errorf("only the old one exists: %s", got)
	}
	_ = os.WriteFile(a, nil, 0o600)
	if got := Path(a, b); got != a {
		t.Errorf("both exist: %s", got)
	}
}
