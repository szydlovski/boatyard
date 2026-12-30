package engine

import (
	"context"
	"strings"
	"testing"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

const oneVolume = `services:
  db:
    image: redis:7-alpine
    command: ["sleep", "100000"]
    stop_grace_period: 1s
    volumes: ["data:/data"]
volumes: {data: {}}
`

// Two stacks whose names join into the same text: the second isn't
// deployed, and deleting it, or one of a pair from before that rule, leaves
// the other alone.
func TestE2EStacksWithOneProject(t *testing.T) {
	image(t, "redis:7-alpine")
	ctx := context.Background()
	b := openBench(t, t.TempDir(), "clash")
	eu, err := b.e.st.CreateEnvironment(ctx, b.env.ProjectID, "eu-production")
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.e.st.CreateProject(ctx, "clash-eu")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := b.e.st.Environments(ctx, p.ID)
	b.env = eu
	one := b.addStack("app", oneVolume)
	docker(t, "exec", composeProject(one)+"-db-1", "sh", "-c", "echo mine > /data/f")
	there := func(when string) {
		t.Helper()
		if got := docker(t, "exec", composeProject(one)+"-db-1", "cat", "/data/f"); got != "mine" {
			t.Errorf("%s: %q", when, got)
		}
	}
	two, err := b.e.st.CreateService(ctx, envs[0].ID, "app", "test", &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: oneVolume}})
	if err != nil {
		t.Fatal(err)
	}
	if composeProject(one) != composeProject(two) {
		t.Fatal("the names don't clash")
	}
	op, _ := b.op(two.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Deploy(ctx, rep, two, two.Spec, two.Revision)
	})
	if op.State != "failed" || !strings.Contains(op.Error, "clash.eu-production.app") {
		t.Errorf("deployed next to the other: %s %s", op.State, op.Error)
	}
	there("after the second's deploy")
	remove := func(s store.Service) {
		t.Helper()
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return b.e.Remove(ctx, rep, s, s.Spec, true, false)
		})
	}
	remove(two)
	there("after the second is deleted, never deployed")
	if err := b.e.st.MarkDeployed(ctx, two.ID, 1, ""); err != nil { // as an older version did
		t.Fatal(err)
	}
	remove(b.now(two))
	there("after the second is deleted")
	b.must(one.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Deploy(ctx, rep, b.now(one), one.Spec, one.Revision)
	})
	there("deployed again")
	if err := b.e.st.DeleteService(ctx, two.ID); err != nil {
		t.Fatal(err)
	}
	project := composeProject(one)
	remove(b.now(one))
	if got := docker(t, "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+project); got != "" {
		t.Errorf("alone, it leaves %s", got)
	}
}

// What a failed deploy of an older version left, a replacement next to the
// container it was for, never starts: both would run on the same data.
func TestE2EStackStartsOnce(t *testing.T) {
	image(t, "redis:7-alpine")
	b := openBench(t, t.TempDir(), "once")
	s := b.addStack("app", oneVolume)
	proj := composeProject(s)
	old := docker(t, "ps", "-q", "--no-trunc", "--filter", "label=com.docker.compose.project="+proj)
	leave := func() {
		t.Helper()
		docker(t, "create", "--name", "once_"+proj+"-db-1", "--label", "com.docker.compose.project="+proj, "--label", composeServiceLabel+"=db",
			"--label", "com.docker.compose.container-number=1", "--label", "com.docker.compose.oneoff=False", "-v", proj+"_data:/data", "redis:7-alpine", "sleep", "100000")
	}
	only := func(what string) {
		t.Helper()
		if got := docker(t, "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project="+proj); got != old {
			t.Errorf("after a %s: %s, not only %s", what, got, old)
		}
		if got := docker(t, "inspect", "-f", "{{.State.Running}}", old); got != "true" {
			t.Errorf("after a %s it runs: %s", what, got)
		}
	}
	docker(t, "stop", "-t", "1", old)
	leave()
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.composeRun(ctx, rep, b.now(s), "start") })
	only("start")
	docker(t, "stop", "-t", "1", old)
	leave()
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.composeRun(ctx, rep, b.now(s), "restart")
	})
	only("restart")
	docker(t, "stop", "-t", "1", old)
	leave()
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Deploy(ctx, rep, b.now(s), s.Spec, s.Revision)
	})
	if got := docker(t, "ps", "-a", "--filter", "label=com.docker.compose.project="+proj, "--format", "{{.State}}"); got != "running" {
		t.Errorf("after a deploy: %s", got)
	}
}
