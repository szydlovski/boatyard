package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/engine"
	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/stack"
	"boatyard/internal/store"
)

// Applying an apps file: every apply names a numbered preview and does what
// that one showed, or nothing. All services are saved together, then
// deployed, databases and buckets first. One apply runs at a time.

// appsRequest is the body of plan and apply.
type appsRequest struct {
	File json.RawMessage `json:"file"`
	// Adopt names the apps that may take over services managed by hand.
	Adopt []string `json:"adopt"`
	// Where the file comes from: the commit, whether it had changes that
	// aren't committed, and the CI run.
	SHA   string `json:"sha"`
	Dirty bool   `json:"dirty"`
	URL   string `json:"url"`
	// Preview is the number to apply.
	Preview int `json:"preview"`
}

// appOutcome is what an apply did to one service.
type appOutcome struct {
	App     string `json:"app"`
	Service string `json:"service"` // project.environment.service
	Action  string `json:"action"`
	// State: deploying, deployed, failed, waiting (see Note), or kept
	// (nothing to deploy).
	State       string `json:"state"`
	Note        string `json:"note,omitempty"`
	OperationID string `json:"operationId,omitempty"`
}

var (
	shaRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	urlRe = regexp.MustCompile(`^https://[^\s"'<>]{1,500}$`)
)

func (q *appsRequest) check() error {
	if q.SHA != "" && !shaRe.MatchString(q.SHA) {
		return errf(400, "bad_request", "", "sha is not a commit")
	}
	if q.URL != "" && !urlRe.MatchString(q.URL) {
		return errf(400, "bad_request", "", "url must be an https address")
	}
	return nil
}

func askedHost(r *http.Request) string {
	if r.Context().Value(internalKey{}) != nil {
		return ""
	}
	return r.Host
}

// planAppsHandler previews an apps file: POST /api/v1/apps/plan {"file"}.
func (s *Server) planAppsHandler(w http.ResponseWriter, r *http.Request) error {
	var req appsRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if err := req.check(); err != nil {
		return err
	}
	f, err := s.readApps(req.File)
	if err != nil {
		return err
	}
	if err := s.checkPanel(r.Context(), f, askedHost(r)); err != nil {
		return err
	}
	if err := s.previewKeyCovers(r.Context(), f); err != nil {
		return err
	}
	plan, err := s.previewApps(r.Context(), f, req, actor(r))
	if err != nil {
		return err
	}
	if id, ok := identityOf(r.Context()); ok && id.AppsFile != "" {
		hideOthers(plan)
	}
	writeJSON(w, 200, plan)
	return nil
}

// previewApps plans a file and, when it can be applied, numbers it.
func (s *Server) previewApps(ctx context.Context, f *stack.AppsFile, req appsRequest, who string) (*appsPlan, error) {
	plan, err := s.planApps(ctx, f, req.Adopt)
	if err != nil {
		return nil, err
	}
	if last, err := s.st.AppRuns(ctx, f.ID, true, 1); err != nil {
		return nil, err
	} else if len(last) > 0 {
		last[0].Result = nil
		plan.Last = &last[0]
	}
	if len(plan.Problems) > 0 {
		return plan, nil
	}
	content, _ := json.Marshal(runContent{File: f, Adopt: req.Adopt})
	run, err := s.st.AddAppRun(ctx, store.AppRun{File: f.ID, Hash: plan.hash, Actor: who, SHA: req.SHA, Dirty: req.Dirty, URL: req.URL, Content: content})
	if err != nil {
		return nil, err
	}
	plan.Number = run.Number
	return plan, nil
}

// runContent is what a numbered preview keeps of its request.
type runContent struct {
	File  *stack.AppsFile `json:"file"`
	Adopt []string        `json:"adopt,omitempty"`
}

// planChanged refuses an apply that would do something else than its
// preview showed.
func planChanged(number int, why string) error {
	return errf(409, "plan_changed", "look at a new preview (boatyard plan), then apply that one", "preview %d is out of date: %s", number, why)
}

// applyAppsHandler applies a preview: POST /api/v1/apps/apply
// {"file","preview"}. It answers once everything is saved; the deploys are
// followed on the run.
func (s *Server) applyAppsHandler(w http.ResponseWriter, r *http.Request) error {
	var req appsRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if err := req.check(); err != nil {
		return err
	}
	if req.Preview <= 0 {
		return errf(400, "no_preview", "preview the file first (boatyard plan, POST /api/v1/apps/plan) and send the number it got as preview", "an apply needs the number of a preview")
	}
	f, err := s.readApps(req.File)
	if err != nil {
		return err
	}
	if err := s.checkPanel(r.Context(), f, askedHost(r)); err != nil {
		return err
	}
	run, err := s.applyApps(r.Context(), f, req, actor(r))
	if err != nil {
		return err
	}
	s.log.Info("apps file applied", "file", run.File, "preview", run.Number, "by", run.AppliedBy)
	writeJSON(w, 200, run)
	return nil
}

func (s *Server) applyApps(ctx context.Context, f *stack.AppsFile, req appsRequest, who string) (store.AppRun, error) {
	run, err := s.st.AppRun(ctx, req.Preview)
	if errors.Is(err, store.ErrNotFound) || err == nil && run.File != f.ID {
		return run, errf(404, "no_preview", "previews are kept for a week; make a new one with boatyard plan", "there is no preview %d of %s", req.Preview, f.ID)
	}
	if err != nil {
		return run, err
	}
	if run.State != store.RunPreview {
		return run, errf(409, "applied_already", "make a new preview with boatyard plan", "preview %d was applied already, by %s", run.Number, run.AppliedBy)
	}
	var was runContent
	if err := json.Unmarshal(run.Content, &was); err != nil {
		return run, err
	}
	a, _ := json.Marshal(was.File)
	b, _ := json.Marshal(f)
	if string(a) != string(b) {
		return run, planChanged(run.Number, "the file is another one by now")
	}
	if by := s.applying.take(who); by != "" {
		return run, errf(409, "busy", "wait until it is done (boatyard apps history)", "%s is applying an apps file right now", by)
	}
	done := func() { s.applying.free() }
	defer func() { done() }()
	// Once started, it is finished, also when whoever asked is gone.
	ctx = context.WithoutCancel(ctx)
	if now, err := s.st.AppRun(ctx, run.Number); err != nil || now.State != store.RunPreview {
		return run, errf(409, "applied_already", "make a new preview with boatyard plan", "preview %d was applied already", run.Number)
	}
	plan, err := s.planApps(ctx, f, was.Adopt)
	if err != nil {
		return run, err
	}
	if len(plan.Problems) > 0 {
		return run, planChanged(run.Number, "the server changed since, and now "+strings.Join(plan.Problems, "; "))
	}
	if plan.hash != run.Hash {
		return run, planChanged(run.Number, "something it touches was changed on the server since")
	}
	change := store.AppsChange{File: f.ID, Actor: fmt.Sprintf("%s (apply %d)", who, run.Number), Envs: plan.envs}
	var saved []*appChange
	for i := range plan.Services {
		c := &plan.Services[i]
		if c.Action == "release" {
			change.Release = append(change.Release, c.fromID)
			continue
		}
		v := store.AppService{Project: c.Project, Environment: c.Environment, Name: c.Service, Spec: c.sp, App: c.App, Said: c.said.Raw}
		if c.cur != nil {
			v.ServiceID, v.Revision, v.Changed = c.cur.ID, c.cur.Revision, len(c.Changes) > 0
		}
		change.Services = append(change.Services, v)
		saved = append(saved, c)
	}
	svcs, err := s.st.SaveApps(ctx, change)
	if errors.Is(err, store.ErrStale) || errors.Is(err, store.ErrConflict) {
		return run, planChanged(run.Number, err.Error())
	}
	if err != nil {
		return run, err
	}
	progress := &appsProgress{s: s, run: run}
	progress.run.State, progress.run.AppliedBy, progress.run.AppliedAt = store.RunDeploying, who, time.Now().UTC().Format(time.RFC3339Nano)
	var todo []appDeploy
	for i, c := range saved {
		o := appOutcome{App: c.App, Service: c.key(), Action: c.Action, State: "kept"}
		if c.policy != nil {
			p := *c.policy
			p.ServiceID = svcs[i].ID
			if _, err := s.backups.SetPolicy(ctx, p); err != nil {
				o.State, o.Note = "failed", "its backups couldn't be set: "+err.Error()
			}
		}
		if c.Waits != "" {
			o.State, o.Note = "waiting", c.Waits
		}
		if c.Deploy != "" {
			if o.State == "kept" {
				o.State = "deploying"
			}
			todo = append(todo, appDeploy{v: svcs[i], what: c.Deploy, from: c.From, renamed: c.Action == "rename", at: i})
		}
		progress.out = append(progress.out, o)
	}
	for _, c := range plan.Services {
		if c.Action == "release" {
			progress.out = append(progress.out, appOutcome{App: c.App, Service: c.key(), Action: c.Action, State: "kept", Note: "keeps running, managed by hand from now on"})
		}
	}
	if err := progress.save(ctx); err != nil {
		s.log.Warn("apps: record an apply", "err", err)
	}
	s.notify("environments")
	s.notify("services")
	s.notify("backups")
	s.notify("activity")
	done = func() {} // the deploys hold it from here
	answer := progress.view()
	go func() {
		defer s.applying.free()
		bg, cancel := context.WithTimeout(ctx, 2*time.Hour)
		defer cancel()
		s.deployApps(bg, todo, change.Actor, progress)
		progress.finish(ctx)
	}()
	return answer, nil
}

// appsTurn lets one apply run at a time.
type appsTurn struct {
	ch chan string
}

func newAppsTurn() appsTurn { return appsTurn{ch: make(chan string, 1)} }

// take returns who has the turn, or "" when it is the caller's now.
func (t appsTurn) take(who string) string {
	select {
	case t.ch <- who:
		return ""
	default:
	}
	select {
	case by := <-t.ch:
		t.ch <- by
		return by
	default:
		return "somebody"
	}
}

func (t appsTurn) free() { <-t.ch }

// appDeploy is one service to deploy; at is its place in the outcome.
type appDeploy struct {
	v       store.Service
	what    string
	from    string
	renamed bool
	at      int
}

func (s *Server) deployApps(ctx context.Context, todo []appDeploy, who string, p *appsProgress) {
	wave := func(list []appDeploy) {
		type started struct {
			at int
			op string
			ch <-chan store.Operation
		}
		var running []started
		for _, d := range list {
			op, err := s.startAppDeploy(ctx, d, who)
			if err != nil && mustWait(err) {
				var ch <-chan store.Operation
				if ch, err = s.deployLater(ctx, d.v, who); err == nil {
					running = append(running, started{at: d.at, ch: ch})
					continue
				}
			}
			if err != nil {
				p.set(ctx, d.at, "failed", errorText(err), "")
				continue
			}
			p.set(ctx, d.at, "deploying", "", op.ID)
			running = append(running, started{at: d.at, op: op.ID})
		}
		for _, r := range running {
			if r.ch != nil {
				select {
				case op, ok := <-r.ch:
					if !ok {
						p.set(ctx, r.at, "failed", "it could not be deployed after the operation it waited for", "")
						continue
					}
					if op.ID == "" {
						p.set(ctx, r.at, "waiting", "its server doesn't answer: it is deployed once it does", "")
						continue
					}
					r.op = op.ID
				case <-ctx.Done():
					p.set(ctx, r.at, "failed", "it took too long", "")
					continue
				}
			}
			op, err := s.waitOp(ctx, r.op)
			switch {
			case err != nil:
				p.set(ctx, r.at, "failed", err.Error(), r.op)
			case op.State != "succeeded":
				p.set(ctx, r.at, "failed", firstNonEmpty(op.Error, op.State), r.op)
			default:
				p.set(ctx, r.at, "deployed", "", r.op)
			}
		}
	}
	first := func(d appDeploy) bool { return d.v.Kind == spec.KindDatabase || d.v.Kind == spec.KindBucket }
	rest := slices.DeleteFunc(slices.Clone(todo), first)
	wave(slices.DeleteFunc(todo, func(d appDeploy) bool { return !first(d) }))
	wave(rest)
}

func (s *Server) startAppDeploy(ctx context.Context, d appDeploy, who string) (store.Operation, error) {
	v := d.v
	if d.what == "routes" {
		return s.startRoutes(ctx, v, who, "")
	}
	if d.renamed && v.Revision == v.DeployedRevision {
		return s.redeploySame(ctx, v, renameOpPrefix+d.from, who, "", fmt.Sprintf("renamed %s → %s; redeploying r%d under the new name", d.from, v.Name, v.DeployedRevision))
	}
	return s.startDeployAs(ctx, v, who)
}

// appsProgress keeps what an apply did so far on its run.
type appsProgress struct {
	s   *Server
	run store.AppRun
	out []appOutcome
}

func (p *appsProgress) view() store.AppRun {
	v := p.run
	v.Result, _ = json.Marshal(p.out)
	return v
}

func (p *appsProgress) save(ctx context.Context) error {
	return p.s.st.SetAppRun(context.WithoutCancel(ctx), p.view())
}

func (p *appsProgress) set(ctx context.Context, at int, state, note, op string) {
	o := &p.out[at]
	if o.State == "failed" && state != "failed" { // its backups
		state = "failed"
		note = firstNonEmpty(note, o.Note)
	}
	o.State, o.Note, o.OperationID = state, note, firstNonEmpty(op, o.OperationID)
	if err := p.save(ctx); err != nil {
		p.s.log.Warn("apps: record an apply", "err", err)
	}
}

func (p *appsProgress) finish(ctx context.Context) {
	p.run.State = store.RunDone
	for _, o := range p.out {
		if o.State == "failed" {
			p.run.State = store.RunFailed
		}
	}
	p.run.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	for try := 0; try < 20; try++ {
		if err := p.save(ctx); err == nil {
			break
		}
		time.Sleep(3 * time.Second) // the disk may be full
	}
	p.s.notify("services")
}

// ---- reads ----

// appView is one app of an apps file as the server has it.
type appView struct {
	App      string   `json:"app"`
	Services []string `json:"services"`
}

type appsFileView struct {
	File string        `json:"file"`
	Apps []appView     `json:"apps"`
	Last *store.AppRun `json:"lastApply,omitempty"`
}

// listAppsFiles: GET /api/v1/apps says which apps files manage what.
func (s *Server) listAppsFiles(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	files, err := s.st.AppFiles(ctx)
	if err != nil {
		return err
	}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	out := []appsFileView{}
	for _, f := range files {
		v := appsFileView{File: f, Apps: []appView{}}
		at := map[string]int{}
		for _, sv := range svcs {
			if sv.Managed == nil || sv.Managed.File != f {
				continue
			}
			i, ok := at[sv.Managed.App]
			if !ok {
				i = len(v.Apps)
				at[sv.Managed.App] = i
				v.Apps = append(v.Apps, appView{App: sv.Managed.App})
			}
			v.Apps[i].Services = append(v.Apps[i].Services, target(sv))
		}
		slices.SortFunc(v.Apps, func(a, b appView) int { return strings.Compare(a.App, b.App) })
		runs, err := s.st.AppRuns(ctx, f, true, 1)
		if err != nil {
			return err
		}
		if len(runs) > 0 {
			runs[0].Result = nil
			v.Last = &runs[0]
		}
		out = append(out, v)
	}
	writeJSON(w, 200, map[string]any{"files": out})
	return nil
}

// listAppRuns: GET /api/v1/apps/runs?file=&previews=1&limit=.
func (s *Server) listAppRuns(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit := 20
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 200 {
		limit = n
	}
	runs, err := s.st.AppRuns(r.Context(), q.Get("file"), q.Get("previews") != "1", limit)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"runs": runs})
	return nil
}

// getAppRun: GET /api/v1/apps/runs/{number}.
func (s *Server) getAppRun(w http.ResponseWriter, r *http.Request) error {
	n, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		return errf(400, "bad_request", "", "%q is not a number", r.PathValue("number"))
	}
	run, err := s.st.AppRun(r.Context(), n)
	if err != nil {
		return err
	}
	writeJSON(w, 200, run)
	return nil
}

// exportApps writes an apps file from services that run: POST
// /api/v1/apps/export {"id","apps":{"shop":["acme.production.api"]}}.
// "values" names variables and build arguments that are no secret (LOG_LEVEL,
// or api.LOG_LEVEL for one service): those go in with their value.
func (s *Server) exportApps(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ID     string              `json:"id"`
		Panel  string              `json:"panel"`
		Apps   map[string][]string `json:"apps"`
		Values []string            `json:"values"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	if !spec.ValidName(req.ID) {
		return errf(400, "bad_request", "lowercase letters, digits and dashes", "id: give the file a name of its own")
	}
	if len(req.Apps) == 0 {
		return errf(400, "bad_request", `{"apps": {"shop": ["acme.production.api", "acme.production.db"]}}`, "apps: say which services make up each app")
	}
	f := &stack.AppsFile{ID: req.ID, Panel: firstNonEmpty(req.Panel, s.eng.PanelHost(ctx), askedHost(r)), Apps: map[string]stack.App{}}
	if f.Panel == "" {
		return errf(400, "bad_request", "send it as panel", "the panel has no address yet")
	}
	policies := map[string]*stack.AppBackups{}
	notes := []string{}
	byHand := map[string]bool{}
	if s.backups != nil {
		c, err := s.backups.AppConfig(ctx)
		if err != nil {
			return err
		}
		for _, p := range c.Policies {
			switch {
			case p.NotNeeded:
				policies[p.ServiceID] = &stack.AppBackups{None: true}
			case p.Enabled && p.All:
				policies[p.ServiceID] = &stack.AppBackups{Hour: p.Hour}
			case p.Enabled:
				byHand[p.ServiceID] = true
			}
		}
	}
	seen := map[string]string{}
	found := map[string]bool{}
	for app, refs := range req.Apps {
		if !spec.ValidName(app) {
			return errf(400, "bad_request", "lowercase letters, digits and dashes", "%q can't name an app", app)
		}
		if len(refs) == 0 {
			return errf(400, "bad_request", "", "app %s names no services", app)
		}
		var a stack.App
		var named []stack.AppNamed
		used := map[string]bool{}
		var project string
		for _, ref := range refs {
			v, err := s.loadService(ctx, ref)
			if errors.Is(err, store.ErrNotFound) {
				return errf(404, "not_found", "name services as project.environment.name", "no service %s", ref)
			}
			if err != nil {
				return err
			}
			if o := seen[v.ID]; o != "" {
				return errf(400, "bad_request", "", "%s is in two apps", target(v))
			}
			seen[v.ID] = app
			if project == "" {
				project, a.Project, a.Environment = v.ProjectID, v.Project, v.Environment
			} else if a.Project != v.Project || a.Environment != v.Environment {
				return errf(400, "bad_request", "make two apps of them", "app %s has services in %s.%s and %s.%s", app, a.Project, a.Environment, v.Project, v.Environment)
			}
			sp := v.Spec
			if readOnly(r) && sp.Compose != nil && sp.Compose.Inline != "" {
				return errf(403, "read_only", "ask an admin to export it", "%s has an inline compose file, which read-only access can't see", target(v))
			}
			n := stack.AppNamed{Named: stack.Named{Name: v.Name, Spec: sp}, Backups: policies[v.ID]}
			n.Values = wantedValues(v.Name, sp, req.Values, found)
			if byHand[v.ID] {
				notes = append(notes, v.Name+": its backups cover a part of its data, which the file can't say; they stay as they are")
			}
			if sp.Image != "" {
				if n.DeploysPickTag, err = s.tagFromDeploys(ctx, v); err != nil {
					return err
				}
			}
			named = append(named, n)
			for _, e := range envRefs(sp) {
				used[e] = true
			}
		}
		inputs, err := s.st.Inputs(ctx, project)
		if err != nil {
			return err
		}
		for k := range used {
			if a.Inputs == nil {
				a.Inputs = map[string]stack.Input{}
			}
			a.Inputs[k] = stack.Input{Description: inputs[k].Description}
		}
		var more []string
		a.Services, more = stack.ExportApp(named)
		notes = append(notes, more...)
		f.Apps[app] = a
	}
	for _, name := range req.Values {
		if !found[name] {
			return errf(400, "bad_request", "name it as LOG_LEVEL, or api.LOG_LEVEL for one service; build secrets never go in", "values: no service in the file has a variable or build argument %q", name)
		}
	}
	slices.Sort(notes)
	text := f.Marshal()
	if _, err := stack.ParseApps(text); err != nil {
		notes = append(notes, "the file needs a correction before it can be applied: "+err.Error())
	}
	writeJSON(w, 200, map[string]any{"file": json.RawMessage(text), "text": string(text), "notes": notes})
	return nil
}

// wantedValues are the variables and build arguments of a service that names
// ask for, and marks those names as found.
func wantedValues(service string, sp *spec.Service, names []string, found map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		k := name
		if s, rest, ok := strings.Cut(name, "."); ok {
			if s != service {
				continue
			}
			k = rest
		}
		_, has := sp.Env[k]
		if !has && sp.Build != nil {
			_, has = sp.Build.Args[k]
		}
		if has {
			out[k], found[name] = true, true
		}
	}
	return out
}

// tagFromDeploys: deploys with an image of their own chose the tag before.
func (s *Server) tagFromDeploys(ctx context.Context, v store.Service) (bool, error) {
	deps, err := s.st.Deployments(ctx, v.ID, 50)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(deps, func(o store.Operation) bool { return strings.HasPrefix(o.Kind, "deploy ") }), nil
}

// startRoutes applies a domain-only change without touching containers.
func (s *Server) startRoutes(ctx context.Context, v store.Service, who, idem string) (store.Operation, error) {
	return s.runner.Start(ctx, ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "update routes", Actor: who, Revision: v.Revision,
		Steps: []string{"Update routes"}, IdemKey: idem,
	}, func(ctx context.Context, rep *ops.Reporter) error {
		rep.Step("Update routes")
		if err := s.st.MarkDeployed(ctx, v.ID, v.Revision, v.LiveImage); err != nil {
			return err
		}
		_ = s.st.SetOpImage(ctx, rep.OpID(), v.LiveImage)
		return s.eng.SyncRoutes(ctx)
	})
}

// appSaid is what the apps file says about a managed service, and the fields
// of its spec it sets.
func (s *Server) appSaid(ctx context.Context, v store.Service) (stack.Extra, []string, bool) {
	if v.Managed == nil {
		return stack.Extra{}, nil, false
	}
	d, err := s.st.Declaration(ctx, v.ID)
	if err != nil {
		return stack.Extra{}, nil, false
	}
	x, _, err := stack.SplitExtra(d.Said)
	return x, stack.Fields(d.Said), err == nil
}

// sameImage: only the tag or digest differs.
func sameImage(a, b string) bool { return engine.ImageRepository(a) == engine.ImageRepository(b) }
