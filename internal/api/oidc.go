package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"boatyard/internal/oidc"
)

// Sign-in with an OpenID Connect provider; internal/oidc runs the flow.

const (
	settingOIDC = "oidc"
	oidcPath    = "/api/v1/auth/oidc"
)

func (s *Server) newOIDC() *oidc.Client {
	return &oidc.Client{Path: oidcPath, Fallback: "API token", Config: s.oidcConfig, Key: s.sessionKey, Origin: s.publicOrigin, HTTPS: s.isHTTPS,
		SignIn: func(w http.ResponseWriter, r *http.Request, who, role string) error {
			if err := s.setSession(w, r, "oidc", who, role); err != nil {
				return err
			}
			s.log.Info("panel sign-in", "method", "oidc", "user", who, "role", role, "ip", s.clientIP(r))
			return nil
		},
		Refused: func(r *http.Request, why string) {
			s.log.Warn("provider sign-in failed", "reason", why, "ip", s.clientIP(r))
		}}
}

func (s *Server) oidcConfig(ctx context.Context) (*oidc.Settings, error) {
	if s.withOIDC != nil {
		return s.withOIDC, nil
	}
	if s.st == nil {
		return nil, nil
	}
	b, err := s.st.Setting(ctx, settingOIDC)
	if err != nil || len(b) == 0 {
		return nil, nil // not set up
	}
	var c oidc.Settings
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// publicOrigin is where the provider sends people back: the panel domain
// when there is one (always https, it sits behind the proxy), else the
// address this request came in on.
func (s *Server) publicOrigin(r *http.Request) string {
	if s.eng != nil {
		if h := s.eng.PanelHost(r.Context()); h != "" {
			return "https://" + h
		}
	}
	scheme := "http"
	if s.isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) error {
	s.oidc.Start(w, r)
	return nil
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) error {
	s.oidc.Callback(w, r)
	return nil
}

// ---------- settings ----------

func (s *Server) oidcView(r *http.Request, c *oidc.Settings) oidc.View {
	v := s.oidc.View(r, c)
	v.SignedInAs, _ = s.session(r)
	return v
}

func (s *Server) getOIDC(w http.ResponseWriter, r *http.Request) error {
	c, err := s.oidcConfig(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.oidcView(r, c))
	return nil
}

func (s *Server) putOIDC(w http.ResponseWriter, r *http.Request) error {
	var req oidc.Settings
	if err := readJSON(r, &req); err != nil {
		return err
	}
	old, err := s.oidcConfig(r.Context())
	if err != nil {
		return err
	}
	req, err = s.oidc.Check(r.Context(), req, old)
	if bad := (*oidc.InputError)(nil); errors.As(err, &bad) {
		return errf(400, bad.Code, bad.Hint, "%s", bad.Message)
	} else if err != nil {
		return err
	}
	b, _ := json.Marshal(req)
	if err := s.st.SetSetting(r.Context(), settingOIDC, b); err != nil {
		return err
	}
	if old != nil && !oidc.SameRules(old, &req) {
		// Roles came from the old rules: sign in again under the new ones.
		s.endProviderSessions(r.Context(), "provider settings changed")
	}
	s.log.Info("identity provider saved", "issuer", req.Issuer, "client", req.ClientID, "actor", actor(r))
	writeJSON(w, 200, s.oidcView(r, &req))
	return nil
}

func (s *Server) deleteOIDC(w http.ResponseWriter, r *http.Request) error {
	if err := s.st.SetSetting(r.Context(), settingOIDC, nil); err != nil {
		return err
	}
	s.endProviderSessions(r.Context(), "provider removed")
	s.log.Info("identity provider removed", "actor", actor(r))
	writeJSON(w, 200, s.oidcView(r, nil))
	return nil
}
