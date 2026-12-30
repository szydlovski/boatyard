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

	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

type sharedBench struct {
	*testing.T
	e      *Engine
	st     *store.Store
	runner *ops.Runner
	svcs   []store.Service
}

func (b *sharedBench) docker(args ...string) string {
	b.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		b.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (b *sharedBench) psql(s store.Service, sql string) string {
	b.Helper()
	d := s.Spec.Database
	return b.docker("run", "--rm", "--network", envNetwork(s.EnvID), "postgres:18-alpine", "psql",
		"postgres://"+d.User+":"+d.Password+"@"+spec.SharedPostgresHost+":5432/"+d.Database, "-qAt", "-v", "ON_ERROR_STOP=1", "-c", sql)
}

func (b *sharedBench) run(job ops.Job) (store.Operation, string) {
	b.Helper()
	op, err := b.runner.Start(b.Context(), ops.Request{Kind: "upgrade database", Target: "Shared Postgres", Lock: "shared"}, job)
	if err != nil {
		b.Fatal(err)
	}
	b.runner.Wait()
	op, _ = b.st.Op(b.Context(), op.ID)
	lines, _ := b.st.Logs(b.Context(), op.ID, 0)
	var log []string
	for _, l := range lines {
		log = append(log, l.Line)
	}
	b.Log(op.State + "\n" + strings.Join(log, "\n"))
	return op, strings.Join(log, "\n")
}

// serves checks that every database answers on a major version with its own
// rows, and that nothing of an upgrade is left lying around.
func (b *sharedBench) serves(when, major, rows string) {
	b.Helper()
	for _, s := range b.svcs {
		if got := b.psql(s, "SELECT split_part(version(), '.', 1) || ' ' || (SELECT string_agg(t, ',' ORDER BY id) FROM notes)"); got != "PostgreSQL "+major+" "+s.Name+rows {
			b.Fatalf("%s: %s has %q", when, s.Name, got)
		}
	}
	if b.e.SharedPGUnfinished(b.Context()) {
		b.Fatalf("%s: an upgrade is unfinished", when)
	}
	if got := b.docker("ps", "-a", "--format", "{{.Names}}", "--filter", "name="+SharedPGName); got != SharedPGName {
		b.Fatalf("%s: containers %q", when, got)
	}
}

// newSharedBench has two shared databases in two environments, on a server
// that an older Boatyard made with the image.
func newSharedBench(t *testing.T, image_, dir string) *sharedBench {
	e := dockerEngine(t)
	if exec.Command("docker", "container", "inspect", SharedPGName).Run() == nil {
		t.Skip("a boatyard-postgres already runs on this Docker; not touching it")
	}
	image(t, image_)
	image(t, "postgres:18-alpine")
	b := &sharedBench{T: t, e: e, st: e.st, runner: ops.NewRunner(e.st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))}
	ctx := t.Context()
	p, err := b.st.CreateProject(ctx, "shared")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := b.st.Environments(ctx, p.ID)
	staging, err := b.st.CreateEnvironment(ctx, p.ID, "staging")
	if err != nil {
		t.Fatal(err)
	}
	envs = append(envs, staging)
	t.Cleanup(func() {
		if ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "name="+SharedPGName).Output(); len(ids) > 0 {
			_ = exec.Command("docker", append([]string{"rm", "-f", "-v"}, strings.Fields(string(ids))...)...).Run()
		}
		if vols, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "name="+sharedPGVolume).Output(); len(vols) > 0 {
			_ = exec.Command("docker", append([]string{"volume", "rm", "-f"}, strings.Fields(string(vols))...)...).Run()
		}
		for _, env := range envs {
			_ = exec.Command("docker", "network", "rm", envNetwork(env.ID)).Run()
		}
		_ = exec.Command("docker", "network", "rm", SharedPGNetwork).Run()
	})
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b.docker("network", "create", SharedPGNetwork)
	b.docker("run", "-d", "--name", SharedPGName, "--network", SharedPGNetwork, "--memory", "512m", "--restart", "unless-stopped", "-v", sharedPGVolume+":"+dir,
		"-e", "POSTGRES_PASSWORD="+pw, "-e", "POSTGRES_INITDB_ARGS="+map[bool]string{true: sharedPGInit}[dir != "/var/lib/postgresql/data"],
		"--health-cmd", "pg_isready -h 127.0.0.1 -U postgres", "--health-interval", "1s", "--health-retries", "60",
		image_, "postgres", "-c", "max_connections=400")
	for b.docker("inspect", "-f", "{{.State.Health.Status}}", SharedPGName) != "healthy" {
		time.Sleep(200 * time.Millisecond)
	}
	for i, env := range envs {
		name := []string{"one", "two"}[i]
		sp := &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true, Password: "pw-" + name}}
		sp.Normalize(name)
		s, err := b.st.CreateService(ctx, env.ID, name, "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		runOp(t, b.runner, b.st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, 1) })
		b.svcs = append(b.svcs, s)
		b.psql(s, "CREATE TABLE notes(id serial PRIMARY KEY, t text UNIQUE); INSERT INTO notes(t) VALUES ('"+name+"')")
	}
	return b
}

func (b *sharedBench) state(op store.Operation, want string) {
	b.Helper()
	if op.State != want {
		b.Fatalf("the operation ended as %s, not %s", op.State, want)
	}
}

// The shared server goes from 17 to 18 with everything on it, and back. When
// the copy is bad, the new version doesn't start, or Boatyard ends at any
// point in between, every database is served again.
func TestE2ESharedPostgresUpgrade(t *testing.T) {
	b := newSharedBench(t, "postgres:17-alpine", "/var/lib/postgresql/data")
	e, ctx := b.e, t.Context()
	volumes := func() int {
		return len(strings.Fields(b.docker("volume", "ls", "-q", "--filter", "name="+sharedPGVolume)))
	}
	b.serves("before", "17", "")
	if got := e.SharedPGNewer(ctx); got != spec.SharedPostgresVersion {
		t.Fatalf("offers %q", got)
	}

	// Another operation uses it: nothing stops.
	sharedPGUse.RLock()
	op, log := b.run(e.UpgradeSharedPG)
	sharedPGUse.RUnlock()
	b.state(op, "failed")
	if !strings.Contains(log+op.Error, ErrSharedPGBusy.Error()) || strings.Contains(log, "are away") {
		t.Fatal("it went on while a backup ran")
	}
	b.serves("while busy", "17", "")

	// A copy with a row less.
	afterCopy = func(ctx context.Context, to dbEnd) {
		if _, err := to.lines(ctx, pgEnv(to.d, b.svcs[0].Spec.Database.Database), "DELETE FROM notes;", pgQuery); err != nil {
			t.Error(err)
		}
	}
	op, _ = b.run(e.UpgradeSharedPG)
	afterCopy = nil
	b.state(op, "failed")
	b.serves("after a bad copy", "17", "")
	if n := volumes(); n != 1 {
		t.Fatalf("a bad copy left %d volumes", n)
	}

	// The new version doesn't start in the end.
	tried := 0
	beforeSwap = func(c *container.Config) { tried++; c.Cmd = []string{"postgres", "-c", "nonsense=1"} }
	op, _ = b.run(e.UpgradeSharedPG)
	beforeSwap = nil
	b.state(op, "failed")
	if tried != 1 {
		t.Fatal("it never got to the switch")
	}
	b.serves("after a failed start", "17", "")
	for _, k := range e.SharedPGCopies(ctx) {
		if err := e.DropKept(ctx, SharedPGMeshID, k.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n := volumes(); n != 1 {
		t.Fatalf("%d volumes are left", n)
	}

	// A login that is closed stays closed.
	closed := b.svcs[1]
	b.run(func(ctx context.Context, rep *ops.Reporter) error { return e.Stop(ctx, rep, closed, closed.Spec) })
	op, _ = b.run(e.UpgradeSharedPG)
	b.state(op, "succeeded")
	if out, _ := e.sharedSQL(ctx, "SELECT rolcanlogin || ' ' || rolconnlimit FROM pg_roles WHERE rolname = :'u';", map[string]string{"u": closed.Spec.Database.User}); strings.TrimSpace(out) != "false 20" {
		t.Fatalf("the closed login: %q", out)
	}
	b.run(func(ctx context.Context, rep *ops.Reporter) error { return e.Start(ctx, rep, closed, closed.Spec) })
	b.serves("upgraded", "18", "")
	if got := e.SharedPGNewer(ctx); got != "" {
		t.Fatalf("still offers %q", got)
	}
	if got := b.docker("inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.RestartPolicy.Name}}", SharedPGName); got != "536870912 unless-stopped" {
		t.Errorf("limits %s", got)
	}
	// Its logins are kept out of the built-in databases and each other's.
	d := b.svcs[0].Spec.Database
	for _, db := range []string{"postgres", "template1", closed.Spec.Database.Database} {
		if out, err := exec.Command("docker", "run", "--rm", "--network", envNetwork(b.svcs[0].EnvID), "postgres:18-alpine", "psql",
			"postgres://"+d.User+":"+d.Password+"@"+spec.SharedPostgresHost+":5432/"+db, "-c", "SELECT 1").CombinedOutput(); err == nil || !strings.Contains(string(out), "permission denied") {
			t.Errorf("reaches %s: %s", db, out)
		}
	}
	// New shared databases work, and so does a lost container.
	b.docker("rm", "-f", "-v", SharedPGName)
	runOp(t, b.runner, b.st, b.svcs[0].ID, func(ctx context.Context, rep *ops.Reporter) error {
		return e.Deploy(ctx, rep, b.svcs[0], b.svcs[0].Spec, 1)
	})
	runOp(t, b.runner, b.st, closed.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, closed, closed.Spec, 1) })
	b.serves("with a new container", "18", "")

	// Back to the old copy, and forward to the newer data again.
	for _, s := range b.svcs {
		b.psql(s, "INSERT INTO notes(t) VALUES ('later')")
	}
	for _, step := range []struct{ major, rows string }{{"17", ""}, {"18", ",later"}} {
		kept := e.SharedPGCopies(ctx)
		if len(kept) != 1 {
			t.Fatalf("kept %+v", kept)
		}
		op, _ = b.run(func(ctx context.Context, rep *ops.Reporter) error { return e.SharedPGBack(ctx, rep, kept[0].ID) })
		b.state(op, "succeeded")
		b.serves("on the copy of "+step.major, step.major, step.rows)
	}
	kept := e.SharedPGCopies(ctx)[0]
	now, _ := e.sharedPGData(ctx)
	if kept.Volumes[0] == now {
		t.Fatal("the data in use is listed as an old copy")
	}
	e.ExpireKept(ctx, time.Now().Add(KeepFor+time.Hour))
	if n := volumes(); n != 1 || len(e.SharedPGCopies(ctx)) != 0 {
		t.Fatalf("%d volumes after the week", n)
	}
	b.serves("after the week", "18", ",later")
}

// Boatyard ends at any point of an upgrade. A panic stands in for that: it
// skips the tidying of an upgrade that fails.
func TestE2ESharedPostgresUpgradeKilled(t *testing.T) {
	b := newSharedBench(t, "postgres:17-alpine", "/var/lib/postgresql/data")
	e, ctx := b.e, t.Context()
	t.Cleanup(func() { afterCopy, beforeSwap = nil, nil })
	kill := func() sharedPGMove {
		t.Helper()
		op, _ := b.run(e.UpgradeSharedPG)
		afterCopy, beforeSwap = nil, nil
		b.state(op, "failed")
		u, ok := e.sharedPGUpgrade(ctx)
		if !ok || !e.SharedPGUnfinished(ctx) {
			t.Fatal("nothing is written down")
		}
		return u
	}
	mended := func(when, major string) {
		t.Helper()
		op, _ := b.run(e.MendSharedPG)
		b.state(op, "succeeded")
		b.serves("killed "+when, major, "")
	}
	atCopy := func() { afterCopy = func(context.Context, dbEnd) { panic("killed") } }
	atSwap := func() { beforeSwap = func(*container.Config) { panic("killed") } }

	atCopy()
	if u := kill(); u.Copied {
		t.Fatal("counts as copied before it was compared")
	}
	mended("while copying", "17")
	if n := len(e.SharedPGCopies(ctx)); n != 0 {
		t.Fatalf("half a copy is kept: %d", n)
	}

	atSwap()
	kill()
	mended("before the switch", "17")

	// A deploy comes first: it must not start anything next to it.
	atSwap()
	kill()
	s := b.svcs[0]
	runOp(t, b.runner, b.st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, 1) })
	b.serves("killed, then a deploy", "17", "")

	// The new container is in place but hasn't started.
	atSwap()
	u := kill()
	b.docker("rename", SharedPGName, sharedPGOld)
	b.docker("create", "--name", SharedPGName, "--network", SharedPGNetwork, "-v", u.To+":"+spec.PostgresDataDir(u.ToVersion),
		"--health-cmd", "pg_isready -h 127.0.0.1 -U postgres", "--health-interval", "1s", "postgres:"+u.ToVersion)
	for _, s := range b.svcs {
		b.docker("network", "connect", "--alias", spec.SharedPostgresHost, envNetwork(s.EnvID), SharedPGName)
	}
	mended("after the switch", "18")
	if got := e.SharedPostgres(ctx); got.Version != spec.SharedPostgresVersion {
		t.Fatalf("status %+v", got)
	}
}

// New data in an old image of the same version, then a newer image with
// another version of ICU: its indexes are built again, and new databases can
// be made.
func TestE2ESharedPostgresNewerICU(t *testing.T) {
	b := newSharedBench(t, "postgres:18-alpine3.23", spec.PostgresDataDir("18-alpine"))
	e, ctx := b.e, t.Context()
	s := b.svcs[0]
	b.psql(s, "CREATE TABLE letters(id int, t text); INSERT INTO letters SELECT i, 'a'||chr(i)||'b' FROM generate_series(161, 70000) i WHERE i NOT BETWEEN 55296 AND 57343; CREATE INDEX ON letters(t)")
	lost := func() string {
		t.Helper()
		// Warnings about the mismatch come first.
		return lastLine(b.psql(s, "SET enable_seqscan=off; SET enable_bitmapscan=off; SELECT count(*) FROM generate_series(161, 70000) i WHERE i NOT BETWEEN 55296 AND 57343 AND NOT EXISTS (SELECT 1 FROM letters WHERE t = 'a'||chr(i)||'b' OFFSET 0)"))
	}
	if got := lost(); got != "0" {
		t.Fatalf("%s rows aren't found to begin with", got)
	}
	if err := b.st.SetSetting(ctx, sharedPGVersionKey, []byte("18-alpine")); err != nil {
		t.Fatal(err)
	}
	b.docker("rm", "-f", "-v", SharedPGName)
	_, log := b.run(func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, 1) })
	if !strings.Contains(log, "rebuilt the indexes of "+s.Spec.Database.Database) {
		t.Skip("the current image has the same ICU as the old one: nothing to see")
	}
	if got := lost(); got != "0" {
		t.Fatalf("%s rows aren't found by the index", got)
	}
	op, _ := b.run(func(ctx context.Context, rep *ops.Reporter) error {
		return e.restoreShared(ctx, s.Spec.Database, s.Spec.Database.Database+"_new", true, strings.NewReader(""), io.Discard)
	})
	if strings.Contains(op.Error, "create database") {
		t.Fatalf("no new databases: %s", op.Error)
	}
}
