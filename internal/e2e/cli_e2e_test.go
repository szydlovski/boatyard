package e2e

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"boatyard/internal/bridge"
	"boatyard/internal/secret"
)

// The boatyard CLI, as a program, against a real Boatyard.

type cliRun struct {
	t    *testing.T
	bin  string
	env  []string
	dir  string
	used map[string]bool // commands that ran, to notice one nobody tests
	seen *bytes.Buffer   // everything printed
}

func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "boatyard")
	if out, err := exec.Command("go", "build", "-o", bin, "boatyard/cmd/boatyard").CombinedOutput(); err != nil {
		t.Fatalf("build the CLI: %v %s", err, out)
	}
	return bin
}

func newCLI(t *testing.T, bin, url, tok string) *cliRun {
	return &cliRun{t: t, bin: bin, dir: t.TempDir(), used: map[string]bool{}, seen: &bytes.Buffer{},
		env: append(os.Environ(), "BOATYARD_CONFIG="+filepath.Join(t.TempDir(), "cli.json"), "BOATYARD_SERVER="+url, "BOATYARD_TOKEN="+tok)}
}

func (c *cliRun) run(stdin string, args ...string) (string, error) {
	c.t.Helper()
	name := args[0]
	if name == "--json" {
		name = args[1]
	}
	c.used[name] = true
	cmd := exec.Command(c.bin, args...)
	cmd.Env, cmd.Dir, cmd.Stdin = c.env, c.dir, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	c.seen.Write(out)
	return string(out), err
}

// ok runs a command that must succeed and print every one of want.
func (c *cliRun) ok(args []string, want ...string) string {
	c.t.Helper()
	return c.okIn("", args, want...)
}

func (c *cliRun) okIn(stdin string, args []string, want ...string) string {
	c.t.Helper()
	out, err := c.run(stdin, args...)
	if err != nil {
		c.t.Errorf("boatyard %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			c.t.Errorf("boatyard %s doesn't say %q:\n%s", strings.Join(args, " "), w, out)
		}
	}
	return out
}

// no runs a command that must fail and say why.
func (c *cliRun) no(args []string, want string) {
	c.t.Helper()
	if out, err := c.run("", args...); err == nil || !strings.Contains(out, want) {
		c.t.Errorf("boatyard %s should be refused with %q: %v\n%s", strings.Join(args, " "), want, err, out)
	}
}

func words(s string) []string { return strings.Fields(s) }

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Commands this file leaves to other tests.
var cliElsewhere = map[string]string{
	"update":  "scripts/e2e-fleet/update.py: replaces the running binary",
	"move":    "scripts/e2e-fleet/move.sh: needs a second server",
	"traffic": "internal/cli tests: this Boatyard collects no traffic",
	"db":      "TestClientsCLI only lists; upgrades and moves have their own tests in internal/engine",
}

func TestClientsCLI(t *testing.T) {
	net := standInTailscale(t) // before Boatyard starts
	d := start(t)
	bin := buildCLI(t)
	c := newCLI(t, bin, d.url, token)
	write(t, c.dir, map[string]string{
		"app/Dockerfile":      "FROM nginx:alpine\nCOPY index.html /usr/share/nginx/html/index.html\n",
		"app/index.html":      "cli-one",
		"stack/boatyard.json": `{"name":"e2e","services":{"page":{"kind":"static","build":{"builder":"none","context":"page"},"domains":[{"host":"page.e2e.localhost","https":false}]}}}`,
		"stack/page/a.html":   "x", "stack/page/index.html": "cli-page",
	})

	// Sign in with a token on stdin, without the environment's.
	in := newCLI(t, bin, "", "")
	in.okIn(token+"\n", []string{"login", d.url, "--token"})
	in.ok(words("servers"), d.url)
	in.ok([]string{"use", d.url})
	in.ok(words("status"))
	in.ok([]string{"logout", d.url})
	in.no(words("status"), "boatyard login")
	for k := range in.used {
		c.used[k] = true
	}
	bad := newCLI(t, bin, d.url, "tok_wrong")
	bad.no(words("status"), "401")

	c.ok(words("help"), "Everyday:")
	c.ok(words("version"), "e2e")
	c.no(words("nonsense"), "unknown command")
	c.ok(words("status"), "No services")
	c.no(words("deploy e2e.production.web"), "not found")

	// A project and a service, made with the raw commands.
	c.ok([]string{"api", "POST", "/projects", "--body", `{"name":"e2e"}`}, `"e2e"`)
	c.ok(words("vars set e2e production PLAIN=cli-plain-value"))
	c.ok(words("vars generate e2e production MADE=hex:32"))
	c.ok([]string{"vars", "require", "e2e", "NEEDED", "from the mail"})
	if out := c.ok(words("vars e2e"), "PLAIN", "MADE", "NEEDED"); strings.Contains(out, "cli-plain-value") {
		t.Error("boatyard vars shows a value")
	}
	c.ok([]string{"api", "POST", "/services", "--body", `{"project":"e2e","name":"web","upload":true,"spec":{"kind":"app","build":{"builder":"dockerfile"},` +
		`"env":{"PLAIN":"${{env.PLAIN}}","WAITS":"${{env.NEEDED}}"},"cron":[{"name":"tick","schedule":"0 3 * * *","command":"echo cron-ran"}]}}`})
	c.no(words("deploy e2e.production.web --dir app"), "NEEDED")
	c.ok(words("vars set e2e production NEEDED=now"))
	c.ok(words("deploy e2e.production.web --dir app"), "succeeded")
	c.ok(words("domains add e2e.production.web web.e2e.localhost --port 80 --no-https"))
	eventually(t, "web.e2e.localhost", 200, "cli-one")
	c.ok(words("domains e2e.production.web"), "web.e2e.localhost")

	write(t, c.dir, map[string]string{"app/index.html": "cli-two"})
	c.ok(words("deploy e2e.production.web --dir app"), "succeeded")
	eventually(t, "web.e2e.localhost", 200, "cli-two")
	c.ok(words("rollback e2e.production.web"), "succeeded")
	c.ok(words("stop e2e.production.web"))
	eventually(t, "web.e2e.localhost", 503, "")
	c.ok(words("start e2e.production.web"))
	c.ok(words("restart e2e.production.web"))
	eventually(t, "web.e2e.localhost", 200, "cli-")
	c.ok(words("status e2e"), "e2e.production.web", "running")
	c.ok(words("--json status e2e"), `"web"`)
	c.ok(words("logs e2e.production.web -n 50"), "nginx")
	c.ok(words("ops e2e.production.web"), "deploy", "restart")
	c.ok(words("jobs e2e.production.web"), "tick")
	c.ok(words("jobs run e2e.production.web tick"), "cron-ran")
	c.ok(words("machines"), "main")
	c.ok(words("disk"), "Build cache")
	c.ok(words("--json disk"), "e2e.production.web")
	c.ok(words("disk clean"), "freed")
	c.ok(words("uptime e2e.production.web"))
	c.no(words("db old e2e.production.nothing"), "not found")
	c.no(words("move e2e.production.web nowhere"), "nowhere")

	// Domain options, then away with it.
	c.okIn("open-sesame\n", words("domains password e2e.production.web"))
	c.ok(words("domains set e2e.production.web web.e2e.localhost --access password"))
	// Nobody answers for Boatyard behind this proxy, so it lets nobody in
	// (TestE2EProtectedDomain signs in).
	eventually(t, "web.e2e.localhost", 503, "protected")
	c.ok(words("domains remove e2e.production.web web.e2e.localhost"))
	eventually(t, "web.e2e.localhost", 404, "")

	// Logins and tokens.
	registry := loginOnly(t, "ci", "registry-secret")
	if out, err := c.run("wrong\n", "registries", "add", registry, "--username", "ci"); err == nil {
		t.Errorf("registries add took a wrong password: %s", out)
	}
	c.okIn("registry-secret\n", words("registries add "+registry+" --username ci"))
	c.ok(words("registries"), registry, "ci")
	c.ok(words("registries remove " + registry))
	made := regexp.MustCompile(`pf[a-z]*_[A-Za-z0-9_-]{16,}`).FindString(c.ok(words("tokens create ci e2e.production.web")))
	if made == "" {
		t.Fatal("tokens create shows no token")
	}
	ci := newCLI(t, bin, d.url, made)
	ci.ok(words("deploy e2e.production.web"), "succeeded")
	ci.no(words("stop e2e.production.web"), "")
	c.ok(words("tokens"), "ci")
	c.ok(words("tokens remove ci"))
	ci.no(words("deploy e2e.production.web"), "401")

	// Folders: link, run with the service's variables, pull them.
	c.ok(words("link e2e --service web"))
	c.ok([]string{"run", "--", "sh", "-c", "echo got-$PLAIN"}, "got-cli-plain-value")
	c.ok(words("env pull pulled.env"))
	if b, _ := os.ReadFile(filepath.Join(c.dir, "pulled.env")); !strings.Contains(string(b), "cli-plain-value") {
		t.Errorf("env pull wrote %q", b)
	}

	// A stack file takes over its environment, and says so when bypassed.
	c.ok(words("stack export -o exported.json"))
	if b, _ := os.ReadFile(filepath.Join(c.dir, "exported.json")); !strings.Contains(string(b), `"web"`) {
		t.Errorf("stack export wrote %q", b)
	}
	c.ok(words("up stack --project e2e-stack --env production --plan"), "page")
	c.ok(words("up stack --project e2e-stack --env production"), "Deployed")
	eventually(t, "page.e2e.localhost", 200, "cli-page")
	c.no(words("domains add e2e-stack.production.page other.e2e.localhost"), "boatyard.json")
	c.ok([]string{"api", "POST", "/templates", "--body", `{"id":"tiny","file":{"name":"Tiny","services":{"tiny":{"image":"nginx:alpine"}}}}`})
	c.ok(words("templates"), "tiny", "umami")
	c.ok(words("new tiny e2e-tiny"), "tiny")

	// The catalog, scripts and restore drills.
	c.ok(words("op --list restart"), "services.restart")
	c.ok(words("op services.get id=e2e.production.web"), "web")
	c.no(words("op services.delete id=e2e.production.web"), "--yes")
	c.okIn(`console.log("services: " + api.call("services.list").length)`, words("run -"), "services: 3")
	c.ok([]string{"api", "POST", "/backups/run", "--body", `{"kind":"system"}`})
	for range 60 {
		if out, _ := c.run("", "api", "GET", "/backups"); strings.Contains(out, `"succeeded"`) {
			break
		}
		sleepQuarter()
	}
	c.ok(words("drill"))
	c.ok(words("drill run"), "passed")

	testAppsCLI(t, c, d)
	testBridgeCLI(t, c, d)
	testTailscaleCLI(c, net)

	if purge := c.ok(words("op services.delete id=e2e.production.web purge=1 --yes")); purge == "" {
		t.Error("delete says nothing")
	}

	// Every command is tried here or named above with where it is.
	src, err := os.ReadFile("../cli/cli.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(src), "switch cmd {")
	body, _, _ = strings.Cut(body, `return fmt.Errorf("unknown command`)
	for _, line := range regexp.MustCompile(`case (.+):`).FindAllStringSubmatch(body, -1) {
		for _, m := range regexp.MustCompile(`"([a-z]+)"`).FindAllStringSubmatch(line[1], -1) {
			if !c.used[m[1]] && cliElsewhere[m[1]] == "" {
				t.Errorf("no test runs boatyard %s against a real Boatyard", m[1])
			}
		}
	}
}

// boatyard bridge, with a real Bridge at the other end.
func testBridgeCLI(t *testing.T, c *cliRun, d *daemon) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	box, err := secret.Open(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := bridge.OpenStore(filepath.Join(t.TempDir(), "bridge.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.Setup(ctx, st); err != nil {
		t.Fatal(err)
	}
	b, err := bridge.New(ctx, st, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(bridge.NewServer(b, bridge.Options{Token: "admin", Version: "e2e"}).Handler())
	done := make(chan struct{})
	go func() { d.srv.BridgeLoop(ctx); close(done) }()
	defer func() { stop(); <-done; web.Close(); st.Close() }()
	code, _, err := b.JoinCode(ctx, web.URL)
	if err != nil {
		t.Fatal(err)
	}

	c.ok(words("bridge"), "Not connected")
	c.no(words("bridge alerts on"), "") // only once connected
	c.no([]string{"bridge", "join", "nonsense", "--yes"}, "")
	c.no([]string{"bridge", "join", code}, "--yes")
	c.ok(words("bridge"), "Not connected")
	c.ok([]string{"bridge", "join", code, "--yes"}, "Connected to "+strings.TrimPrefix(web.URL, "http://"))
	c.no([]string{"bridge", "join", code, "--yes"}, "") // a code works once
	var out string
	for range 120 {
		if out, _ = c.run("", "bridge"); strings.Contains(out, "Last report") {
			break
		}
		sleepQuarter()
	}
	if !strings.Contains(out, "Last report") {
		t.Errorf("no report reached Bridge:\n%s", out)
	}
	// Bridge has no channel yet, so this Boatyard keeps sending.
	c.ok(words("bridge alerts on"), "Notifications:")
	c.ok(words("bridge alerts off"), "Notifications: this Boatyard sends them")
	c.no(words("bridge leave"), "--yes")
	c.ok(words("bridge leave --yes"), "Not connected")
}

// boatyard plan, apply, apps and a preview key. More of it, such as failed
// deploys and a restart halfway: scripts/e2e-fleet/apps.sh.
func testAppsCLI(t *testing.T, c *cliRun, d *daemon) {
	t.Helper()
	host := strings.TrimPrefix(d.url, "http://")
	c.ok([]string{"api", "POST", "/projects", "--body", `{"name":"e2e-apps"}`})
	c.ok([]string{"api", "POST", "/services", "--body", `{"project":"e2e-apps","name":"old","spec":{"kind":"app","image":"nginx:alpine","env":{"LEVEL":"debug","PW":"s3cret"}}}`})
	c.ok(words("deploy e2e-apps.production.old"))

	// From what runs, with a service added.
	c.ok([]string{"apps", "export", "main", "--panel", host, "first=e2e-apps.production.old", "--values", "old.LEVEL", "-o", "apps.json"}, "--adopt first")
	if b, _ := os.ReadFile(filepath.Join(c.dir, "apps.json")); !strings.Contains(string(b), `"LEVEL": "debug"`) || strings.Contains(string(b), "s3cret") {
		t.Fatalf("exported %s", b)
	}
	c.no(words("plan apps.json"), "adopt")
	c.ok(words("apply apps.json --adopt first --yes"), "managed by the file from now on", "Applied.")
	c.ok(words("plan apps.json"), "Nothing to change")
	write(t, c.dir, map[string]string{"apps.json": `{"id":"main","panel":"` + host + `","apps":{
		"first":{"project":"e2e-apps","services":{"old":{"image":"nginx:alpine","env":{"LEVEL":"debug"}}}},
		"second":{"project":"e2e-apps","inputs":{"KEY":{"generate":true}},"services":{"new":{"image":"nginx:alpine","env":{"KEY":"${{env.KEY}}"}}}}}}`})
	c.ok(words("plan apps.json"), "second (e2e-apps.production)", "new, deploys")
	c.no(words("apply apps.json"), "--yes") // nobody there to ask
	c.ok(words("apply apps.json --yes"), "e2e-apps.production.new", "deployed", "Applied.")
	c.ok(words("apps"), "second", "e2e-apps.production.new")
	c.ok(words("apps history"), "main", "done")
	c.no(words("domains add e2e-apps.production.new new.e2e.localhost --port 80"), "apps file main")

	// A key that can only preview.
	lines := strings.Fields(c.ok(words("tokens create-preview CI main e2e-apps"), "pfp_"))
	ci := newCLI(t, c.bin, d.url, lines[len(lines)-1])
	ci.dir = c.dir
	ci.ok(words("plan apps.json --markdown"), "Nothing to change")
	ci.no(words("apply apps.json --preview 1"), "")
	ci.no(words("vars e2e-apps"), "")
	c.ok(words("tokens remove CI"))
	ci.no(words("plan apps.json"), "401")

	// Out of the file: it keeps running, by hand.
	write(t, c.dir, map[string]string{"apps.json": `{"id":"main","panel":"` + host + `","apps":{}}`})
	c.ok(words("apply apps.json --yes"), "keeps running", "Applied.")
	c.ok(words("apps"), "manages nothing now")
	for _, n := range []string{"old", "new"} {
		c.ok([]string{"op", "services.delete", "id=e2e-apps.production." + n, "purge=1", "--yes"})
	}
}
