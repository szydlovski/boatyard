package stack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// AppNamed is one service for ExportApp, with what an apps file can say
// besides its spec.
type AppNamed struct {
	Named
	Backups        *AppBackups // nil: nothing decided
	DeploysPickTag bool
}

// ExportApp writes services that run as they look in an apps file. Like
// Export it leaves values out; notes says what stays in Boatyard.
func ExportApp(svcs []AppNamed) (map[string]json.RawMessage, []string) {
	var plain []Named
	for _, n := range svcs {
		plain = append(plain, n.Named)
	}
	f, notes := export(&File{}, plain, "")
	out := map[string]json.RawMessage{}
	for _, n := range svcs {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(f.Services[n.Name], &m)
		if n.Spec.Git != nil && strings.HasPrefix(n.Spec.Git.Repo, uploadPrefix) {
			delete(m, "git")
			delete(m, "autoDeploy")
			m["source"], _ = json.Marshal(SourceUpload)
		}
		if n.DeploysPickTag && n.Spec.Image != "" {
			m["imageTag"], _ = json.Marshal(TagFromDeploys)
		}
		if n.Backups != nil {
			m["backups"], _ = json.Marshal(n.Backups)
		}
		for _, p := range n.Spec.Ports {
			if p.Public > 0 {
				notes = append(notes, fmt.Sprintf("%s: port %d stays on the server's port %d; add public to a port to choose it in the file", n.Name, p.Port, p.Public))
			}
		}
		out[n.Name], _ = json.Marshal(m)
	}
	return out, notes
}

// Marshal writes the file as people read it.
func (f *AppsFile) Marshal() []byte {
	type app struct {
		Project     string           `json:"project"`
		Environment string           `json:"environment"`
		Description string           `json:"description,omitempty"`
		Inputs      map[string]Input `json:"inputs,omitempty"`
		Services    map[string]any   `json:"services"`
	}
	out := struct {
		ID          string         `json:"id"`
		Panel       string         `json:"panel"`
		Description string         `json:"description,omitempty"`
		Apps        map[string]app `json:"apps"`
	}{f.ID, f.Panel, f.Description, map[string]app{}}
	for id, a := range f.Apps {
		o := app{a.Project, a.Environment, a.Description, a.Inputs, map[string]any{}}
		for name, raw := range a.Services {
			var v any
			_ = json.Unmarshal(raw, &v)
			o.Services[name] = v
		}
		out.Apps[id] = o
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return buf.Bytes()
}
