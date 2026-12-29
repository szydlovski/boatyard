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
