package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"boatyard/internal/store"
)

// What needs attention, worked out in one place: the panel's overview, the
// MCP overview and reports to Boatyard Bridge all show this list.

const (
	levelBad  = "bad"  // people are affected now
	levelWarn = "warn" // something didn't happen, or won't
	levelHint = "hint" // worth doing; only assistants are told
)

// attentionItem is one thing to look at.
type attentionItem struct {
	// Kind is down, unhealthy, site, failed, undeployed, input, server,
	// backups, tailscale or unprotected.
	Kind  string `json:"kind"`
	Level string `json:"level"`
	// What it is about: project.environment.name, or a server's name.
	What    string `json:"what,omitempty"`
	Message string `json:"message"`

	ServiceID string `json:"serviceId,omitempty"`
	ServerID  string `json:"serverId,omitempty"`
	// Operation is the failed one behind it, Tries how often in a row it
	// failed.
	Operation *store.Operation `json:"operation,omitempty"`
	Tries     int              `json:"tries,omitempty"`
}

// slowAttention is the part that takes a look at every volume and variable,
// and changes rarely.
type slowAttention struct {
	mu    sync.Mutex
	at    time.Time
	items []attentionItem
}

// attention lists what needs a look, the worst first. svcs are all
// services; what is slow to find out may be as old as maxAge.
func (s *Server) attention(ctx context.Context, svcs []ServiceView, maxAge time.Duration) ([]attentionItem, error) {
	ops, err := s.st.Ops(ctx, store.OpFilter{}, 200)
	if err != nil {
		return nil, err
	}
	out := s.attentionServices(ctx, svcs, ops, time.Now())
	servers, err := s.st.RemoteServers(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, r := range servers {
		v := remoteView(r, now)
		v.reach(s.reach(r.ID))
		if v.Status == "online" || v.Status == "waiting" {
			continue
		}
		msg := "it hasn't reported since " + r.LastSeen.UTC().Format("2 Jan 15:04 UTC")
		if v.Problem != "" {
			msg = v.Problem
		}
		out = append(out, attentionItem{Kind: "server", Level: levelBad, What: r.Name, ServerID: r.ID, Message: "server " + r.Name + " is " + v.Status + ": " + msg})
	}
	out = append(out, s.attentionTailscale(ctx, svcs, now)...)
	out = append(out, s.attentionSlow(ctx, maxAge)...)
	rank := map[string]int{levelBad: 0, levelWarn: 1, levelHint: 2}
	slices.SortStableFunc(out, func(a, b attentionItem) int { return rank[a.Level] - rank[b.Level] })
	return out, nil
}

func isDeployOp(kind string) bool { return kind == "deploy" || strings.HasPrefix(kind, "deploy ") }

func (s *Server) attentionServices(ctx context.Context, svcs []ServiceView, ops []store.Operation, now time.Time) []attentionItem {
	out := []attentionItem{}
	// A failure counts while it is the service's latest operation, for a day.
	latest := map[string]bool{}
	failed := map[string]*store.Operation{}
	seen := map[string]bool{} // failures someone dismissed
	var order []string
	for i, o := range ops {
		if latest[o.Target] {
			continue
		}
		latest[o.Target] = true
		at, _ := time.Parse(time.RFC3339Nano, o.CreatedAt)
		switch {
		case o.State != "failed" || o.Error == "cancelled" || now.Sub(at) > 24*time.Hour:
		case o.DismissedAt != "":
			seen[o.ServiceID] = true
		default:
			failed[o.ServiceID] = &ops[i]
			order = append(order, o.ServiceID)
		}
	}
	tries := func(o *store.Operation) (n int) {
		for _, x := range ops {
			if x.Target != o.Target {
				continue
			}
			if x.State != "failed" {
				break
			}
			if x.Kind == o.Kind || isDeployOp(x.Kind) && isDeployOp(o.Kind) {
				n++
			}
		}
		return n
	}
	why := func(o *store.Operation) string {
		e := o.Error
		if e == "" {
			e = "unknown error"
		}
		return fmt.Sprintf("the last %s failed: %s", strings.Fields(o.Kind + " operation")[0], e)
	}
	for _, v := range svcs {
		it := attentionItem{What: target(v.Service), ServiceID: v.ID}
		state := v.Status.State
		switch {
		case v.DeployedRevision == 0 || v.Desired != "running" || v.ActiveOpID != "":
			continue
		case state != "running":
			it.Kind, it.Level, it.Message = "down", levelBad, it.What+" is "+string(state)
			if o := failed[v.ID]; o != nil {
				it.Operation, it.Tries = o, tries(o)
				it.Message += "; " + why(o)
				delete(failed, v.ID)
			}
		case v.Status.Health == "unhealthy":
			it.Kind, it.Level, it.Message = "unhealthy", levelBad, it.What+" is unhealthy"
		default:
			continue
		}
		out = append(out, it)
	}
	if s.alerts != nil {
		for _, k := range s.alerts.OpenKeys(ctx, siteProblem) {
			id, host, _ := strings.Cut(strings.TrimPrefix(k, siteProblem), " ")
			for _, v := range svcs {
				if v.ID == id {
					out = append(out, attentionItem{Kind: "site", Level: levelBad, What: target(v.Service), ServiceID: id, Message: host + " doesn't answer its uptime check"})
				}
			}
		}
	}
	for _, id := range order {
		if o := failed[id]; o != nil {
			out = append(out, attentionItem{Kind: "failed", Level: levelWarn, What: o.Target, ServiceID: id, Operation: o, Tries: tries(o), Message: o.Target + ": " + why(o)})
		}
	}
	for _, v := range svcs {
		if v.Pending && v.ActiveOpID == "" && !seen[v.ID] && !slices.ContainsFunc(out, func(x attentionItem) bool { return x.ServiceID == v.ID && x.Operation != nil }) {
			out = append(out, attentionItem{Kind: "undeployed", Level: levelWarn, What: target(v.Service), ServiceID: v.ID, Message: target(v.Service) + " has saved changes that aren't deployed"})
		}
	}
	return out
}

func (s *Server) attentionSlow(ctx context.Context, maxAge time.Duration) []attentionItem {
	c := &s.slow
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < maxAge {
		return c.items
	}
	var out []attentionItem
	if ps, err := s.st.Projects(ctx); err == nil {
		for _, p := range ps {
			v, err := s.projectVars(ctx, p)
			if err != nil {
				continue
			}
			for _, n := range v.Needed {
				out = append(out, attentionItem{Kind: "input", Level: levelWarn, What: p.Name + "." + n.Environment, Message: fmt.Sprintf("%s needs input %s in %s", p.Name, n.Name, n.Environment)})
			}
		}
	}
	if s.backups != nil {
		if b, err := s.backupsState(ctx); err == nil {
			for i, w := range []string{b.System.Warning, b.Apps.Warning} {
				if w != "" && (i == 0 || w != b.System.Warning) {
					out = append(out, attentionItem{Kind: "backups", Level: levelWarn, Message: w})
				}
			}
			if stale, err := s.backups.Stale(ctx, time.Now()); err == nil {
				for _, j := range stale {
					last := "has never had one"
					if !j.LastGood.IsZero() {
						last = "had its last good one on " + j.LastGood.Local().Format("2 Jan at 15:04")
					}
					out = append(out, attentionItem{Kind: "backups", Level: levelBad, What: j.Service, ServiceID: j.ServiceID,
						Message: fmt.Sprintf("%s %s, though its daily backup is on", j.Service, last)})
				}
			}
			for _, j := range b.Apps.Services {
				const quiet = "; say it isn't needed in its backup job to end this reminder"
				p := j.Policy
				switch {
				case p != nil && p.NotNeeded:
				case p != nil && !p.Enabled && !p.Empty():
					out = append(out, attentionItem{Kind: "unprotected", Level: levelWarn, What: j.Service, ServiceID: j.ServiceID,
						Message: j.Service + " is not being backed up: its backup job is paused" + quiet})
				case j.Uncovered != nil && len(j.Uncovered.Databases) > 0:
					out = append(out, attentionItem{Kind: "unprotected", Level: levelWarn, What: j.Service, ServiceID: j.ServiceID,
						Message: fmt.Sprintf("the backup job of %s leaves out %s: nobody picked or skipped it", j.Service, strings.Join(j.Uncovered.Databases, ", "))})
				case j.Uncovered != nil:
					out = append(out, attentionItem{Kind: "unprotected", Level: levelHint, What: j.Service, ServiceID: j.ServiceID,
						Message: fmt.Sprintf("the backup job of %s leaves out the volume %s: nobody picked or skipped it", j.Service, strings.Join(j.Uncovered.Volumes, ", "))})
				case p == nil && j.Kind != "database" && j.Kind != "bucket":
					out = append(out, attentionItem{Kind: "unprotected", Level: levelHint, What: j.Service, ServiceID: j.ServiceID,
						Message: fmt.Sprintf("%s keeps data in volumes and has no backups: backups service=%s enabled=true turns on a daily one, notNeeded=true ends this reminder", j.Service, j.Service)})
				case p == nil:
					out = append(out, attentionItem{Kind: "unprotected", Level: levelHint, What: j.Service, ServiceID: j.ServiceID,
						Message: fmt.Sprintf("%s (%s) has no backups: backups service=%s enabled=true turns on a daily one", j.Service, j.Kind, j.Service)})
				}
			}
		}
	}
	if ctx.Err() == nil { // else half of it may be missing
		c.items, c.at = out, time.Now()
	}
	return out
}

// getAttention: GET /api/v1/attention?project=&environment=
func (s *Server) getAttention(w http.ResponseWriter, r *http.Request) error {
	svcs, err := s.servicesView(r.Context(), store.ServiceFilter{})
	if err != nil {
		return err
	}
	items, err := s.attention(r.Context(), svcs, 10*time.Second)
	if err != nil {
		return err
	}
	if ref := r.URL.Query().Get("project"); ref != "" {
		p, err := s.st.Project(r.Context(), ref)
		if err != nil {
			return err
		}
		env := r.URL.Query().Get("environment")
		for _, e := range p.Environments {
			if e.ID == env {
				env = e.Name
			}
		}
		prefix := p.Name + "." + env
		items = slices.DeleteFunc(slices.Clone(items), func(x attentionItem) bool {
			return x.Kind == "server" || x.Kind == "backups" || x.What != prefix && !strings.HasPrefix(x.What, strings.TrimSuffix(prefix, ".")+".")
		})
	}
	if items == nil {
		items = []attentionItem{}
	}
	writeJSON(w, 200, items)
	return nil
}
