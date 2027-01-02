package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestExportTextRedactedWithFile: a stack export returns the document twice,
// structured under "file" and as pretty text under "text". A secret kept in
// the structured copy must not survive in the text copy.
func TestExportTextRedactedWithFile(t *testing.T) {
	const leak = "s3cr3t-inline-value"
	file := map[string]any{
		"services": map[string]any{
			"api": map[string]any{
				"kind": "image",
				"env":  map[string]any{"API_KEY": "${{secret.db}}-" + leak},
			},
		},
	}
	fb, _ := marshal(file)
	resp := map[string]any{
		"file":  file,
		"text":  string(fb), // the raw, unredacted document
		"notes": []any{},
	}

	out, err := json.Marshal(Redact(resp))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), leak) {
		t.Fatalf("an inline secret survived in the export: %s", out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if text, _ := got["text"].(string); !strings.Contains(text, Hidden) {
		t.Errorf("the text copy was not redacted: %q", text)
	}
}

// TestExportedAppsFileIsUsable: names that sound like secrets, and plain
// references, come back as they are; every value stays hidden.
func TestExportedAppsFileIsUsable(t *testing.T) {
	service := func() map[string]any {
		return map[string]any{
			"image": "nginx:1", "imageTag": "deploy",
			"env": map[string]any{
				"DATABASE_URL": "${{db.url}}", "SESSION_SECRET": "${{ env.SESSION_SECRET }}",
				"MIXED": "postgres://app:leak1@${{db.host}}/app", "TWO": "${{db.user}}leak2${{db.password}}",
				"NOT_A_REF": "${{leak3}}", "PLAIN": "leak4",
			},
			"build":    map[string]any{"args": map[string]any{"REF": "${{web.url}}", "ARG": "leak5"}, "secrets": map[string]any{"NPM_TOKEN": "leak6"}},
			"database": map[string]any{"engine": "postgres", "password": "leak7"},
			"files":    []any{map[string]any{"secret": true, "target": "/x", "content": "leak8"}},
			"token":    "leak9",
		}
	}
	file := map[string]any{"id": "main", "apps": map[string]any{
		"secret-santa": map[string]any{
			"project":  "password-tools",
			"inputs":   map[string]any{"SESSION_SECRET": map[string]any{"generate": true}, "API_TOKEN": "from the dashboard"},
			"services": map[string]any{"token-api": service(), "headers": service(), "build": service()},
		},
	}}
	text, _ := marshal(file)
	out, _ := Redact(map[string]any{"file": file, "text": string(text)}).(map[string]any)
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "leak") {
		t.Fatalf("a value is shown: %s", b)
	}
	var got struct {
		Apps map[string]struct {
			Project  string
			Inputs   map[string]any
			Services map[string]struct {
				ImageTag string
				Env      map[string]string
				Build    struct{ Args map[string]string }
			}
		}
	}
	if err := json.Unmarshal([]byte(out["text"].(string)), &got); err != nil {
		t.Fatal(err)
	}
	app := got.Apps["secret-santa"]
	if app.Project != "password-tools" || app.Inputs["API_TOKEN"] != "from the dashboard" || len(app.Services) != 3 {
		t.Fatalf("%+v", app)
	}
	for name, s := range app.Services {
		if s.ImageTag != "deploy" || s.Env["DATABASE_URL"] != "${{db.url}}" || s.Env["SESSION_SECRET"] != "${{ env.SESSION_SECRET }}" ||
			s.Env["MIXED"] != Hidden || s.Env["PLAIN"] != Hidden || s.Build.Args["REF"] != "${{web.url}}" {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// Only what is keyed by names is taken for one: lists, single values and
// shared variables stay hidden.
func TestNamesDontOpenSecrets(t *testing.T) {
	src := `{"services":[{"name":"a","token":"leak1","apiSecret":{"x":"leak2"}}],"apps":{"token":"leak3","secret":["leak4"]},
		"shared":{"environmentId":"env_1","vars":{"A":"${{db.url}}","B":"leak5"}},"token":{"value":"leak6"}}`
	out := string(RedactJSON([]byte(src)))
	if strings.Contains(out, "leak") || strings.Contains(out, "${{") {
		t.Errorf("shown: %s", out)
	}
}
