package engine

import (
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// A shared server with the health check of an older Boatyard gets a new
// container, and data, passwords and networks stay. When the new one doesn't
// start, or Boatyard ends at any point in between, a working server is left.
func TestE2ESharedPostgresReplaced(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if exec.Command("docker", "container", "inspect", SharedPGName).Run() == nil {
		t.Skip("a boatyard-postgres already runs on this Docker; not touching it")
	}
	image(t, sharedPGImage())
	st := e.st
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	p, err := st.CreateProject(ctx, "swap")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	staging, err := st.CreateEnvironment(ctx, p.ID, "staging")
	if err != nil {
		t.Fatal(err)
	}
	envs = append(envs, staging)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", SharedPGName, sharedPGNext, sharedPGOld).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", sharedPGVolume).Run()
		for _, env := range envs {
			_ = exec.Command("docker", "network", "rm", envNetwork(env.ID)).Run()
		}
		_ = exec.Command("docker", "network", "rm", SharedPGNetwork).Run()
	})
	var svcs []store.Service
	for _, env := range envs {
		sp := &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true, Password: "pw-" + env.ID[len(env.ID)-4:]}}
		sp.Normalize("db")
		s, err := st.CreateService(ctx, env.ID, "db", "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, 1) })
		svcs = append(svcs, s)
	}
	psql := func(s store.Service, sql string) string {
		t.Helper()
		d := s.Spec.Database
		return docker("run", "--rm", "--network", envNetwork(s.EnvID), sharedPGImage(), "psql",
			"postgres://"+d.User+":"+d.Password+"@"+spec.SharedPostgresHost+":5432/"+d.Database, "-qAt", "-v", "ON_ERROR_STOP=1", "-c", sql)
	}
	for _, s := range svcs {
		psql(s, "CREATE TABLE notes(t text); INSERT INTO notes VALUES ('"+s.EnvID+"')")
	}
	works := func(when string) {
		t.Helper()
		for _, s := range svcs {
			if got := psql(s, "SELECT t FROM notes"); got != s.EnvID {
				t.Fatalf("%s: %q", when, got)
			}
		}
		for _, name := range []string{sharedPGNext, sharedPGOld} {
			if exec.Command("docker", "container", "inspect", name).Run() == nil {
				t.Fatalf("%s: %s is left", when, name)
			}
		}
	}
	id := func() string { t.Helper(); return docker("inspect", "-f", "{{.Id}}", SharedPGName) }
	run := func(job ops.Job) (store.Operation, string) {
		t.Helper()
		op, err := runner.Start(ctx, ops.Request{Kind: "restart", Target: "Shared Postgres"}, job)
		if err != nil {
			t.Fatal(err)
		}
		runner.Wait()
		op, _ = st.Op(ctx, op.ID)
		lines, _ := st.Logs(ctx, op.ID, 0)
		var log []string
		for _, l := range lines {
			log = append(log, l.Line)
		}
		t.Log(strings.Join(log, "\n"))
		return op, strings.Join(log, "\n")
	}
	refresh := func() (store.Operation, string) { return run(e.RefreshSharedPG) }
	if e.SharedPGOutdated(ctx) {
		t.Fatal("a new server counts as outdated")
	}

	// As 1.x made it: a check every 2 seconds, and one more network that
	// someone joined it to by hand.
	age := func() string {
		t.Helper()
		pw, err := e.sharedAdminPassword(ctx)
		if err != nil {
			t.Fatal(err)
		}
		docker("rm", "-f", SharedPGName)
		docker("run", "-d", "--name", SharedPGName, "--network", SharedPGNetwork, "--restart", "unless-stopped", "--stop-timeout", "30",
			"--label", LabelManaged+"=true", "--label", LabelKind+"=shared-postgres", "--memory", "512m",
			"-v", sharedPGVolume+":"+spec.PostgresDataDir(spec.SharedPostgresVersion), "-e", "POSTGRES_PASSWORD="+pw,
			"--health-cmd", "pg_isready -h 127.0.0.1 -U postgres", "--health-interval", "2s", "--health-retries", "60",
			sharedPGImage(), "postgres", "-c", "max_connections=400")
		for _, env := range envs {
			docker("network", "connect", "--alias", spec.SharedPostgresHost, envNetwork(env.ID), SharedPGName)
		}
		for docker("inspect", "-f", "{{.State.Health.Status}}", SharedPGName) != "healthy" {
			time.Sleep(200 * time.Millisecond)
		}
		if !e.SharedPGOutdated(ctx) {
			t.Fatal("an old server doesn't count as outdated")
		}
		return id()
	}
	old := age()

	// A deploy leaves it alone: the other databases would be cut off.
	runOp(t, runner, st, svcs[0].ID, func(ctx context.Context, rep *ops.Reporter) error {
		return e.Deploy(ctx, rep, svcs[0], svcs[0].Spec, 1)
	})
	if id() != old {
		t.Fatal("a deploy replaced the server")
	}
	// So does a dump under way.
	sharedPGUse.RLock()
	op, _ := refresh()
	sharedPGUse.RUnlock()
	if op.State != "failed" || op.Error != ErrSharedPGBusy.Error() || id() != old {
		t.Fatalf("during a dump: %s %s", op.State, op.Error)
	}
	works("while it was in use")

	if op, _ = refresh(); op.State != "succeeded" || id() == old || e.SharedPGOutdated(ctx) {
		t.Fatalf("replace: %s %s", op.State, op.Error)
	}
	works("after it was replaced")
	if got := docker("inspect", "-f", "{{.Config.Healthcheck.Interval}} {{.HostConfig.Memory}} {{.HostConfig.RestartPolicy.Name}}", SharedPGName); got != "30s 536870912 unless-stopped" {
		t.Errorf("new container: %s", got)
	}
	now := id()
	if op, _ = refresh(); op.State != "succeeded" || id() != now {
		t.Fatalf("a second time: %s %s", op.State, op.Error)
	}

	// Cut short, at each point where it can be.
	next := func() { docker("create", "--name", sharedPGNext, sharedPGImage()) }
	for _, c := range []struct {
		name string
		cut  func()
		same bool // the old container has to come back
	}{
		{"before the stop", next, true},
		{"after the stop", func() { next(); docker("stop", SharedPGName) }, true},
		{"between the renames", func() { next(); docker("stop", SharedPGName); docker("rename", SharedPGName, sharedPGOld) }, true},
		{"before the new one started", func() {
			docker("stop", SharedPGName)
			docker("rename", SharedPGName, sharedPGOld)
			docker("create", "--name", SharedPGName, "--network", SharedPGNetwork, "-v", sharedPGVolume+":"+spec.PostgresDataDir(spec.SharedPostgresVersion), sharedPGImage())
			for _, env := range envs {
				docker("network", "connect", "--alias", spec.SharedPostgresHost, envNetwork(env.ID), SharedPGName)
			}
		}, false},
		{"with a new one that can't start", func() {
			docker("stop", SharedPGName)
			docker("rename", SharedPGName, sharedPGOld)
			docker("create", "--name", SharedPGName, sharedPGImage(), "postgres", "-c", "nonsense=1")
		}, true},
	} {
		was := id()
		c.cut()
		if !e.SharedPGUnfinished(ctx) {
			t.Fatalf("%s: not noticed", c.name)
		}
		run(e.MendSharedPG)
		if (id() == was) != c.same {
			t.Errorf("%s: the wrong container runs", c.name)
		}
		works(c.name)
	}

	// The new container doesn't start: the old one serves again.
	old = age()
	beforeSwap = func(cfg *container.Config) { cfg.Cmd = []string{"postgres", "-c", "nonsense=1"} }
	t.Cleanup(func() { beforeSwap = nil })
	op, log := refresh()
	if op.State != "failed" || !strings.Contains(op.Error, "the old one runs again") || id() != old {
		t.Fatalf("broken container: %s %s\n%s", op.State, op.Error, log)
	}
	works("after a failure")
	if in, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{}); err != nil || !in.Container.State.Running {
		t.Fatalf("%v", err)
	}
}
