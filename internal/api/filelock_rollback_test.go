package api

import (
	"context"
	"testing"

	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// TestRollbackKeepsTheFilesSettings: in an environment that follows a
// boatyard.json, a rollback goes back to an earlier build, but the fields
// the file sets stay as the file says. Rolling back to a revision from
// before the file must not bring back settings the file removed.
func TestRollbackKeepsTheFilesSettings(t *testing.T) {
	f := fullServer(t)
	ctx := context.Background()
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"DEBUG": "1"},
			"domains": []map[string]any{{"host": "old.acme.dev", "port": 80}}}}, &c)
	f.waitOp(c.Operation.ID)
	id := c.Service.ID

	// The environment starts following a file, which drops DEBUG's value
	// and the old domain and pins another image.
	v, err := f.st.Service(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetStack(ctx, v.EnvID, &store.Stack{Repo: "acme/web", Branch: "main", Auto: true,
		SyncedAt: "2026-12-13T08:00:00Z", Managed: map[string][]string{"web": {"domains", "env", "image"}}}); err != nil {
		t.Fatal(err)
	}
	fileSpec := *v.Spec
	fileSpec.Image = "nginx:1.27-alpine"
	fileSpec.Env = map[string]string{"DEBUG": "0"}
	fileSpec.Domains = []spec.Domain{{Host: "web.acme.dev", Port: 80}}
	fileSpec.Limits = &spec.Limits{Memory: 256}
	if _, err := f.st.UpdateSpec(ctx, id, 0, "GitHub push", &fileSpec); err != nil {
		t.Fatal(err)
	}

	// Roll back to the revision from before the file.
	f.start("POST", "/api/v1/services/"+id+"/rollback", map[string]any{"revision": 1})
	v, _ = f.st.Service(ctx, id)
	if v.Spec.Env["DEBUG"] != "0" || v.Spec.Image != "nginx:1.27-alpine" ||
		len(v.Spec.Domains) != 1 || v.Spec.Domains[0].Host != "web.acme.dev" {
		t.Errorf("a rollback in a file-managed environment brought back settings the file replaced: image %s env %v domains %v",
			v.Spec.Image, v.Spec.Env, v.Spec.Domains)
	}
	if v.Spec.Limits != nil {
		t.Errorf("fields the file doesn't set roll back as before: limits %+v", v.Spec.Limits)
	}
}

// Tailscale settings can't come from the file, so they change next to it.
func TestTailscaleBesideTheFile(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web",
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"A": "1"}}}, &c)
	id := c.Service.ID
	v, err := f.st.Service(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetStack(context.Background(), v.EnvID, &store.Stack{Repo: "acme/web", Branch: "main",
		SyncedAt: "2026-12-13T08:00:00Z", Managed: map[string][]string{"web": {"env", "image"}}}); err != nil {
		t.Fatal(err)
	}
	put := func(status int, image string, reach ...string) {
		t.Helper()
		sp := map[string]any{"kind": "app", "image": image, "env": map[string]string{"A": "1"}}
		if len(reach) > 0 {
			sp["tailscale"] = map[string]any{"reach": reach}
		}
		f.want(status, "PUT", "/api/v1/services/"+id+"/spec", map[string]any{"spec": sp}, nil)
	}
	put(409, "nginx:latest", "nas:9000")
	put(409, "nginx:latest")
	put(200, "nginx:alpine", "nas:9000")
	if v, _ = f.st.Service(context.Background(), id); v.Spec.Tailscale == nil || v.Spec.Tailscale.Reach[0] != "nas:9000" {
		t.Errorf("not saved: %+v", v.Spec.Tailscale)
	}
	put(200, "nginx:alpine")
}
