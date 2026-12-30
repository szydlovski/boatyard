package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a person set up with the CLI while it was called passify goes on
// working: the folder's link, its stack file and the saved sign-in.
func TestOldNames(t *testing.T) {
	stackAPI(t)
	folder := t.TempDir()
	_ = os.MkdirAll(filepath.Join(folder, ".passify"), 0o755)
	for f, c := range map[string]string{
		".passify/link.json": `{"project":"shop","environment":"production"}`,
		"passify.json":       `{"services":{"web":{"image":"nginx:1"}}}`,
		".passifyignore":     "skip.txt\n",
		"skip.txt":           "x",
	} {
		if err := os.WriteFile(filepath.Join(folder, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(folder)
	if l, _ := findLink(folder); l == nil || l.Project != "shop" {
		t.Fatalf("link: %+v", l)
	}
	var out strings.Builder
	a := newApp(nil)
	a.err = &out
	run(t, a, "up", "--plan")
	if s := out.String(); !strings.Contains(s, "web") || !strings.Contains(s, "create") || strings.Contains(s, "deploying it as one service") {
		t.Fatalf("up --plan: %s", s)
	}
	if ig := loadIgnore(folder); !ig.match("skip.txt", false) || !ig.match(".passify", true) {
		t.Error(".passifyignore isn't read")
	}
}

func TestOldConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BOATYARD_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("AppData", home)
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(filepath.Dir(filepath.Dir(p)), "passify", "config.json")
	_ = os.MkdirAll(filepath.Dir(old), 0o700)
	if err := os.WriteFile(old, []byte(`{"current":"https://a.test","servers":{"https://a.test":{"url":"https://a.test","apiToken":"t"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig()
	if err != nil || c.Servers["https://a.test"] == nil {
		t.Fatalf("the saved sign-in is lost: %+v %v", c, err)
	}
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("not saved under the new name: %v", err)
	}
}
