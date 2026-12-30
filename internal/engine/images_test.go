package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	dockerimage "github.com/moby/moby/api/types/image"

	"boatyard/internal/spec"
	"boatyard/internal/store"
)

func TestImageRef(t *testing.T) {
	sha := "sha256:" + strings.Repeat("a", 64)
	for in, want := range map[string]string{
		"nginx":                           "nginx:latest",
		"docker.io/library/nginx:1":       "nginx:1",
		"ghcr.io/acme/web:v2":             "ghcr.io/acme/web:v2",
		"127.0.0.1:5000/x":                "127.0.0.1:5000/x:latest",
		"postgres:17@" + sha:              "postgres@" + sha,
		"${{env.IMAGE}}":                  "",
		"":                                "",
		"docker.io/timberio/vector:0.1-a": "timberio/vector:0.1-a",
	} {
		if got := imageRef(in); got != want {
			t.Errorf("imageRef(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCacheLimit(t *testing.T) {
	const gb = 1 << 30
	for total, want := range map[uint64]int64{0: 5 * gb, 10 * gb: 2 * gb, 42 * gb: int64(uint64(42*gb) / 10), 1000 * gb: 20 * gb} {
		if got := cacheLimit(total); got != want {
			t.Errorf("a disk of %d GB: %d, want %d", total/gb, got, want)
		}
	}
}

func TestParseDF(t *testing.T) {
	head := "Filesystem           1024-blocks    Used Available Capacity Mounted on\n"
	if used, total, ok := parseDF(head + "overlay               42000000  30000000  10000000  75% /\n"); !ok || used != 30000000<<10 || total != 40000000<<10 {
		t.Errorf("%d %d %v", used, total, ok)
	}
	for _, bad := range []string{"", head, head + "overlay ? ? ? 0% /"} {
		if _, _, ok := parseDF(bad); ok {
			t.Errorf("%q was read", bad)
		}
	}
}

// deployed makes a service that ran images, oldest first.
func deployed(t *testing.T, st *store.Store, envID, name string, images ...string) store.Service {
	t.Helper()
	ctx := context.Background()
	var s store.Service
	for i, im := range images {
		sp := &spec.Service{Kind: spec.KindApp, Image: im}
		sp.Upgrade()
		var err error
		if i == 0 {
			s, err = st.CreateService(ctx, envID, name, "test", sp)
		} else {
			s, err = st.UpdateSpec(ctx, s.ID, 0, "test", sp)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := st.MarkDeployed(ctx, s.ID, s.Revision, im); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestWhichImagesGo(t *testing.T) {
	e, st := testEngine(t, Config{CaddyImage: "caddy:2"})
	ctx := context.Background()
	p, err := st.CreateProject(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	deployed(t, st, envs[0].ID, "web", "acme/web:1", "acme/web:2", "acme/web:3", "acme/web:4", "acme/web:3", "acme/web:5")
	far := deployed(t, st, envs[0].ID, "far", "acme/far:1", "acme/far:2")
	farSpec := &spec.Service{Kind: spec.KindApp, Image: "acme/far:2", Server: "node2"}
	farSpec.Upgrade()
	if _, err := st.UpdateSpec(ctx, far.ID, 0, "test", farSpec); err != nil {
		t.Fatal(err)
	}
	e.placed[far.ID] = "srv_2"
	e.fleet = &oneDockerFleet{}
	if _, err := st.CreateServer(ctx, "node2", "hash"); err != nil {
		t.Fatal(err)
	}
	stack := deployed(t, st, envs[0].ID, "stack", "unused")

	old := time.Now().Add(-48 * time.Hour)
	note := func(server, service, ref string, at time.Time) {
		e.editNoted(ctx, func(all []notedImage) []notedImage {
			return mergeNoted(all, []notedImage{{Server: server, Service: service, Ref: ref, At: at}})
		})
	}
	note("", "", "caddy:2", old)                                               // Boatyard's own
	note("", "", "vector:1", old)                                              // downloaded once, nobody's now
	note("", "", "vector:2", time.Now())                                       // a deploy may be about to start it
	note("srv_2", "", "elsewhere:1", old)                                      // downloaded, but on another server
	for i, ref := range []string{"app:1", "app:2", "app:3", "app:4", "db:1"} { // a stack's
		note("", stack.ID, ref, old.Add(time.Duration(i)*time.Hour))
	}
	note("", "", "acme/far:1", old)         // the service was here once, and moved
	note("", "svc_gone", "app-gone:1", old) // of a deleted stack

	names := []string{"acme/web:1", "acme/web:2", "acme/web:3", "acme/web:4", "acme/web:5", "caddy:2", "vector:1", "vector:2", "elsewhere:1",
		"app:1", "app:2", "app:3", "app:4", "db:1", "app-gone:1", "somebody:1", "acme/far:1", "acme/far:2"}
	var list []dockerimage.Summary
	for _, n := range names {
		list = append(list, dockerimage.Summary{ID: "id-" + n, RepoTags: []string{n}, Containers: -1})
	}
	list = append(list,
		dockerimage.Summary{ID: "id-pinned", RepoDigests: []string{"acme/web@sha256:" + strings.Repeat("a", 64)}},
		dockerimage.Summary{ID: "id-dangling", RepoTags: []string{"<none>:<none>"}},
		// It has a name that isn't Boatyard's too: only Boatyard's goes.
		dockerimage.Summary{ID: "id-two", RepoTags: []string{"vector:0", "mine:1"}})
	note("", "", "vector:0", old)

	svcs, err := st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := e.imageHistory(ctx, svcs, 2)
	if err != nil {
		t.Fatal(err)
	}
	// app:1 still runs, under its id only.
	got := judge(list, map[string][]string{"id-app:1": {"acme.production.stack"}}, map[string]bool{"id-dangling": true}, h, 2)
	state, remove := map[string]string{}, []string{}
	for _, j := range got {
		state[strings.TrimPrefix(j.ID, "id-")] = j.state
		remove = append(remove, j.remove...)
	}
	slices.Sort(remove)
	if want := []string{"acme/far:1", "acme/web:1", "acme/web:2", "app-gone:1", "vector:0", "vector:1"}; !slices.Equal(remove, want) {
		t.Errorf("removing %v, want %v", remove, want)
	}
	for id, want := range map[string]string{"acme/web:5": ImageKept, "acme/web:3": ImageKept, "acme/web:4": ImageKept, "acme/web:1": ImageRemovable,
		"app:1": ImageUsed, "app:2": ImageKept, "caddy:2": ImageKept, "vector:2": ImageKept, "elsewhere:1": ImageOther, "somebody:1": ImageOther, "acme/far:2": ImageOther,
		"pinned": ImageOther, "dangling": ImageRemovable, "two": ImageOther} {
		if state[id] != want {
			t.Errorf("%s is %s, want %s", id, state[id], want)
		}
	}

	// Notes of images that are gone go too, unless they are fresh.
	e.forgetImages(ctx, []dockerimage.Summary{{RepoTags: []string{"app:4"}}})
	var left []string
	for _, n := range e.notedImages(ctx) {
		left = append(left, n.Ref)
	}
	slices.Sort(left)
	if want := []string{"app:4", "vector:2"}; !slices.Equal(left, want) { // server srv_2 doesn't exist
		t.Errorf("noted still: %v, want %v", left, want)
	}
}
