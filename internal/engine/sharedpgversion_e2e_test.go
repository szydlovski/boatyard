package engine

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
)

// A shared server made by an older Boatyard, on Postgres 17, stays on 17:
// while it runs, when its container is lost, and in restore drills. New
// servers get a newer version, which can't read its data.
func TestE2ESharedPostgresKeepsItsVersion(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if exec.Command("docker", "container", "inspect", SharedPGName).Run() == nil {
		t.Skip("a boatyard-postgres already runs on this Docker; not touching it")
	}
	const oldImage = "postgres:" + sharedPGLegacy
	image(t, oldImage)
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
	p, err := st.CreateProject(ctx, "older")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	env := envs[0]
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "-v", SharedPGName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", sharedPGVolume).Run()
		_ = exec.Command("docker", "network", "rm", envNetwork(env.ID), SharedPGNetwork).Run()
	})
	version := func(want string) {
		t.Helper()
		if got, err := e.SharedPGVersion(ctx); err != nil || got != want {
			t.Fatalf("version %q %v, want %s", got, err, want)
		}
	}
	version(spec.SharedPostgresVersion) // nothing there yet

	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		t.Fatal(err)
	}
	docker("network", "create", SharedPGNetwork)
	docker("run", "-d", "--name", SharedPGName, "--network", SharedPGNetwork,
		"-v", sharedPGVolume+":/var/lib/postgresql/data", "-e", "POSTGRES_PASSWORD="+pw,
		"--health-cmd", "pg_isready -h 127.0.0.1 -U postgres", "--health-interval", "1s", "--health-retries", "60",
		oldImage, "postgres", "-c", "max_connections=400")
	for docker("inspect", "-f", "{{.State.Health.Status}}", SharedPGName) != "healthy" {
		time.Sleep(200 * time.Millisecond)
	}
	version(sharedPGLegacy)

	// The saved settings name the new version, as those of a database do
	// that was created before there was a server.
	sp := &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true, Password: "pw"}}
	sp.Normalize("db")
	s, err := st.CreateService(ctx, env.ID, "db", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	d := s.Spec.Database
	deploy := func() {
		t.Helper()
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, 1) })
	}
	psql := func(sql string) string {
		t.Helper()
		return docker("run", "--rm", "--network", envNetwork(env.ID), oldImage, "psql",
			"postgres://"+d.User+":"+d.Password+"@"+spec.SharedPostgresHost+":5432/"+d.Database, "-qAt", "-v", "ON_ERROR_STOP=1", "-c", sql)
	}
	deploy()
	psql("CREATE TABLE notes(t text); INSERT INTO notes VALUES ('kept')")
	if v, _ := st.Service(ctx, s.ID); v.LiveImage != sharedImage+sharedPGLegacy {
		t.Errorf("deployed as %q", v.LiveImage)
	}

	// The container is lost: 17 starts on the data of 17.
	docker("rm", "-f", SharedPGName)
	version(sharedPGLegacy)
	deploy()
	if got := psql("SELECT t || ' on ' || split_part(version(), '.', 1) FROM notes"); got != "kept on PostgreSQL 17" {
		t.Fatalf("with a new container: %q", got)
	}
	if got := e.SharedPostgres(ctx); got.Version != sharedPGLegacy {
		t.Errorf("status %+v", got)
	}

	// A drill restores on the server's version, not the settings'.
	var dump, log bytes.Buffer
	if err := e.DumpDatabase(ctx, s.ID, d, d.Database, &dump); err != nil {
		t.Fatal(err)
	}
	res, err := e.DrillDatabase(ctx, d, &dump, &log)
	if err != nil || res.Tables != 1 || !strings.Contains(log.String(), "("+oldImage+")") {
		t.Fatalf("drill: %+v %v\n%s", res, err, log.String())
	}
}
