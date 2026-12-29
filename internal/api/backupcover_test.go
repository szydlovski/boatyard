package api

import (
	"strings"
	"testing"
)

// What a backup job covers, what it misses, and the reminders about both.
func TestBackupCoverage(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var db createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "db", "deploy": true, "spec": map[string]any{"kind": "database",
		"database": map[string]any{"engine": "postgres", "version": "17", "database": "one", "databases": []any{map[string]any{"name": "two"}}}}}, &db)
	f.waitOp(db.Operation.ID)
	view := func(body map[string]any) appServiceView {
		t.Helper()
		var v backupsView
		f.want(200, "PUT", "/api/v1/backups/apps/services/"+db.Service.ID, body, &v)
		for _, s := range v.Apps.Services {
			if s.ServiceID == db.Service.ID {
				return s
			}
		}
		t.Fatal("not listed")
		return appServiceView{}
	}
	told := func(level, part string) bool {
		t.Helper()
		f.s.slow.mu.Lock()
		f.s.slow.at, f.s.slow.items = f.s.slow.at.AddDate(-1, 0, 0), nil
		f.s.slow.mu.Unlock()
		var items []attentionItem
		f.want(200, "GET", "/api/v1/attention", nil, &items)
		for _, it := range items {
			if it.Kind == "unprotected" && it.Level == level && strings.Contains(it.Message, part) {
				return true
			}
		}
		return false
	}
	v := view(map[string]any{"enabled": true, "hour": 2, "databases": []string{"one"}})
	if v.Uncovered == nil || strings.Join(v.Uncovered.Databases, ",") != "two" || !told(levelWarn, "leaves out two") {
		t.Fatalf("%+v", v.Uncovered)
	}
	if v = view(map[string]any{"enabled": true, "hour": 2, "databases": []string{"one"}, "skipDatabases": []string{"two"}}); v.Uncovered != nil || told(levelWarn, "leaves out") {
		t.Fatalf("%+v", v.Uncovered)
	}
	if v = view(map[string]any{"enabled": true, "hour": 2, "all": true}); v.Uncovered != nil || strings.Join(v.Policy.Databases, ",") != "one,two" {
		t.Fatalf("%+v %+v", v.Uncovered, v.Policy)
	}
	if view(map[string]any{"enabled": false, "hour": 2, "all": true}); !told(levelWarn, "is paused") {
		t.Fatal("nobody hears of the paused job")
	}
	if v = view(map[string]any{"notNeeded": true, "hour": 2}); v.Policy == nil || !v.Policy.NotNeeded || told(levelWarn, "acme") || told(levelHint, "acme.production.db") {
		t.Fatalf("%+v", v.Policy)
	}
	f.want(400, "POST", "/api/v1/backups/run", map[string]any{"kind": "apps", "services": []string{db.Service.ID}}, nil)
	if view(map[string]any{"enabled": false}); !told(levelHint, "has no backups") {
		t.Fatal("no hint without a job")
	}
}
