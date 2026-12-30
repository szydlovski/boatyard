package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"boatyard/internal/engine"
	"boatyard/internal/store"
)

func TestAttentionServices(t *testing.T) {
	f := fullServer(t)
	now := time.Now()
	view := func(id, name, state string, change func(*ServiceView)) ServiceView {
		v := ServiceView{Service: store.Service{ID: id, Project: "acme", Environment: "prod", Name: name, DeployedRevision: 1, Desired: "running"}}
		v.Status.State = state
		if change != nil {
			change(&v)
		}
		return v
	}
	op := func(name, kind, state string, ago time.Duration, change func(*store.Operation)) store.Operation {
		o := store.Operation{ID: name + kind + ago.String(), ServiceID: "svc_" + name, Target: "acme.prod." + name, Kind: kind, State: state, Error: "boom", CreatedAt: now.Add(-ago).Format(time.RFC3339Nano)}
		if change != nil {
			change(&o)
		}
		return o
	}
	pending := func(v *ServiceView) { v.Pending = true }
	svcs := []ServiceView{
		view("svc_ok", "ok", "running", nil),
		view("svc_down", "down", "exited", nil),
		view("svc_busy", "busy", "exited", func(v *ServiceView) { v.ActiveOpID = "op" }),
		view("svc_stopped", "stopped", "exited", func(v *ServiceView) { v.Desired = "stopped" }),
		view("svc_new", "new", "new", func(v *ServiceView) { v.DeployedRevision = 0 }),
		view("svc_sick", "sick", "running", func(v *ServiceView) { v.Status = engine.Status{State: "running", Health: "unhealthy"} }),
		view("svc_bad", "bad", "running", pending), // its failed deploy says it already
		view("svc_edited", "edited", "running", pending),
		view("svc_seen", "seen", "running", pending),
		view("svc_fixed", "fixed", "running", nil),
		view("svc_old", "old", "running", nil),
	}
	ops := []store.Operation{ // newest first
		op("down", "restart", "failed", time.Minute, nil),
		op("bad", "deploy abc", "failed", time.Minute, nil),
		op("bad", "deploy", "failed", 2*time.Minute, nil),
		op("bad", "deploy", "succeeded", 3*time.Minute, nil),
		op("bad", "deploy", "failed", 4*time.Minute, nil),
		op("seen", "deploy", "failed", time.Minute, func(o *store.Operation) { o.DismissedAt = "now" }),
		op("fixed", "deploy", "succeeded", time.Minute, nil),
		op("fixed", "deploy", "failed", 2*time.Minute, nil),
		op("old", "deploy", "failed", 25*time.Hour, nil),
		op("ok", "deploy", "failed", time.Minute, func(o *store.Operation) { o.Error = "cancelled" }),
	}
	var got []string
	items := f.s.attentionServices(context.Background(), svcs, ops, now)
	for _, x := range items {
		got = append(got, x.Kind+" "+x.What)
	}
	want := "down acme.prod.down, unhealthy acme.prod.sick, failed acme.prod.bad, undeployed acme.prod.edited"
	if g := strings.Join(got, ", "); g != want {
		t.Fatalf("%s\nwant %s", g, want)
	}
	if items[0].Operation == nil || items[0].Message != "acme.prod.down is exited; the last restart failed: boom" {
		t.Errorf("%+v", items[0])
	}
	if items[2].Tries != 2 || items[2].Message != "acme.prod.bad: the last deploy failed: boom" {
		t.Errorf("%+v", items[2])
	}
}

// The list the API answers with: servers out of reach first, then backups,
// and only what belongs to a project when asked for one.
func TestAttentionList(t *testing.T) {
	f := fullServer(t)
	ctx := context.Background()
	r, err := f.st.CreateServer(ctx, "node2", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.TouchServer(ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DB().Exec(`UPDATE servers SET last_seen=? WHERE id=?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), r.ID); err != nil {
		t.Fatal(err)
	}
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var all, some []attentionItem
	f.want(200, "GET", "/api/v1/attention", nil, &all)
	if len(all) < 2 || all[0].Kind != "server" || all[0].ServerID != r.ID || !strings.Contains(all[0].Message, "node2 is offline") || all[1].Kind != "backups" {
		t.Errorf("%+v", all)
	}
	f.want(200, "GET", "/api/v1/attention?project=acme&environment=production", nil, &some)
	if len(some) != 0 {
		t.Errorf("%+v", some)
	}
	f.want(404, "GET", "/api/v1/attention?project=none", nil, nil)
}
