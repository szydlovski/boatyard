package engine

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// addStack deploys a compose stack and removes it after the test.
func (b *upgradeBench) addStack(name, file string) store.Service {
	b.Helper()
	ctx := context.Background()
	s, err := b.e.st.CreateService(ctx, b.env.ID, name, "test", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: file}})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if s, err := b.e.st.Service(ctx, s.ID); err == nil {
			b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
				return b.e.Remove(ctx, rep, s, s.Spec, true, false)
			})
		}
	})
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
	return b.now(s)
}

// changeStack saves another file and deploys it.
func (b *upgradeBench) changeStack(s store.Service, file string) (store.Operation, string) {
	b.Helper()
	ctx := context.Background()
	s = b.now(s)
	s, err := b.e.st.UpdateSpec(ctx, s.ID, s.Revision, "test", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: file}})
	if err != nil {
		b.Fatal(err)
	}
	return b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
}

func (b *upgradeBench) now(s store.Service) store.Service {
	b.Helper()
	s, err := b.e.st.Service(context.Background(), s.ID)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

const cacheStack = `services:
  cache:
    image: redis:7-alpine
  web:
    image: redis:7-alpine
    command: ["sleep", "100000"]
    stop_grace_period: 1s
`

// TestE2EStacksKeepTheirNames: services of the same name in one environment
// each get their own stack's connections, and a database of Boatyard keeps its
// name next to a stack that has one like it.
func TestE2EStacksKeepTheirNames(t *testing.T) {
	image(t, "redis:7-alpine")
	b := openBench(t, t.TempDir(), "names")
	// push writes n times to host from a container, a connection each.
	push := func(from, host, list string) {
		t.Helper()
		docker(t, "exec", from, "sh", "-c", fmt.Sprintf("for i in $(seq 40); do redis-cli -h %s rpush %s 1 || exit 1; done", host, list))
	}
	count := func(ctr, list string) string { return docker(t, "exec", ctr, "redis-cli", "llen", list) }
	one, two := b.addStack("one", cacheStack), b.addStack("two", cacheStack)
	ctr := func(s store.Service, service string) string { return composeProject(s) + "-" + service + "-1" }

	push(ctr(one, "web"), "cache", "a")
	push(ctr(two, "web"), "cache", "b")
	if x, y := count(ctr(one, "cache"), "a"), count(ctr(two, "cache"), "b"); x != "40" || y != "40" {
		t.Errorf("each stack wrote 40 times to its own cache: %s and %s arrived", x, y)
	}
	docker(t, "restart", "-t", "1", ctr(one, "web"))
	push(ctr(one, "web"), "two-cache", "c") // still there for the others
	if n := count(ctr(two, "cache"), "c"); n != "40" {
		t.Errorf("two-cache: %s of 40", n)
	}

	// The app was there first; the stacks are deployed as they were.
	app := &spec.Service{Kind: spec.KindApp, Image: "redis:7-alpine"}
	deploy := func(name string, command []string) store.Service {
		t.Helper()
		sp := *app
		sp.Command = command
		sp.Normalize(name)
		s, err := b.e.st.CreateService(context.Background(), b.env.ID, name, "test", &sp)
		if err != nil {
			t.Fatal(err)
		}
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, 1) })
		return s
	}
	cache := deploy("cache", nil)
	early := deploy("early", []string{"sleep", "100000"})
	push(b.e.Live(early.ID), "cache", "d")
	if n := count(b.e.Live(cache.ID), "d"); n != "40" {
		t.Errorf("the service called cache got %s of 40 while two stacks have a cache", n)
	}

	// Deployed after it, a stack no longer answers to that name at all.
	if op, log := b.changeStack(one, cacheStack+"    labels: {x: y}\n"); op.State != "succeeded" {
		t.Fatal(op.Error, log)
	}
	if a := docker(t, "inspect", "-f", `{{range .NetworkSettings.Networks}}{{.Aliases}}{{end}}`, ctr(one, "cache")); strings.Contains(" "+strings.Trim(a, "[]")+" ", " cache ") || !strings.Contains(a, "one-cache") {
		t.Errorf("aliases of one's cache: %s", a)
	}
	push(ctr(one, "web"), "cache", "e")
	if n := count(ctr(one, "cache"), "e"); n != "40" {
		t.Errorf("one's cache got %s of 40", n)
	}
	b.must(one.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.composeRun(ctx, rep, b.now(one), "restart")
	})
	push(ctr(one, "web"), "cache", "f")
	if n := count(ctr(one, "cache"), "f"); n != "40" {
		t.Errorf("one's cache got %s of 40 after a restart", n)
	}
}

// TestE2EStackGoesBack: a deploy that fails or is cancelled half way leaves
// the stack as it was, with one container for each service.
func TestE2EStackGoesBack(t *testing.T) {
	image(t, "redis:7-alpine")
	b := openBench(t, t.TempDir(), "goback")
	s := b.addStack("app", cacheStack)
	db, web := composeProject(s)+"-cache-1", composeProject(s)+"-web-1"
	docker(t, "exec", db, "redis-cli", "set", "k", "v")
	docker(t, "run", "-d", "--name", "goback-taken", "-p", "127.0.0.1:18099:80", "redis:7-alpine")
	t.Cleanup(func() { docker(t, "rm", "-f", "goback-taken") })
	check := func(what string) {
		t.Helper()
		ids := strings.Fields(docker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+composeProject(s)))
		if len(ids) != 2 {
			t.Errorf("%s: %d containers, want 2", what, len(ids))
		}
		for _, c := range []string{db, web} {
			if got := docker(t, "inspect", "-f", "{{.State.Status}} "+`{{index .Config.Labels "dev.boatyard.revision"}}`, c); got != "running 1" {
				t.Errorf("%s: %s is %s", what, c, got)
			}
		}
		if got := docker(t, "exec", web, "redis-cli", "-h", "cache", "ping"); got != "PONG" {
			t.Errorf("%s: ping: %s", what, got)
		}
	}

	for what, file := range map[string]string{
		"a port that is taken": cacheStack + "    ports: [\"127.0.0.1:18099:80\"]\n",
		"a name that is taken": cacheStack + "  late:\n    image: redis:7-alpine\n    container_name: goback-taken\n    depends_on: [web]\n",
	} {
		op, log := b.changeStack(s, file)
		if op.State != "failed" {
			t.Fatalf("%s: %s %s", what, op.State, log)
		}
		if !strings.Contains(log, "the previous version runs again") {
			t.Errorf("%s: log says\n%s", what, log)
		}
		check(what)
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return b.e.composeRun(ctx, rep, b.now(s), "restart")
		})
		check(what + ", restarted")
	}

	// Cancelled while the old containers stop.
	slow := strings.ReplaceAll(cacheStack, "redis:7-alpine", "redis:7-alpine\n    environment: {A: b}")
	cur := b.now(s)
	cur, err := b.e.st.UpdateSpec(context.Background(), cur.ID, cur.Revision, "test", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: slow}})
	if err != nil {
		t.Fatal(err)
	}
	op, _ := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		ctx, cancel := context.WithCancel(ctx)
		go func() {
			defer cancel()
			for ctx.Err() == nil {
				l, _ := b.e.stackContainers(context.Background(), cur)
				if len(l) > 2 {
					return
				}
			}
		}()
		return b.e.Deploy(ctx, rep, cur, cur.Spec, cur.Revision)
	})
	if op.State == "succeeded" {
		t.Fatal("wasn't cancelled")
	}
	check("cancelled")

	if op, log := b.changeStack(s, slow+"    labels: {x: y}\n"); op.State != "succeeded" {
		t.Fatal(op.Error, log)
	}
	if f := b.e.stackBackFile(b.now(s)); f != "" {
		t.Errorf("a good deploy still runs from %s", f)
	}
	if got := docker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+composeProject(s)); len(strings.Fields(got)) != 2 {
		t.Errorf("containers: %s", got)
	}
}

// TestE2EDeleteLeavesAStackAlone: a service that names a running stack but
// never took it over goes without touching it, and one whose project name
// was edited takes only its own stack along.
func TestE2EDeleteLeavesAStackAlone(t *testing.T) {
	image(t, "redis:7-alpine")
	b := openBench(t, t.TempDir(), "leave")
	ctx := context.Background()
	const file = `services:
  cache:
    image: redis:7-alpine
    stop_grace_period: 1s
    volumes: ["data:/data"]
volumes:
  data:
`
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/compose.yml", []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	shop := fmt.Sprintf("shop-%d", os.Getpid())
	docker(t, "compose", "-p", shop, "-f", dir+"/compose.yml", "up", "-d")
	t.Cleanup(func() { docker(t, "compose", "-p", shop, "-f", dir+"/compose.yml", "down", "--volumes") })
	was := docker(t, "inspect", "-f", "{{.Id}} {{.State.StartedAt}}", shop+"-cache-1")
	untouched := func(after string) {
		t.Helper()
		if now := docker(t, "inspect", "-f", "{{.Id}} {{.State.StartedAt}}", shop+"-cache-1"); now != was {
			t.Fatalf("after %s: %s, was %s", after, now, was)
		}
		docker(t, "volume", "inspect", shop+"_data")
	}
	remove := func(s store.Service) string {
		t.Helper()
		op, log := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return b.e.Remove(ctx, rep, s, s.Spec, true, false)
		})
		if op.State != "succeeded" {
			t.Fatalf("%+v\n%s", op, log)
		}
		return log
	}

	bad := strings.Replace(file, "    volumes:", "    privileged: true\n    volumes:", 1)
	s, err := b.e.st.CreateService(ctx, b.env.ID, "taken", "test", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: bad, Project: shop}})
	if err != nil {
		t.Fatal(err)
	}
	if op, log := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) }); op.State != "failed" {
		t.Fatalf("a privileged stack was deployed: %s", log)
	}
	if log := remove(b.now(s)); !strings.Contains(log, "never deployed") {
		t.Errorf("the log doesn't say that the stack stays:\n%s", log)
	}
	untouched("deleting a service that never took it over")

	mine := b.addStack("mine", file)
	if _, err := b.e.st.UpdateSpec(ctx, mine.ID, mine.Revision, "test", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: file, Project: shop}}); err != nil {
		t.Fatal(err)
	}
	remove(b.now(mine))
	untouched("deleting a service whose project name was edited")
	if out := docker(t, "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+composeProject(mine)); out != "" {
		t.Errorf("its own data is still there: %s", out)
	}
}
