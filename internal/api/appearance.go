package api

import (
	"errors"
	"net/http"
	"strings"

	"boatyard/internal/brand"
	"boatyard/internal/store"
)

// The instance's look: name, icon, theme. Reading it needs no sign-in,
// because the sign-in page and the installed app's manifest use it too.

func (s *Server) getAppearance(w http.ResponseWriter, r *http.Request) error {
	a, err := brand.Load(r.Context(), s.st)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

func (s *Server) putAppearance(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name    string `json:"name"`
		Theme   string `json:"theme"`
		Accent  string `json:"accent"`
		Density int    `json:"density"`
		Radius  int    `json:"radius"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	a, err := brand.Save(r.Context(), s.st, brand.Appearance{Name: req.Name, Theme: req.Theme, Accent: req.Accent, Density: req.Density, Radius: req.Radius})
	if err != nil {
		return errf(400, "invalid_appearance", "", "%v", err)
	}
	s.log.Info("panel appearance changed", "name", a.Name, "theme", a.Theme, "by", actor(r))
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

func (s *Server) putIcon(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		PNG    []byte `json:"png"` // base64
		Kind   string `json:"kind"`
		Letter string `json:"letter"`
		Color  string `json:"color"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	a, err := brand.SetIcon(r.Context(), s.st, req.PNG, brand.Icon{Kind: req.Kind, Letter: req.Letter, Color: strings.ToLower(req.Color)})
	if err != nil {
		return errf(400, "invalid_icon", "send a square PNG, 512×512 works best", "%v", err)
	}
	s.log.Info("panel icon changed", "kind", req.Kind, "by", actor(r))
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

func (s *Server) deleteIcon(w http.ResponseWriter, r *http.Request) error {
	a, err := brand.ClearIcon(r.Context(), s.st)
	if err != nil {
		return err
	}
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

func (s *Server) look() brand.Web {
	return brand.Web{Store: s.st, Panel: s.panel, About: ", a Boatyard server: deploys, services, backups and alerts.", Log: s.log}
}

func (s *Server) brandIcon(w http.ResponseWriter, r *http.Request) error {
	if err := s.look().Icon(w, r); errors.Is(err, store.ErrNotFound) {
		return errf(404, "not_found", "", "no such icon")
	} else if err != nil {
		return err
	}
	return nil
}

func (s *Server) manifest(w http.ResponseWriter, r *http.Request) error {
	if err := s.look().Manifest(w, r); errors.Is(err, store.ErrNotFound) {
		return errf(404, "not_found", "", "no manifest")
	} else if err != nil {
		return err
	}
	return nil
}
