package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const planned = `{"number":7,"file":"main","panel":"PANEL","nothing":false,"services":[
 {"app":"shop","project":"acme","environment":"production","service":"web","action":"update","deploy":"redeploy","changes":[{"path":"env.MODE","from":"••","to":"••","op":"change"}],"warnings":["mind @you <b>"]},
 {"app":"shop","project":"acme","environment":"production","service":"db","action":"unchanged"},
 {"app":"old","project":"acme","environment":"production","service":"api","action":"release"}],
 "inputs":[{"project":"acme","environment":"production","name":"KEY","description":"from the shop","set":false}],"problems":[],"warnings":[],
 "lastApply":{"number":5,"sha":"0123456789012345678901234567890123456789","appliedBy":"Ann"}}`

// appsCLI is a server with an apps file for it on disk.
func appsCLI(t *testing.T) (*fakeAPI, string, func(stdin string, args ...string) (int, string, string)) {
	f := newFakeAPI(t)
	u, _ := url.Parse(f.srv.URL)
	t.Setenv("GITHUB_RUN_ID", "")
	path := filepath.Join(t.TempDir(), "main.json")
	if err := os.WriteFile(path, []byte(`{"id":"main","panel":"`+u.Host+`","apps":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.on("POST /apps/plan", strings.ReplaceAll(planned, "PANEL", u.Host))
	return f, path, func(stdin string, args ...string) (int, string, string) {
		var out, err bytes.Buffer
		a := &app{out: &out, err: &err, in: strings.NewReader(stdin), env: os.Getenv, hc: http.DefaultClient, poll: time.Millisecond, open: func(string) {}}
		code := 0
		if e := a.main(t.Context(), args); e != nil {
			code = 1
			err.WriteString("boatyard: " + e.Error())
		}
		return code, out.String(), err.String()
	}
}

func TestPlanCommand(t *testing.T) {
	f, path, run := appsCLI(t)
	code, out, _ := run("", "plan", path, "--adopt", "shop,old")
	for _, w := range []string{"Preview 7 of main", "~ web", "changes, restarts", "~ env.MODE", "= 1 unchanged", "- api", "keeps running", "KEY in acme.production needs a value", "--preview 7"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	if b := f.body("POST /apps/plan"); code != 0 || len(b["adopt"].([]any)) != 2 || b["sha"] != nil {
		t.Fatalf("%d %v", code, b)
	}
	code, out, _ = run("", "plan", path, "--markdown")
	if code != 0 || !strings.Contains(out, "0 new, 1 changed, 1 let go, 1 unchanged") || strings.Contains(out, "@you") || strings.Contains(out, "<b>") {
		t.Fatalf("%d %s", code, out)
	}
	f.on("POST /apps/plan", `{"file":"main","panel":"x","services":[],"inputs":[],"problems":["no such thing"],"warnings":[]}`)
	if code, out, _ = run("", "plan", path); code != 1 || !strings.Contains(out, "error: no such thing") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestPlanPicksTheServerOfTheFile(t *testing.T) {
	f, path, run := appsCLI(t)
	t.Setenv("BOATYARD_TOKEN", "")
	t.Setenv("BOATYARD_SERVER", "")
	if code, _, err := run("", "plan", path); code != 1 || !strings.Contains(err, "not signed in to https://127.0.0.1") {
		t.Fatalf("%d %s", code, err)
	}
	cfg := `{"current":"https://other.test","servers":{"https://other.test":{"apiToken":"x"},"` + f.srv.URL + `":{"apiToken":"tok_fake"}}}`
	if err := os.WriteFile(os.Getenv("BOATYARD_CONFIG"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, err := run("", "plan", path); code != 0 || !strings.Contains(out, "Preview 7") {
		t.Fatalf("%d %s %s", code, out, err)
	}
}

func TestApplyCommand(t *testing.T) {
	f, path, run := appsCLI(t)
	if code, _, err := run("", "apply", path); code != 1 || !strings.Contains(err, "--yes") || f.saw("POST /apps/apply") {
		t.Fatalf("%d %s", code, err)
	}
	if code, _, _ := run("n\n", "apply", path); code != 1 || f.saw("POST /apps/apply") {
		t.Fatal("applied against a no")
	}
	f.on("POST /apps/apply", `{"number":7,"state":"deploying","result":[{"service":"acme.production.web","action":"update","state":"deploying","operationId":"op1"}]}`)
	polls := 0
	f.handle("GET /apps/runs/7", func(w http.ResponseWriter, _ *http.Request) {
		polls++
		switch polls {
		case 1:
			w.WriteHeader(502) // the deploys go on
		default:
			_, _ = io.WriteString(w, `{"number":7,"state":"done","result":[{"service":"acme.production.web","action":"update","state":"deployed","operationId":"op1"}]}`)
		}
	})
	code, out, err := run("y\n", "apply", path)
	if code != 0 || !strings.Contains(out, "deployed") || !strings.Contains(out, "Applied.") || f.body("POST /apps/apply")["preview"] != float64(7) {
		t.Fatalf("%d %s %s", code, out, err)
	}
	f.on("GET /apps/runs/7", `{"number":7,"file":"main","actor":"CI","state":"failed","result":[{"service":"acme.production.web","action":"update","state":"failed","note":"it crashed"}]}`)
	code, out, err = run("", "apply", path, "--preview", "7")
	if code != 1 || !strings.Contains(out, "it crashed") || !strings.Contains(err, "not deployed: acme.production.web") {
		t.Fatalf("%d %s %s", code, out, err)
	}
}

func TestPlanGitNotes(t *testing.T) {
	_, path, run := appsCLI(t)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = filepath.Dir(path)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git: %v %s", err, b)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "x")
	if _, _, err := run("", "plan", path); strings.Contains(err, "committed") || !strings.Contains(err, "pull first") {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	_ = os.WriteFile(path, append(b, '\n'), 0o600)
	if _, _, err := run("", "plan", path); !strings.Contains(err, "aren't committed") {
		t.Fatal(err)
	}
}

func TestAppsExportCommand(t *testing.T) {
	f, _, run := appsCLI(t)
	f.on("GET /projects/acme", `{"services":[{"project":"acme","environment":"production","name":"web"},{"project":"acme","environment":"dev","name":"web"}]}`)
	f.on("POST /apps/export", `{"text":"{}\n","notes":["web: TOKEN stays"]}`)
	to := filepath.Join(t.TempDir(), "out.json")
	code, out, err := run("", "apps", "export", "main", "shop=acme", "db=x.y.z", "--values", "LOG_LEVEL, web.PORT", "-o", to)
	if code != 0 || !strings.Contains(err, "TOKEN stays") || !strings.Contains(out, "--adopt db,shop") {
		t.Fatalf("%d %s %s", code, out, err)
	}
	if got := fmt.Sprint(f.body("POST /apps/export")["values"]); got != "[LOG_LEVEL web.PORT]" {
		t.Fatal(got)
	}
	apps := f.body("POST /apps/export")["apps"].(map[string]any)
	if got := apps["shop"].([]any); len(got) != 1 || got[0] != "acme.production.web" {
		t.Fatalf("%v", apps)
	}
	if code, _, _ := run("", "apps", "export", "main", "shop=acme", "-o", to); code == 0 {
		t.Fatal("wrote over a file")
	}
	f.on("GET /preview-keys", `[{"id":"pvk_1","name":"CI","file":"main","projects":["acme"]}]`)
	f.on("GET /deploy-tokens", `[]`)
	f.on("DELETE /preview-keys/pvk_1", `{}`)
	if code, out, _ := run("", "tokens"); code != 0 || !strings.Contains(out, "preview main in acme") {
		t.Fatal(out)
	}
	if code, _, err := run("", "tokens", "remove", "CI"); code != 0 {
		t.Fatal(err)
	}
}
