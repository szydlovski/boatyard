package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"boatyard/internal/spec"
	"boatyard/internal/stack"
	"boatyard/internal/store"
)

// Preview keys let a CI job preview one apps file, and nothing else. A key
// names the file and the projects it may look at; it can't apply, deploy or
// read anything besides what its previews say.

const (
	settingPreviewKeys = "preview-keys"
	previewKeyPrefix   = "pfp_"
)

type planKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Hash      string    `json:"hash,omitempty"`
	File      string    `json:"file"`
	Projects  []string  `json:"projects"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	LastUsed  time.Time `json:"lastUsed,omitzero"`
}

var previewKeyMu sync.Mutex // serializes changes to the stored list

func (s *Server) previewKeys(ctx context.Context) ([]planKey, error) {
	if s.st == nil {
		return nil, nil
	}
	b, err := s.st.Setting(ctx, settingPreviewKeys)
	if errors.Is(err, store.ErrNotFound) || err == nil && len(b) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ks []planKey
	return ks, json.Unmarshal(b, &ks)
}

func (s *Server) changePreviewKeys(ctx context.Context, change func([]planKey) []planKey) error {
	previewKeyMu.Lock()
	defer previewKeyMu.Unlock()
	ks, err := s.previewKeys(ctx)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(change(ks))
	return s.st.SetSetting(ctx, settingPreviewKeys, b)
}

func (s *Server) previewKeyIdentity(ctx context.Context, got string) (identity, bool) {
	if !strings.HasPrefix(got, previewKeyPrefix) {
		return identity{}, false
	}
	ks, err := s.previewKeys(ctx)
	if err != nil {
		return identity{}, false
	}
	hash := []byte(hashSecret(got))
	for _, k := range ks {
		if subtle.ConstantTimeCompare(hash, []byte(k.Hash)) != 1 {
			continue
		}
		if now := time.Now().UTC(); now.Sub(k.LastUsed) > 5*time.Minute {
			_ = s.changePreviewKeys(ctx, func(ks []planKey) []planKey {
				for i := range ks {
					if ks[i].ID == k.ID {
						ks[i].LastUsed = now
					}
				}
				return ks
			})
		}
		return identity{Kind: "preview-key", Who: "preview key", Actor: k.Name + " (preview key)", AppsFile: k.File, Projects: append([]string{}, k.Projects...), ReadOnly: true}, true
	}
	return identity{}, false
}

func previewKeyAllowed(r *http.Request) *apiError {
	if r.Pattern == "POST /api/v1/apps/plan" {
		return nil
	}
	return errf(403, "preview_only", "apply from a computer, signed in with boatyard login", "a preview key can only preview its apps file")
}

// previewKeyCovers refuses a preview key everything but its own file and
// projects.
func (s *Server) previewKeyCovers(ctx context.Context, f *stack.AppsFile) error {
	id, ok := identityOf(ctx)
	if !ok || id.AppsFile == "" {
		return nil
	}
	if f.ID != id.AppsFile {
		return errf(403, "not_allowed", "make a preview key for this file (boatyard tokens create-preview)", "this preview key is for the apps file %s, not %s", id.AppsFile, f.ID)
	}
	check := func(project, why string) error {
		if slices.Contains(id.Projects, project) {
			return nil
		}
		return errf(403, "not_allowed", "make a preview key that covers it (boatyard tokens create-preview)", "%s, which this preview key may not look at", why)
	}
	for name, a := range f.Apps {
		if err := check(a.Project, "app "+name+" is in the project "+a.Project); err != nil {
			return err
		}
	}
	// What the file had before shows up too, as let go.
	had, err := s.st.Declarations(ctx, f.ID)
	if err != nil {
		return err
	}
	for _, d := range had {
		if v, err := s.st.Service(ctx, d.ServiceID); err == nil {
			if err := check(v.Project, "app "+d.App+" has services in another project"); err != nil {
				return err
			}
		}
	}
	return nil
}

// hideOthers takes out of a plan what it says about services outside it:
// who has a domain or a port that is taken.
func hideOthers(p *appsPlan) {
	var problems []string
	for i := range p.Services {
		c := &p.Services[i]
		if c.taken {
			c.Error = "a domain, port or stack name it asks for is taken by another service; the preview on your computer says which"
		}
		if c.Error != "" {
			problems = append(problems, c.key()+" (app "+c.App+"): "+c.Error)
		}
	}
	for _, m := range p.Problems {
		if !slices.ContainsFunc(p.Services, func(c appChange) bool { return c.Error != "" && strings.HasPrefix(m, c.key()+" (app ") }) {
			problems = append(problems, m)
		}
	}
	p.Problems = append([]string{}, problems...)
}

func (s *Server) listPreviewKeys(w http.ResponseWriter, r *http.Request) error {
	ks, err := s.previewKeys(r.Context())
	if err != nil {
		return err
	}
	out := []planKey{}
	for _, k := range ks {
		k.Hash = ""
		out = append(out, k)
	}
	writeJSON(w, 200, out)
	return nil
}

// createPreviewKey makes a key for one apps file: POST
// {"name":"GitHub","file":"main-server","projects":["acme"]}. The answer
// shows it once.
func (s *Server) createPreviewKey(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name     string   `json:"name"`
		File     string   `json:"file"`
		Projects []string `json:"projects"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 60 {
		return errf(400, "bad_request", `say what uses it, e.g. "GitHub Actions"`, "the key needs a name of at most 60 characters")
	}
	if !spec.ValidName(req.File) {
		return errf(400, "bad_request", "it is the file's id", "file: say which apps file it is for")
	}
	if len(req.Projects) == 0 {
		return errf(400, "bad_request", "name every project the file has apps in, also one it is still to create", "a preview key needs at least one project")
	}
	k := planKey{ID: store.NewID("pvk"), Name: req.Name, File: req.File, CreatedAt: time.Now().UTC(), CreatedBy: actor(r)}
	for _, p := range req.Projects {
		if !spec.ValidName(p) {
			return errf(400, "bad_request", "lowercase letters, digits and dashes", "%q is not a project name", p)
		}
		if !slices.Contains(k.Projects, p) {
			k.Projects = append(k.Projects, p)
		}
	}
	key := previewKeyPrefix + randomString(32)
	k.Hash = hashSecret(key)
	if err := s.changePreviewKeys(r.Context(), func(ks []planKey) []planKey { return append(ks, k) }); err != nil {
		return err
	}
	s.log.Info("preview key created", "name", k.Name, "file", k.File, "by", actor(r), "ip", s.clientIP(r))
	k.Hash = ""
	writeJSON(w, 201, struct {
		planKey
		Token string `json:"token"`
	}{k, key})
	return nil
}

func (s *Server) deletePreviewKey(w http.ResponseWriter, r *http.Request) error {
	id, found := r.PathValue("id"), false
	err := s.changePreviewKeys(r.Context(), func(ks []planKey) []planKey {
		return slices.DeleteFunc(ks, func(k planKey) bool {
			found = found || k.ID == id
			return k.ID == id
		})
	})
	if err != nil {
		return err
	}
	if !found {
		return errf(404, "not_found", "", "no preview key %s", id)
	}
	s.log.Info("preview key removed", "id", id, "by", actor(r))
	w.WriteHeader(204)
	return nil
}
