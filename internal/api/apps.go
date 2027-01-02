package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"slices"
	"sort"
	"strings"

	"boatyard/internal/backup"
	"boatyard/internal/engine"
	"boatyard/internal/spec"
	"boatyard/internal/stack"
	"boatyard/internal/store"
)

// An apps file (boatyard plan, boatyard apply) describes several apps of a
// server at once, each a named group of services in some project. Boatyard
// keeps which services a file manages, so that one can be renamed, moved to
// another app, or let go. Services no file names are never touched.

// appChange is what applying an apps file does to one service.
type appChange struct {
	App         string `json:"app"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	// Action: create, adopt (it was there, managed by hand), rename, move
	// (to another app of the file), update, unchanged, release (no longer
	// in the file: it keeps running, managed by hand) or error.
	Action string `json:"action"`
	// From is the name it had, or for a move the app.
	From    string        `json:"from,omitempty"`
	Changes []spec.Change `json:"changes,omitempty"`
	// Backups is what happens to its backups, in words.
	Backups string `json:"backups,omitempty"`
	// Deploy is what happens to what runs: deploy, redeploy, rebuild, or
	// routes (nothing restarts). Empty: nothing.
	Deploy string `json:"deploy,omitempty"`
	// Waits says why it can't be deployed yet or won't be.
	Waits string `json:"waits,omitempty"`
	// Note says what else there is to it.
	Note     string   `json:"note,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Error    string   `json:"error,omitempty"`

	said   stack.AppService
	cur    *store.Service
	sp     *spec.Service
	was    json.RawMessage
	policy *backup.Policy // to be saved
	fromID string         // ID of a service to let go
	taken  bool           // Error says whose domain, port or stack name it is
}

func (c *appChange) key() string { return c.Project + "." + c.Environment + "." + c.Service }

func (c *appChange) fail(format string, a ...any) {
	if c.Error == "" {
		c.Action, c.Error = "error", fmt.Sprintf(format, a...)
	}
}

// id is the service's, or a made-up one while it doesn't exist.
func (c *appChange) id() string {
	if c.cur != nil {
		return c.cur.ID
	}
	return "new:" + c.key()
}

// appInput is a shared variable an apps file declares.
type appInput struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Generate    bool   `json:"generate,omitempty"`
	Set         bool   `json:"set"`
}

type appsPlan struct {
	// Number names this preview; applying needs it. 0: it has problems.
	Number int    `json:"number,omitempty"`
	File   string `json:"file"`
	Panel  string `json:"panel"`
	// Nothing: applying it would change nothing at all.
	Nothing  bool        `json:"nothing"`
	Services []appChange `json:"services"`
	Inputs   []appInput  `json:"inputs"`
	Problems []string    `json:"problems"`
	Warnings []string    `json:"warnings"`
	// Last is the apply before this one.
	Last *store.AppRun `json:"lastApply,omitempty"`

	file *stack.AppsFile
	envs []store.AppEnv
	hash string
}

func (p *appsPlan) problem(format string, a ...any) {
	p.Problems = append(p.Problems, fmt.Sprintf(format, a...))
}

func (p *appsPlan) warn(format string, a ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, a...))
}

// hasData: a service whose files would stay behind when another one takes
// its place.
func hasData(sp *spec.Service) bool {
	return sp != nil && (sp.Kind == spec.KindDatabase || sp.Kind == spec.KindBucket || len(sp.Volumes) > 0)
}

// appsWorld is what the server has, as far as an apps file needs it.
type appsWorld struct {
	services []store.Service
	byKey    map[string]store.Service
	byID     map[string]store.Service
	projects map[string]store.Project
	specs    map[string]*spec.Service
}

func (s *Server) appsWorld(ctx context.Context) (*appsWorld, error) {
	w := &appsWorld{byKey: map[string]store.Service{}, byID: map[string]store.Service{}, projects: map[string]store.Project{}}
	list, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return nil, err
	}
	if w.services, err = s.st.WithSpecs(ctx, list, func(v store.Service) int { return v.Revision }); err != nil {
		return nil, err
	}
	for _, v := range w.services {
		w.byKey[target(v)], w.byID[v.ID] = v, v
	}
	ps, err := s.st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		w.projects[p.Name] = p
	}
	return w, nil
}

func (w *appsWorld) env(project, name string) (store.Environment, bool) {
	p, ok := w.projects[project]
	if !ok {
		return store.Environment{}, false
	}
	return findEnv(p, name)
}

// planApps works out what applying f does, without saving. adopt names the
// apps that may take over services managed by hand.
func (s *Server) planApps(ctx context.Context, f *stack.AppsFile, adopt []string) (*appsPlan, error) {
	plan := &appsPlan{File: f.ID, Panel: f.Panel, Services: []appChange{}, Inputs: []appInput{}, Problems: []string{}, Warnings: []string{}, file: f, Nothing: true}
	for _, a := range adopt {
		if _, ok := f.Apps[a]; !ok {
			plan.problem("the file has no app %s to take services over for", a)
		}
	}
	w, err := s.appsWorld(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.matchApps(ctx, plan, w, adopt); err != nil {
		return nil, err
	}
	policies := map[string]backup.Policy{}
	if s.backups != nil {
		c, err := s.backups.AppConfig(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range c.Policies {
			policies[p.ServiceID] = p
		}
	}
	for i := range plan.Services {
		if c := &plan.Services[i]; c.Error == "" && c.Action != "release" {
			if err := s.becomeApp(ctx, c); err != nil {
				c.fail("%s", errorText(err))
			}
		}
	}
	s.checkApps(ctx, plan, w)
	missing, err := s.appInputs(ctx, plan, w)
	if err != nil {
		return nil, err
	}
	s.checkAppRefs(ctx, plan, w)
	for i := range plan.Services {
		c := &plan.Services[i]
		if c.Error != "" || c.Action == "release" {
			continue
		}
		s.appBackups(c, policies)
		if err := s.appEffect(ctx, c, missing); err != nil {
			return nil, err
		}
	}
	for _, c := range plan.Services {
		if c.Action != "unchanged" || c.Deploy != "" {
			plan.Nothing = false
		}
		if c.Error != "" {
			plan.problem("%s (app %s): %s", c.key(), c.App, c.Error)
		}
	}
	plan.hash = s.appsHash(plan, adopt)
	return plan, nil
}

// matchApps finds the service on the server for each one in the file, and
// those the file no longer names.
func (s *Server) matchApps(ctx context.Context, plan *appsPlan, w *appsWorld, adopt []string) error {
	f := plan.file
	declared, err := s.st.Declarations(ctx, f.ID)
	if err != nil {
		return err
	}
	mine := map[string]store.Declared{}
	for _, d := range declared {
		mine[d.ServiceID] = d
	}
	list := f.List()
	named := map[string]bool{}
	for _, v := range list {
		named[v.Key()] = true
	}
	claimed := map[string]bool{}
	for _, v := range list {
		c := appChange{App: v.App, Project: v.Project, Environment: v.Environment, Service: v.Name, said: v}
		env, there := w.env(v.Project, v.Environment)
		if there && env.Preview != nil {
			c.fail("%s is a pull request's preview", env.Name)
		}
		if st := lockedEnv(env); there && st != nil {
			c.fail("%s.%s is managed by %s; stop following that file first", v.Project, v.Environment, fileSource(st))
		}
		cur, ok := w.byKey[v.Key()]
		old := ""
		if v.RenamedFrom != nil {
			old = *v.RenamedFrom
		}
		if !ok && old != "" {
			cur, ok = w.byKey[v.Project+"."+v.Environment+"."+old]
			switch {
			case !ok:
				c.fail("renamedFrom names %s, which isn't in %s.%s; take renamedFrom out to create it", old, v.Project, v.Environment)
			case named[target(cur)]:
				c.fail("renamedFrom names %s, which the file still has", old)
			case cur.Kind == spec.KindCompose:
				c.fail("a compose stack and its volumes are named after the service, so it can't be renamed; keep the name %s", old)
			}
			c.Action, c.From = "rename", old
		} else if ok && old != "" && old != v.Name {
			if o, both := w.byKey[v.Project+"."+v.Environment+"."+old]; both && mine[o.ID].ServiceID != "" && !named[target(o)] {
				c.fail("both %s and %s are there, so it can't be renamed; take renamedFrom out", old, v.Name)
			}
		}
		switch {
		case !ok:
			c.Action = cmp.Or(c.Action, "create")
		case claimed[cur.ID]:
			c.fail("%s is already taken over by another service of the file", cur.Name)
		default:
			claimed[cur.ID] = true
			c.cur = &cur
			d, ours := mine[cur.ID]
			switch {
			case cur.Managed == nil && !slices.Contains(adopt, v.App):
				c.fail("it is there already, managed by hand; to let the file manage it from now on, allow it for the app: --adopt %s", v.App)
			case cur.Managed == nil:
				c.Action = cmp.Or(c.Action, "adopt")
			case !ours:
				c.fail("the apps file %s manages it", cur.Managed.File)
			default:
				c.was = d.Said
				if d.App != v.App && c.Action == "" {
					c.Action, c.From = "move", d.App
				}
			}
		}
		plan.Services = append(plan.Services, c)
	}
	for _, d := range declared {
		if claimed[d.ServiceID] {
			continue
		}
		v, ok := w.byID[d.ServiceID]
		if !ok {
			continue // deleted just now
		}
		plan.Services = append(plan.Services, appChange{App: d.App, Project: v.Project, Environment: v.Environment, Service: v.Name, Action: "release", fromID: v.ID})
		s.maybeRenamed(plan, d, v)
	}
	return nil
}

// maybeRenamed looks for a new service in the file that could be v, which
// the file no longer has, under another name or in another place.
func (s *Server) maybeRenamed(plan *appsPlan, d store.Declared, v store.Service) {
	for i := range plan.Services {
		c := &plan.Services[i]
		if c.Action != "create" || c.App != d.App {
			continue
		}
		sameEnv := c.Project == v.Project && c.Environment == v.Environment
		switch {
		case !sameEnv && c.Service == v.Name:
			c.fail("it runs in %s.%s, and a service can't move to another project or environment. To start anew there, give the app another ID in the file: %s keeps running, managed by hand", v.Project, v.Environment, target(v))
		case !sameEnv || c.said.RenamedFrom != nil || c.said.Kind != v.Kind:
		case hasData(v.Spec):
			c.fail(`the file no longer has %s, which holds data. If this is the same service under a new name, add "renamedFrom": %q; if it is a new one that starts empty, add "renamedFrom": ""`, v.Name, v.Name)
		default:
			c.Warnings = append(c.Warnings, fmt.Sprintf(`this is a new service, and %s keeps running next to it; if it is the same one under a new name, add "renamedFrom": %q`, v.Name, v.Name))
		}
	}
}

// becomeApp works out the spec a service gets.
func (s *Server) becomeApp(ctx context.Context, c *appChange) error {
	var cur *spec.Service
	if c.cur != nil {
		cur = c.cur.Spec
	}
	sp, err := c.said.Become(cur, c.was, engine.ImageRepository)
	if err != nil {
		return err
	}
	keepSecrets(cur, sp)
	if err := s.dataSwitch(ctx, c.cur, sp); err != nil {
		return err
	}
	if cur == nil {
		if err := ownDatabase(sp); err != nil {
			return err
		}
	}
	if err := s.validSpec(ctx, sp, c.Service); err != nil {
		return err
	}
	c.sp = sp
	if cur == nil {
		return nil
	}
	if w := s.serverMoveWarning(ctx, *c.cur, sp); w != "" {
		return fmt.Errorf("the file puts it on %s, and it runs on %s with data: move it with its data first (boatyard move %s %s --with-data), or name the server it is on in the file",
			serverName(sp.Server), serverName(cur.Server), target(*c.cur), serverName(sp.Server))
	}
	if c.cur.DeployedRevision == 0 {
		return nil
	}
	gone := []string{}
	for _, v := range cur.Volumes {
		if v.Name != "" && !slices.ContainsFunc(sp.Volumes, func(n spec.Volume) bool { return n.Name == v.Name }) {
			gone = append(gone, v.Name)
		}
	}
	if len(gone) > 0 && (sp.Kind == spec.KindDatabase || sp.Kind == spec.KindBucket) {
		return fmt.Errorf("its data is in the volume %s, which the file doesn't have: it would start empty", strings.Join(gone, ", "))
	}
	if len(gone) > 0 {
		c.Warnings = append(c.Warnings, fmt.Sprintf("it no longer gets the volume %s; the files in it stay on the server", strings.Join(gone, ", ")))
	}
	return nil
}

func serverName(n string) string { return cmp.Or(n, "local") }

// checkApps looks whether what the services become fits together, and with
// everything else on the server.
func (s *Server) checkApps(ctx context.Context, plan *appsPlan, w *appsWorld) {
	var all []store.Service
	together := map[string]bool{}
	for i := range plan.Services {
		c := &plan.Services[i]
		if c.sp == nil {
			continue
		}
		v := store.Service{ID: c.id(), EnvID: "new:" + c.Project + "." + c.Environment, Name: c.Service, Project: c.Project, Environment: c.Environment, Spec: c.sp}
		if env, ok := w.env(c.Project, c.Environment); ok {
			v.EnvID = env.ID
		}
		all = append(all, v)
		together[v.ID] = true
	}
	ctx = context.WithValue(store.WithPlanned(ctx, all), appsKey{}, together)
	for i := range plan.Services {
		c := &plan.Services[i]
		if c.Error != "" || c.sp == nil {
			continue
		}
		if err := s.domainClash(ctx, c.id(), c.sp); err != nil {
			c.fail("%s", errorText(err))
			var ae *apiError
			c.taken = errors.As(err, &ae) && ae.Status == 409
			continue
		}
		as := store.Service{Project: c.Project, Environment: c.Environment, Name: c.Service}
		if c.cur != nil {
			as = *c.cur
			as.Name = c.Service
		}
		as.Spec = c.sp
		if err := s.stackClash(ctx, as); err != nil {
			c.fail("%s", errorText(err))
			c.taken = true
			continue
		}
		if c.cur != nil {
			c.Warnings = append(c.Warnings, s.moveWarnings(ctx, *c.cur, c.sp)...)
		} else {
			c.Warnings = append(c.Warnings, s.domainWarnings(ctx, nil, c.sp)...)
			c.Warnings = append(c.Warnings, s.accessWarnings(ctx, c.id(), c.sp)...)
		}
		var said struct {
			Env   map[string]string
			Build struct{ Args map[string]string }
		}
		_ = json.Unmarshal(c.said.Spec, &said)
		for _, k := range append(stack.LooksSecret(said.Env), stack.LooksSecret(said.Build.Args)...) {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s looks like a secret written into the file; use an input instead: ${{env.%s}}", k, k))
		}
	}
}

// appsKey holds the services an apps file is planned for, by ID. Like those
// of a stack file they may give each other their hosts.
type appsKey struct{}

// appInputs lists the inputs of the file and returns, by environment, the
// shared variables that have no value and get none.
func (s *Server) appInputs(ctx context.Context, plan *appsPlan, w *appsWorld) (map[string]func(string) bool, error) {
	type declared struct {
		in  stack.Input
		app string
	}
	envs := map[string]*store.AppEnv{}
	inputs := map[string]map[string]declared{}
	for _, id := range slices.Sorted(maps.Keys(plan.file.Apps)) {
		a := plan.file.Apps[id]
		key := a.Project + "." + a.Environment
		if envs[key] == nil {
			envs[key] = &store.AppEnv{Project: a.Project, Environment: a.Environment, Inputs: map[string]string{}, Generate: map[string]func() (map[string]string, error){}}
			inputs[key] = map[string]declared{}
		}
		for _, name := range slices.Sorted(maps.Keys(a.Inputs)) {
			in := a.Inputs[name]
			if o, ok := inputs[key][name]; ok {
				if in.Generate != o.in.Generate || in.Format != o.in.Format || in.Length != o.in.Length {
					plan.problem("%s is an input of the apps %s and %s, both in %s, but not made the same way", name, o.app, id, key)
				} else {
					plan.warn("%s is an input of the apps %s and %s: both are in %s, so they share one value", name, o.app, id, key)
				}
				continue
			}
			inputs[key][name] = declared{in, id}
		}
	}
	missing := map[string]func(string) bool{}
	for _, key := range slices.Sorted(maps.Keys(envs)) {
		e := envs[key]
		vars := map[string]string{}
		saved := map[string]store.Input{}
		if p, ok := w.projects[e.Project]; ok {
			var err error
			if saved, err = s.st.Inputs(ctx, p.ID); err != nil {
				return nil, err
			}
		}
		if env, ok := w.env(e.Project, e.Environment); ok {
			ev, err := s.st.EnvVars(ctx, env.ID)
			if err != nil {
				return nil, err
			}
			vars = ev.Vars
		}
		made := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(inputs[key])) {
			in := inputs[key][name].in
			_, set := vars[name]
			e.Inputs[name] = in.Description
			if was, ok := saved[name]; !ok || was.Description != in.Description || in.Generate && !set {
				plan.Nothing = false
			}
			if in.Generate && !set {
				e.Generate[name] = func() (map[string]string, error) { return in.Values(name) }
				made[name], made[name+"_PUBLIC"] = true, true
			}
			plan.Inputs = append(plan.Inputs, appInput{Project: e.Project, Environment: e.Environment, Name: name, Description: in.Description, Generate: in.Generate, Set: set})
		}
		missing[key] = func(name string) bool { _, set := vars[name]; return !set && !made[name] }
		plan.envs = append(plan.envs, *e)
	}
	return missing, nil
}

// checkAppRefs looks whether every ${{service.field}} leads somewhere once
// the file is applied.
func (s *Server) checkAppRefs(ctx context.Context, plan *appsPlan, w *appsWorld) {
	after := map[string]map[string]*spec.Service{} // by environment, then name
	renamed := map[string]map[string]string{}      // likewise: old name, new name
	for _, c := range plan.Services {
		if env := c.Project + "." + c.Environment; after[env] == nil {
			after[env], renamed[env] = map[string]*spec.Service{}, map[string]string{}
		}
	}
	for _, v := range w.services {
		if m := after[v.Project+"."+v.Environment]; m != nil {
			m[v.Name] = v.Spec
		}
	}
	managed := map[string]bool{}
	for _, c := range plan.Services {
		if c.Action == "rename" && c.From != "" {
			env := c.Project + "." + c.Environment
			delete(after[env], c.From)
			renamed[env][c.From] = c.Service
		}
	}
	for _, c := range plan.Services {
		if c.Action != "release" {
			after[c.Project+"."+c.Environment][c.Service] = c.sp
			managed[c.id()] = true
		}
	}
	for i := range plan.Services {
		c := &plan.Services[i]
		if c.Error != "" || c.sp == nil {
			continue
		}
		env := c.Project + "." + c.Environment
		var bad []string
		for k, v := range refVars(c.sp) {
			for _, ref := range engine.RefsIn(v) {
				name, field, _ := strings.Cut(ref, ".")
				if name == "env" {
					continue // see appEffect
				}
				sp, ok := after[env][name]
				switch {
				case !ok && renamed[env][name] != "":
					bad = append(bad, fmt.Sprintf("%s uses ${{%s}}, and %s is called %s now", k, ref, name, renamed[env][name]))
				case !ok:
					bad = append(bad, fmt.Sprintf("%s uses ${{%s}}, and %s has no service %s", k, ref, env, name))
				case sp != nil && !sp.HasRef(field):
					bad = append(bad, fmt.Sprintf("%s uses ${{%s}}, which %s doesn't have; it has %s", k, ref, name, strings.Join(sp.RefFields(name), " ")))
				}
			}
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			c.fail("%s", strings.Join(bad, "; "))
		}
	}
	// Services the file doesn't manage may use the old name as well.
	for _, v := range w.services {
		names := renamed[v.Project+"."+v.Environment]
		if len(names) == 0 || managed[v.ID] {
			continue
		}
		for k, val := range refVars(v.Spec) {
			for _, ref := range engine.RefsIn(val) {
				name, _, _ := strings.Cut(ref, ".")
				if now := names[name]; now != "" {
					plan.problem("%s isn't in the file and uses ${{%s}} in %s, which would be called %s: change it there first", target(v), ref, k, now)
				}
			}
		}
	}
}

// appBackups works out the backup policy a service gets.
func (s *Server) appBackups(c *appChange, policies map[string]backup.Policy) {
	var now *backup.Policy
	if c.cur != nil {
		if p, ok := policies[c.cur.ID]; ok {
			now = &p
		}
	}
	want := c.said.Backups
	if want == nil {
		if s.backups != nil && hasData(c.sp) && (now == nil || !now.Enabled && !now.NotNeeded) {
			c.Warnings = append(c.Warnings, `it has data and no backups; add "backups": {"hour": 3}, or "backups": false if it needs none`)
		}
		return
	}
	if s.backups == nil {
		c.Warnings = append(c.Warnings, "backups are turned off on this server")
		return
	}
	was := "none set"
	if now != nil && now.NotNeeded {
		was = "not needed"
	} else if now != nil && now.Enabled {
		was = fmt.Sprintf("daily at %d:00", now.Hour)
		if !now.All {
			was += ", a part of its data"
		}
	}
	p := backup.Policy{NotNeeded: true}
	if want.None {
		if now != nil && now.NotNeeded {
			return
		}
		c.Backups = was + " → not needed"
	} else {
		if !hasData(c.sp) && c.sp.Kind != spec.KindCompose {
			c.fail("backups: it has no database, files or volume to back up")
			return
		}
		if now != nil && now.Enabled && now.All && now.Hour == want.Hour {
			return
		}
		p = backup.Policy{Enabled: true, All: true, Hour: want.Hour}
		c.Backups = fmt.Sprintf("%s → daily at %d:00", was, want.Hour)
	}
	if now != nil {
		p.Targets, p.SkipDatabases, p.SkipVolumes = now.Targets, now.SkipDatabases, now.SkipVolumes
	}
	c.policy = &p
}

// appEffect says what changes, and what that means for what runs.
func (s *Server) appEffect(ctx context.Context, c *appChange, missing map[string]func(string) bool) error {
	if c.Error != "" {
		return nil
	}
	if c.cur != nil {
		d := spec.Diff(c.cur.Spec, c.sp)
		c.Changes = d.Changes
		if c.Action == "" {
			c.Action = "unchanged"
			if d.Effect != "none" || c.policy != nil {
				c.Action = "update"
			} else if !sameJSON(c.was, c.said.Raw) {
				c.Action, c.Note = "update", "only how the file manages it"
			}
		}
	}
	switch {
	case c.cur == nil || c.cur.DeployedRevision == 0:
		c.Deploy = "deploy"
	default:
		live, err := s.st.Spec(ctx, c.cur.ID, c.cur.DeployedRevision)
		if err != nil {
			return err
		}
		if c.Deploy = spec.Diff(live, c.sp).Effect; c.Deploy == "none" {
			c.Deploy = ""
		}
		if c.cur.Name != c.Service && (c.Deploy == "" || c.Deploy == "routes") {
			c.Deploy = "redeploy" // the container's name follows
		}
		if c.cur.Desired == "stopped" && c.Deploy != "" {
			c.Deploy, c.Waits = "", "it is stopped, and stays so; the changes come when it is deployed"
		}
	}
	if c.Deploy == "" {
		return nil
	}
	if c.sp.Git != nil && c.sp.Git.Repo == engine.UploadWaiting {
		c.Deploy, c.Waits = "", "it waits for its folder: boatyard deploy "+c.key()+" --dir <folder>"
		return nil
	}
	var names []string
	for _, n := range envRefs(c.sp) {
		if missing[c.Project+"."+c.Environment](n) {
			names = append(names, n)
		}
	}
	if len(names) > 0 {
		c.Deploy, c.Waits = "", "it waits for a value of "+strings.Join(names, ", ")+" (the project's Variables tab)"
	}
	return nil
}

// appsHash tells two previews apart: the file, and everything about the
// server that applying it would change.
func (s *Server) appsHash(plan *appsPlan, adopt []string) string {
	type one struct {
		Key, App, Action, From, ID, Error, Backups string
		Changes                                    []spec.Change
		Now                                        string
	}
	in := struct {
		File     *stack.AppsFile
		Adopt    []string
		Services []one
		Inputs   []appInput
		Problems []string
	}{File: plan.file, Adopt: slices.Sorted(slices.Values(adopt)), Inputs: plan.Inputs, Problems: plan.Problems}
	for _, c := range plan.Services {
		o := one{Key: c.key(), App: c.App, Action: c.Action, From: c.From, ID: c.fromID, Error: c.Error, Backups: c.Backups, Changes: c.Changes}
		if c.cur != nil {
			o.ID = c.cur.ID
		}
		if c.cur != nil && len(c.Changes) > 0 {
			// Changes don't show secrets, so note what is there now. A deploy
			// of another tag or folder meanwhile is none of the file's.
			sp := *c.cur.Spec
			if c.said.DeploysPickTag() {
				sp.Image = ""
			}
			if c.said.Uploaded() {
				sp.Git = nil
			}
			b, _ := json.Marshal(sp)
			o.Now = s.st.Fingerprint(string(b))
		}
		in.Services = append(in.Services, o)
	}
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// readApps reads the file of a request: JSON, or a string that holds it.
func (s *Server) readApps(raw json.RawMessage) (*stack.AppsFile, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, errf(400, "bad_request", `send the apps file as "file"`, "file is required")
	}
	b := []byte(raw)
	var text string
	if json.Unmarshal(raw, &text) == nil {
		b = []byte(text)
	}
	f, err := stack.ParseApps(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
	if err != nil {
		return nil, &apiError{Status: 422, Code: "invalid_file", Message: err.Error(), Hint: "fix every listed problem in the file"}
	}
	return f, nil
}

// checkPanel refuses a file meant for another server.
func (s *Server) checkPanel(ctx context.Context, f *stack.AppsFile, asked string) error {
	ours := []string{s.eng.PanelHost(ctx), asked}
	if slices.Equal(ours, []string{"", ""}) {
		return nil // asked from the inside, and it has no address yet
	}
	for _, h := range ours {
		if h == "" {
			continue
		}
		name, _, err := net.SplitHostPort(h)
		if strings.EqualFold(h, f.Panel) || err == nil && strings.EqualFold(name, f.Panel) {
			return nil
		}
	}
	return errf(409, "other_server", "apply it there, or correct panel in the file", "the file is for %s, and this is %s", f.Panel, cmp.Or(ours...))
}

// ---- what people may still change by hand ----

// checkAppLock refuses a change to a service an apps file manages.
func checkAppLock(v store.Service, what string) error {
	if v.Managed == nil {
		return nil
	}
	return errf(409, fileLockCode, "change the apps file and run boatyard apply; deploys, restarts, rollbacks, logs, backups and project variables still work here. "+
		"Taken out of the file, the service keeps running and can be changed here again",
		"%s is managed by the apps file %s (app %s): %s", target(v), v.Managed.File, v.Managed.App, what)
}

// checkAppEdit refuses next as the new settings of a managed service when
// it changes more than what the file can't say: secrets, access to the
// server itself, other networks, Tailscale, and variables it doesn't name.
func (s *Server) checkAppEdit(ctx context.Context, v store.Service, next *spec.Service) error {
	if v.Managed == nil {
		return nil
	}
	d, err := s.st.Declaration(ctx, v.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // let go just now
	}
	if err != nil {
		return err
	}
	var said struct{ Env map[string]string }
	_ = json.Unmarshal(d.Said, &said)
	a, b := copySpec(v.Spec), copySpec(next)
	for _, sp := range []*spec.Service{a, b} {
		sp.Normalize(v.Name)
		sp.Tailscale, sp.Networks = nil, nil
		sp.Volumes = slices.DeleteFunc(sp.Volumes, func(v spec.Volume) bool { return v.Name == "" })
		sp.Files = slices.DeleteFunc(sp.Files, func(f spec.File) bool { return f.Secret })
		if sp.Compose != nil {
			sp.Compose.Host, sp.Compose.Project = false, ""
		}
		if sp.Build != nil {
			sp.Build.Secrets = nil
		}
		for k := range sp.Env {
			if _, ok := said.Env[k]; !ok {
				delete(sp.Env, k)
			}
		}
		if len(sp.Env) == 0 {
			sp.Env = nil
		}
		if len(sp.Volumes) == 0 {
			sp.Volumes = nil
		}
		if len(sp.Files) == 0 {
			sp.Files = nil
		}
	}
	diff := spec.Diff(a, b)
	if diff.Effect == "none" || reflect.DeepEqual(a, b) {
		return nil
	}
	var paths []string
	for _, c := range diff.Changes {
		paths = append(paths, c.Path)
	}
	return checkAppLock(v, "change "+strings.Join(paths[:min(len(paths), 5)], ", ")+" in the file")
}

// checkAppsGone refuses deleting services an apps file manages along with
// their project or environment.
func checkAppsGone(svcs []store.Service) error {
	for _, v := range svcs {
		if v.Managed != nil {
			return checkAppLock(v, "take it out of the file and apply first, then delete it here")
		}
	}
	return nil
}
