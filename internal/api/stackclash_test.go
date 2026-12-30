package api

import "testing"

// Two stacks that Docker would take for one are refused when they are made.
func TestStackNamesThatClash(t *testing.T) {
	f := fullServer(t)
	stack := map[string]any{"kind": "compose", "compose": map[string]any{"inline": "services:\n  web:\n    image: nginx\n"}}
	own := map[string]any{"kind": "compose", "compose": map[string]any{"inline": "services:\n  web:\n    image: nginx\n", "project": "elsewhere"}}
	add := func(status int, project, env string, sp map[string]any) {
		t.Helper()
		f.want(status, "POST", "/api/v1/services", map[string]any{"project": project, "environment": env, "name": "app", "spec": sp}, nil)
	}
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "shop-eu"}, nil)
	var p struct{ ID string }
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "shop"}, &p)
	f.want(201, "POST", "/api/v1/projects/"+p.ID+"/environments", map[string]any{"name": "eu-production"}, nil)
	add(201, "shop", "eu-production", stack)
	add(409, "shop-eu", "production", stack)
	add(201, "shop-eu", "production", own)
	add(201, "shop", "production", stack)
}
