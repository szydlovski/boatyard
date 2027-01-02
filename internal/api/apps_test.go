package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"boatyard/internal/routetest"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// appsT drives apps files against a full server.
type appsT struct {
	*testing.T
	f *full
}

func newAppsT(t *testing.T) *appsT { return &appsT{t, fullServer(t)} }

// file writes an apps file with these apps.
func appsText(apps string) string {
	return `{"id":"main","panel":"example.com","apps":{` + apps + `}}`
}

func (a *appsT) plan(apps string, adopt ...string) appsPlan {
	a.Helper()
	var p appsPlan
	a.f.want(200, "POST", "/api/v1/apps/plan", map[string]any{"file": appsText(apps), "adopt": adopt}, &p)
	return p
}

// good plans and wants no problems.
func (a *appsT) good(apps string, adopt ...string) appsPlan {
	a.Helper()
	p := a.plan(apps, adopt...)
	if len(p.Problems) > 0 || p.Number == 0 {
		a.Fatalf("problems: %q", p.Problems)
	}
	return p
}

// bad plans and wants a problem that says each of these.
func (a *appsT) bad(apps string, says ...string) appsPlan {
	a.Helper()
	p := a.plan(apps)
	all := strings.Join(p.Problems, "\n")
	if p.Number != 0 {
		a.Fatalf("it has a number, and problems %q", all)
	}
	for _, s := range says {
		if !strings.Contains(all, s) {
			a.Fatalf("no %q in %s", s, all)
		}
	}
	return p
}

// apply plans, applies and waits for the deploys.
func (a *appsT) apply(apps string, adopt ...string) map[string]appOutcome {
	a.Helper()
	p := a.good(apps, adopt...)
	return a.applyN(apps, p.Number)
}

func (a *appsT) applyN(apps string, n int) map[string]appOutcome {
	a.Helper()
	var run store.AppRun
	a.f.want(200, "POST", "/api/v1/apps/apply", map[string]any{"file": appsText(apps), "preview": n}, &run)
	for end := time.Now().Add(20 * time.Second); run.State == store.RunDeploying; {
		if time.Now().After(end) {
			a.Fatal("still deploying")
		}
		time.Sleep(20 * time.Millisecond)
		a.f.want(200, "GET", fmt.Sprintf("/api/v1/apps/runs/%d", n), nil, &run)
	}
	var out []appOutcome
	_ = json.Unmarshal(run.Result, &out)
	by := map[string]appOutcome{}
	for _, o := range out {
		by[o.Service] = o
	}
	return by
}

func (a *appsT) get(path string) store.Service {
	a.Helper()
	p := strings.Split(path, ".")
	v, err := a.f.st.ServiceByPath(a.Context(), p[0], p[1], p[2])
	if err != nil {
		a.Fatalf("%s: %v", path, err)
	}
	return v
}

func action(t *testing.T, p appsPlan, key, want string) appChange {
	t.Helper()
	for _, c := range p.Services {
		if c.key() == key {
			if c.Action != want {
				t.Fatalf("%s: %s, want %s (%+v)", key, c.Action, want, c)
			}
			return c
		}
	}
	t.Fatalf("no %s in %+v", key, p.Services)
	return appChange{}
}

const shop = `"shop":{"project":"acme","inputs":{"KEY":{"generate":true}},"services":{
	"web":{"image":"nginx:1","env":{"KEY":"${{env.KEY}}","DB":"${{db.url}}","MODE":"a"},"domains":[{"host":"shop.test","port":80}],"backups":false},
	"db":{"database":{"engine":"postgres","version":"17"},"backups":{"hour":4}}}}`

func TestAppsCreate(t *testing.T) {
	a := newAppsT(t)
	p := a.good(shop)
	if p.Services[0].Service != "db" || action(t, p, "acme.production.web", "create").Deploy != "deploy" {
		t.Fatalf("%+v", p.Services)
	}
	if _, err := a.f.st.Project(t.Context(), "acme"); err == nil {
		t.Fatal("a preview made the project")
	}
	got := a.applyN(shop, p.Number)
	if got["acme.production.web"].State != "deployed" || got["acme.production.db"].OperationID == "" {
		t.Fatalf("%+v", got)
	}
	web := a.get("acme.production.web")
	if web.Managed == nil || *web.Managed != (store.Managed{File: "main", App: "shop"}) || web.DeployedRevision != 1 {
		t.Fatalf("%+v", web)
	}
	ev, _ := a.f.st.EnvVars(t.Context(), web.EnvID)
	if len(ev.Vars["KEY"]) < 20 {
		t.Fatal("KEY wasn't made")
	}
	c, _ := a.f.s.backups.AppConfig(t.Context())
	if len(c.Policies) != 2 {
		t.Fatalf("%+v", c.Policies)
	}
	// The same file again changes nothing, and keeps the value.
	p = a.good(shop)
	if c := action(t, p, "acme.production.web", "unchanged"); c.Deploy != "" {
		t.Fatalf("%+v", c)
	}
	a.applyN(shop, p.Number)
	if again := a.get("acme.production.web"); again.Revision != 1 {
		t.Fatal("a new revision for nothing")
	}
	// A preview is applied once.
	if e := a.f.want(409, "POST", "/api/v1/apps/apply", map[string]any{"file": appsText(shop), "preview": p.Number}, nil); !strings.Contains(e, "applied already") {
		t.Fatal(e)
	}
}

func TestAppsTakesAwayWhatItSaidBefore(t *testing.T) {
	a := newAppsT(t)
	a.apply(shop)
	web := a.get("acme.production.web")
	// Someone adds a variable the file doesn't name: that is allowed, and stays.
	sp := copySpec(web.Spec)
	sp.Env["EXTRA"] = "mine"
	a.f.want(200, "PUT", "/api/v1/services/"+web.ID+"/spec", map[string]any{"spec": sp}, nil)
	next := strings.Replace(strings.Replace(shop, `,"MODE":"a"`, "", 1), `"domains":[{"host":"shop.test","port":80}],`, `"limits":{"memory":256},`, 1)
	c := action(t, a.good(next), "acme.production.web", "update")
	if c.Deploy != "redeploy" {
		t.Fatalf("%+v", c)
	}
	a.apply(next)
	sp = a.get("acme.production.web").Spec
	if sp.Env["MODE"] != "" || len(sp.Domains) != 0 || sp.Env["EXTRA"] != "mine" || sp.Limits.Memory != 256 {
		t.Fatalf("%+v", sp)
	}
	// Only a route: nothing restarts.
	last := strings.Replace(next, `"limits"`, `"domains":[{"host":"other.test","port":80}],"limits"`, 1)
	if c := action(t, a.good(last), "acme.production.web", "update"); c.Deploy != "routes" {
		t.Fatalf("%+v", c)
	}
	if got := a.apply(last)["acme.production.web"]; got.State != "deployed" {
		t.Fatalf("%+v", got)
	}
	if v := a.get("acme.production.web"); v.Revision != v.DeployedRevision {
		t.Fatalf("%+v", v)
	}
}

func TestAppsLock(t *testing.T) {
	a := newAppsT(t)
	a.apply(shop)
	web := a.get("acme.production.web")
	at := "/api/v1/services/" + web.ID
	locked := func(method, path string, body any) {
		t.Helper()
		if e := a.f.want(409, method, path, body, nil); !strings.Contains(e, `"managed_by_file"`) {
			t.Errorf("%s %s: %s", method, path, e)
		}
	}
	sp := copySpec(web.Spec)
	sp.Env["MODE"] = "b"
	locked("PUT", at+"/spec", map[string]any{"spec": sp})
	sp = copySpec(web.Spec)
	sp.Domains = nil
	locked("PUT", at+"/spec", map[string]any{"spec": sp})
	locked("POST", at+"/rename", map[string]any{"name": "site"})
	locked("DELETE", at, nil)
	locked("DELETE", "/api/v1/projects/acme?services=1", nil)
	locked("POST", at+"/deploy", map[string]any{"image": "nginx:2"})
	locked("POST", at+"/upload-url", map[string]any{})
	locked("PUT", "/api/v1/projects/acme/environments/production/stack", map[string]any{"repo": "acme/web"})
	locked("PUT", "/api/v1/backups/apps/services/"+a.get("acme.production.db").ID, map[string]any{"enabled": true, "all": true, "hour": 5})
	locked("POST", "/api/v1/projects/acme/variables/transfer", map[string]any{"mode": "promote", "names": []string{"MODE"},
		"from": map[string]any{"environment": "production", "service": "web"}, "to": map[string]any{"environment": "production"}})
	// Another service in the same environment is nobody's business.
	other := createService(t, a.f, "other", map[string]any{"kind": "app", "image": "nginx"})
	o := copySpec(other.Spec)
	o.Env = map[string]string{"A": "b"}
	a.f.want(200, "PUT", "/api/v1/services/"+other.ID+"/spec", map[string]any{"spec": o}, nil)
	// What the file can't say stays open: a secret file, host access.
	sp = copySpec(web.Spec)
	sp.Files = []spec.File{{Target: "/run/key", Content: "x", Secret: true}}
	sp.Volumes = []spec.Volume{{Source: "/srv/x", Target: "/x"}}
	a.f.want(200, "PUT", at+"/spec", map[string]any{"spec": sp}, nil)
	a.apply(strings.Replace(shop, `"MODE":"a"`, `"MODE":"c"`, 1))
	now := a.get("acme.production.web").Spec
	if len(now.Files) != 1 || len(now.Volumes) != 1 || now.Env["MODE"] != "c" {
		t.Fatalf("%+v", now)
	}
	// It can deploy and restart as ever.
	a.f.start("POST", at+"/deploy", nil)
}

func TestAppsImageFromDeploys(t *testing.T) {
	a := newAppsT(t)
	app := `"shop":{"project":"acme","services":{"web":{"image":"ghcr.io/acme/web:1","imageTag":"deploy","env":{"A":"1"}}}}`
	a.apply(app)
	web := a.get("acme.production.web")
	at := "/api/v1/services/" + web.ID
	p := a.good(strings.Replace(app, `"1"`, `"2"`, 1))
	a.f.start("POST", at+"/deploy", map[string]any{"image": "ghcr.io/acme/web:2"})
	a.f.want(409, "POST", at+"/deploy", map[string]any{"image": "ghcr.io/acme/other:2"}, nil)
	// That deploy is none of the file's business: its preview still holds.
	a.applyN(strings.Replace(app, `"1"`, `"2"`, 1), p.Number)
	sp := a.get("acme.production.web").Spec
	if sp.Image != "ghcr.io/acme/web:2" || sp.Env["A"] != "2" {
		t.Fatalf("%+v", sp)
	}
	// Going back takes the earlier image, not the earlier settings.
	a.f.start("POST", at+"/rollback", map[string]any{"revision": 1})
	if sp = a.get("acme.production.web").Spec; sp.Image != "ghcr.io/acme/web:1" || sp.Env["A"] != "2" {
		t.Fatalf("%+v", sp)
	}
}

func TestAppsAdopt(t *testing.T) {
	a := newAppsT(t)
	a.f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	createService(t, a.f, "web", map[string]any{"kind": "app", "image": "nginx:1", "env": map[string]string{"TOKEN": "s3cret-value", "URL": "${{db.url}}", "MIXED": "https://x:s3cret-too@${{db.host}}"}, "domains": []any{map[string]any{"host": "a.test", "port": 80}}})
	db := createService(t, a.f, "db", map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17", "database": "orders"}})
	up := createService(t, a.f, "site", map[string]any{"kind": "static", "git": map[string]any{"repo": "upload:waiting"}, "build": map[string]any{"builder": "none"}})
	password := db.Spec.Database.Password

	var ex struct {
		Text  string
		Notes []string
	}
	a.f.want(200, "POST", "/api/v1/apps/export", map[string]any{"id": "main", "panel": "example.com", "apps": map[string][]string{"shop": {"acme.production.web", "acme.production.db", up.ID}}}, &ex)
	if strings.Contains(ex.Text, "s3cret") || strings.Contains(ex.Text, password) || !strings.Contains(strings.Join(ex.Notes, "\n"), "TOKEN") || !strings.Contains(ex.Text, `"source": "upload"`) {
		t.Fatalf("%s %q", ex.Text, ex.Notes)
	}
	var file struct{ Apps map[string]json.RawMessage }
	_ = json.Unmarshal([]byte(ex.Text), &file)
	app := `"shop":` + string(file.Apps["shop"])
	a.bad(app, "managed by hand", "--adopt shop")
	p := a.good(app, "shop")
	for _, n := range []string{"web", "db", "site"} {
		if c := action(t, p, "acme.production."+n, "adopt"); len(c.Changes) != 0 {
			t.Errorf("%s: %+v", n, c.Changes)
		}
	}
	a.apply(app, "shop")
	if v := a.get("acme.production.db"); v.Spec.Database.Password != password || v.Spec.Database.Database != "orders" || v.Managed == nil || v.Revision != 1 {
		t.Fatalf("%+v", v.Spec.Database)
	}
	if v := a.get("acme.production.web"); v.Spec.Env["TOKEN"] != "s3cret-value" {
		t.Fatal("a value set by hand is gone")
	}
	// Another file can't have them, adopted or not.
	var other appsPlan
	a.f.want(200, "POST", "/api/v1/apps/plan", map[string]any{"file": strings.Replace(appsText(app), `"id":"main"`, `"id":"second"`, 1), "adopt": []string{"shop"}}, &other)
	if !strings.Contains(strings.Join(other.Problems, " "), "the apps file main manages it") {
		t.Fatalf("%q", other.Problems)
	}
}

// Plain settings a person names go into an export; nothing else does, and an
// assistant's placeholder can't come back as a value.
func TestAppsExportValues(t *testing.T) {
	a := newAppsT(t)
	a.f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	env := func(port string) map[string]string {
		return map[string]string{"LEVEL": "debug", "PORT": port, "TOKEN": "s3cret-value"}
	}
	createService(t, a.f, "web", map[string]any{"kind": "app", "image": "nginx:1", "env": env("8080")})
	createService(t, a.f, "api", map[string]any{"kind": "app", "git": map[string]any{"repo": "acme/api", "branch": "main"}, "env": env("9090"),
		"build": map[string]any{"args": map[string]string{"MODE": "fast"}, "secrets": map[string]string{"NPM": "s3cret-npm"}}})
	export := func(status int, values ...string) (text, notes string) {
		var ex struct {
			Text  string
			Notes []string
		}
		a.f.want(status, "POST", "/api/v1/apps/export", map[string]any{"id": "main", "panel": "example.com", "values": values,
			"apps": map[string][]string{"shop": {"acme.production.web", "acme.production.api"}}}, &ex)
		return ex.Text, strings.Join(ex.Notes, "\n")
	}
	text, notes := export(200, "LEVEL", "web.PORT", "MODE")
	if strings.Count(text, `"LEVEL": "debug"`) != 2 || !strings.Contains(text, "8080") || strings.Contains(text, "9090") || !strings.Contains(text, `"MODE": "fast"`) ||
		strings.Contains(text, "s3cret") || strings.Contains(notes, "LEVEL") || !strings.Contains(notes, "api: PORT, TOKEN hold") {
		t.Fatalf("%s\n%s", text, notes)
	}
	var file struct{ Apps map[string]json.RawMessage }
	_ = json.Unmarshal([]byte(text), &file)
	app := `"shop":` + string(file.Apps["shop"])
	p := a.good(app, "shop")
	for _, n := range []string{"web", "api"} {
		if c := action(t, p, "acme.production."+n, "adopt"); len(c.Changes) != 0 {
			t.Errorf("%s: %+v", n, c.Changes)
		}
	}
	for _, bad := range []string{"NOPE", "web.MODE", "other.LEVEL", "NPM", "api.NPM"} {
		export(400, bad)
	}
	a.f.want(422, "POST", "/api/v1/apps/plan", map[string]any{"file": appsText(strings.Replace(app, `"debug"`, `"<hidden>"`, 1))}, nil)
}

func TestAppsRename(t *testing.T) {
	a := newAppsT(t)
	a.apply(shop)
	db := a.get("acme.production.db")
	renamed := strings.Replace(shop, `"db":{`, `"store":{`, 1)
	a.bad(strings.Replace(renamed, "${{db.url}}", "${{store.url}}", 1), `"renamedFrom": "db"`)
	renamed = strings.Replace(renamed, `"store":{`, `"store":{"renamedFrom":"db",`, 1)
	a.bad(renamed, "db is called store now")
	renamed = strings.Replace(renamed, "${{db.url}}", "${{store.url}}", 1)
	// Somebody outside the file uses the old name.
	o := createService(t, a.f, "other", map[string]any{"kind": "app", "image": "nginx", "env": map[string]string{"D": "${{db.host}}"}})
	a.bad(renamed, "acme.production.other isn't in the file")
	sp := copySpec(o.Spec)
	sp.Env = nil
	a.f.want(200, "PUT", "/api/v1/services/"+o.ID+"/spec", map[string]any{"spec": sp}, nil)
	if c := action(t, a.good(renamed), "acme.production.store", "rename"); c.From != "db" || c.Deploy != "redeploy" || len(c.Changes) != 0 {
		t.Fatalf("%+v", c)
	}
	a.apply(renamed)
	now := a.get("acme.production.store")
	if now.ID != db.ID || now.Spec.Database.Database != db.Spec.Database.Database || now.Spec.Database.Password != db.Spec.Database.Password {
		t.Fatalf("%+v", now)
	}
	// renamedFrom may stay in the file.
	action(t, a.good(renamed), "acme.production.store", "unchanged")
	// "" says it is a new one; the old one stays as it is.
	fresh := strings.Replace(strings.Replace(renamed, `"store":{"renamedFrom":"db",`, `"third":{"renamedFrom":"",`, 1), "${{store.url}}", "${{third.url}}", 1)
	p := a.good(fresh)
	action(t, p, "acme.production.third", "create")
	action(t, p, "acme.production.store", "release")
}

func TestAppsMoveAndRelease(t *testing.T) {
	a := newAppsT(t)
	two := `"one":{"project":"acme","services":{"web":{"image":"nginx"},"job":{"image":"busybox"}}},"two":{"project":"acme","services":{"api":{"image":"httpd"}}}`
	a.apply(two)
	moved := `"one":{"project":"acme","services":{"web":{"image":"nginx"}}},"two":{"project":"acme","services":{"api":{"image":"httpd"},"job":{"image":"busybox"}}}`
	if c := action(t, a.good(moved), "acme.production.job", "move"); c.From != "one" || c.Deploy != "" {
		t.Fatalf("%+v", c)
	}
	a.apply(moved)
	if v := a.get("acme.production.job"); v.Managed.App != "two" {
		t.Fatalf("%+v", v.Managed)
	}
	// An app out of the file keeps running and can be changed by hand.
	got := a.apply(`"one":{"project":"acme","services":{"web":{"image":"nginx"}}}`)
	if got["acme.production.api"].Action != "release" {
		t.Fatalf("%+v", got)
	}
	v := a.get("acme.production.api")
	if v.Managed != nil || v.DeployedRevision == 0 || v.Desired != "running" {
		t.Fatalf("%+v", v)
	}
	sp := copySpec(v.Spec)
	sp.Env = map[string]string{"A": "1"}
	a.f.want(200, "PUT", "/api/v1/services/"+v.ID+"/spec", map[string]any{"spec": sp}, nil)
	a.f.want(202, "DELETE", "/api/v1/services/"+v.ID, nil, nil)
	// Not to another project, though.
	a.bad(`"one":{"project":"other","services":{"web":{"image":"nginx"}}}`, "can't move to another project")
	// Everything out.
	a.apply("")
	if v := a.get("acme.production.web"); v.Managed != nil {
		t.Fatal("still managed")
	}
}

func TestAppsProblems(t *testing.T) {
	a := newAppsT(t)
	a.f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	createService(t, a.f, "old", map[string]any{"kind": "app", "image": "nginx", "domains": []any{map[string]any{"host": "a.test", "port": 80}}})
	a.bad(`"x":{"project":"p","services":{"web":{"image":"nginx","env":{"D":"${{db.url}}"}}}}`, "p.production has no service db")
	a.bad(`"x":{"project":"p","services":{"web":{"image":"nginx","env":{"D":"${{b.urll}}"}},"b":{"image":"nginx"}}}`, "b doesn't have")
	a.bad(`"x":{"project":"p","services":{"web":{"image":"nginx","domains":[{"host":"a.test","port":80}]}}}`, "already routed to acme.production.old")
	a.bad(`"x":{"project":"p","services":{"web":{"image":"nginx","domains":[{"host":"b.test","port":80}]}}},"y":{"project":"q","services":{"web":{"image":"nginx","domains":[{"host":"b.test","port":80}]}}}`, "already routed")
	a.bad(`"x":{"project":"p","inputs":{"K":{"generate":true}},"services":{"web":{"image":"nginx"}}},"y":{"project":"p","inputs":{"K":"from the shop"},"services":{"api":{"image":"nginx"}}}`, "not made the same way")
	for file, says := range map[string]string{
		appsText(`"x":{"project":"p","services":{"db":{"database":{"engine":"postgres","version":"17","password":"hunter22"}}}}`): "database.password",
		appsText(`"x":{"project":"p","services":{"web":{"imagee":"nginx"}}}`):                                                     "unknown field",
		appsText(`"x":{"project":"p","services":{"web":{"git":{"branch":"main"}}}}`):                                              "git.repo",
		appsText(`"x":{"project":"p","services":{"web":{"image":"a"},"web":{"image":"b"}}}`):                                      "there twice",
		appsText(`"x":{"project":"p","services":{"web":{"image":"a"}}},"y":{"project":"p","services":{"web":{"image":"a"}}}`):     "as well",
		`{"panel":"example.com","apps":{}}`: "id:",
		`{"id":"main","apps":{}}`:           "panel:",
		`{"id":"main","panel":"x"}`:         "apps:",
	} {
		if e := a.f.want(422, "POST", "/api/v1/apps/plan", map[string]any{"file": file}, nil); !strings.Contains(e, says) {
			t.Errorf("%s: %s", file, e)
		}
	}
	if e := a.f.want(409, "POST", "/api/v1/apps/plan", map[string]any{"file": `{"id":"main","panel":"elsewhere.test","apps":{}}`}, nil); !strings.Contains(e, "other_server") {
		t.Error(e)
	}
}

func TestAppsApplyOnlyWhatWasShown(t *testing.T) {
	a := newAppsT(t)
	a.apply(shop)
	next := strings.Replace(shop, `"MODE":"a"`, `"MODE":"b"`, 1)
	p := a.good(next)
	refused := func(file string, n, code int, says string) {
		t.Helper()
		if e := a.f.want(code, "POST", "/api/v1/apps/apply", map[string]any{"file": appsText(file), "preview": n}, nil); !strings.Contains(e, says) {
			t.Error(e)
		}
	}
	refused(next, 0, 400, "no_preview")
	refused(next, 999, 404, "no_preview")
	refused(shop, p.Number, 409, "plan_changed")
	web := a.get("acme.production.web")
	sp := copySpec(web.Spec)
	sp.Env["BY_HAND"] = "1"
	a.f.want(200, "PUT", "/api/v1/services/"+web.ID+"/spec", map[string]any{"spec": sp}, nil)
	refused(next, p.Number, 409, "plan_changed")
	if a.get("acme.production.web").Spec.Env["MODE"] != "a" {
		t.Fatal("it was changed")
	}
	// One at a time.
	p = a.good(next)
	if a.f.s.applying.take("Ann") != "" {
		t.Fatal("somebody is applying")
	}
	refused(next, p.Number, 409, "Ann is applying")
	a.f.s.applying.free()
	a.applyN(next, p.Number)
}

func TestAppsWaits(t *testing.T) {
	a := newAppsT(t)
	app := `"x":{"project":"p","inputs":{"K":"from the shop"},"services":{"web":{"image":"nginx","env":{"K":"${{env.K}}"}},"site":{"kind":"static","source":"upload"},"ok":{"image":"nginx"}}}`
	got := a.apply(app)
	if o := got["p.production.web"]; o.State != "waiting" || !strings.Contains(o.Note, "K") {
		t.Fatalf("%+v", o)
	}
	if o := got["p.production.site"]; o.State != "waiting" || !strings.Contains(o.Note, "--dir") {
		t.Fatalf("%+v", o)
	}
	if got["p.production.ok"].State != "deployed" {
		t.Fatalf("%+v", got)
	}
	a.f.want(200, "PUT", "/api/v1/projects/p/variables", map[string]any{"values": map[string]any{"production": map[string]string{"K": "v"}}}, nil)
	// The same file deploys what waited.
	if c := action(t, a.good(app), "p.production.web", "unchanged"); c.Deploy != "deploy" {
		t.Fatalf("%+v", c)
	}
	if got := a.apply(app); got["p.production.web"].State != "deployed" {
		t.Fatalf("%+v", got)
	}
}

// TestPreviewKeyOnlyPreviews walks every authenticated route: a preview key
// may preview its own file, and nothing else.
func TestPreviewKeyOnlyPreviews(t *testing.T) {
	a := newAppsT(t)
	a.apply(shop)
	a.f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "secret"}, nil)
	var out struct {
		Service store.Service `json:"service"`
	}
	a.f.want(201, "POST", "/api/v1/services", map[string]any{"project": "secret", "name": "hidden", "spec": map[string]any{"image": "nginx", "kind": "app", "domains": []any{map[string]any{"host": "taken.test", "port": 80}}}}, &out)
	var made struct{ ID, Token string }
	a.f.want(201, "POST", "/api/v1/preview-keys", map[string]any{"name": "CI", "file": "main", "projects": []string{"acme"}}, &made)
	do := func(method, path, body string) (int, string) {
		rec := a.f.raw(method, path, made.Token, strings.NewReader(body), nil)
		return rec.Code, rec.Body.String()
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, r := range routetest.SignedIn(t, ".", 159) {
		if r.Pattern == "POST /api/v1/apps/plan" {
			continue
		}
		if code, _ := do(r.Method, param.ReplaceAllString(r.Path, a.get("acme.production.web").ID), "{}"); code != 403 {
			t.Errorf("%s %s with a preview key: %d, want 403", r.Method, r.Path, code)
		}
	}
	plan := func(file string) (int, string) {
		b, _ := json.Marshal(map[string]string{"file": file})
		return do("POST", "/api/v1/apps/plan", string(b))
	}
	if code, body := plan(appsText(strings.Replace(shop, `"MODE":"a"`, `"MODE":"b"`, 1))); code != 200 || !strings.Contains(body, "env.MODE") {
		t.Errorf("%d %s", code, body)
	}
	if code, body := plan(strings.Replace(appsText(shop), `"id":"main"`, `"id":"else"`, 1)); code != 403 {
		t.Errorf("%d %s", code, body)
	}
	if code, body := plan(appsText(shop + `,"y":{"project":"secret","services":{"a":{"image":"nginx"}}}`)); code != 403 {
		t.Errorf("%d %s", code, body)
	}
	if code, body := plan(appsText(strings.Replace(shop, "shop.test", "taken.test", 1))); code != 200 || strings.Contains(body, "hidden") || !strings.Contains(body, "is taken by another") {
		t.Errorf("%d %s", code, body)
	}
	a.f.want(204, "DELETE", "/api/v1/preview-keys/"+made.ID, nil, nil)
	if code, _ := plan(appsText(shop)); code != http.StatusUnauthorized {
		t.Errorf("a removed key: %d", code)
	}
}
