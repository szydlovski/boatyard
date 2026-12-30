package bridge

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"boatyard/internal/httpx"
	"boatyard/internal/oidc"
	"boatyard/internal/secret"
	"boatyard/internal/settings"
)

// Sign-in as in Boatyard: with the access token, or with an OpenID Connect
// provider. The token always keeps working.

const (
	sessionCookie = "boatyard_bridge_session"
	sessionTTL    = 30 * 24 * time.Hour
	// oidcSessionTTL: the provider's groups decide what one may do, so it
	// is asked again after this.
	oidcSessionTTL = 12 * time.Hour
	keyOIDC        = "oidc"
)

func sortBy[T any](in []T, key func(T) string) {
	slices.SortFunc(in, func(a, b T) int { return cmp.Compare(key(a), key(b)) })
}

func (s *Server) derive(what string) []byte {
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte(what))
	return m.Sum(nil)
}

// tokenFP ends sessions made under an older token.
func (s *Server) tokenFP() string { return hex.EncodeToString(s.derive("bridge session"))[:16] }

func (s *Server) current(r *http.Request) (Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return Session{}, false
	}
	now := time.Now()
	list, err := s.b.st.sessions(r.Context(), `WHERE hash=? AND expires>? AND token_fp=?`, hash(c.Value), ms(now), s.tokenFP())
	if err != nil || len(list) == 0 {
		return Session{}, false
	}
	if now.Sub(list[0].LastSeen) > 5*time.Minute {
		_ = s.b.st.touchSession(r.Context(), list[0].ID, now)
	}
	return list[0], true
}

type readOnlyKey struct{}

func (s *Server) readOnly(r *http.Request) bool {
	v, _ := r.Context().Value(readOnlyKey{}).(bool)
	return v
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t := bearer(r); t != "" {
			if tokenIs(t, s.token) {
				next.ServeHTTP(w, r)
				return
			}
		} else if se, ok := s.current(r); ok && httpx.SameOrigin(r) {
			viewer := se.Role != oidc.Admin
			if viewer && r.Method != "GET" && r.Method != "HEAD" {
				writeJSON(w, 403, map[string]any{"error": errf(403, "read_only", "sign in as an admin to change something", "you can look but not change anything here")})
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), readOnlyKey{}, viewer)))
			return
		}
		writeJSON(w, 401, map[string]any{"error": errf(401, "unauthorized", "", "not signed in")})
	})
}

func (s *Server) setSession(w http.ResponseWriter, r *http.Request, method, who, role string) error {
	v, now, ttl := "pfs_"+secret.Token(43), time.Now(), sessionTTL
	if method == "oidc" {
		ttl = oidcSessionTTL
	}
	se := Session{ID: "ses_" + secret.Hex(8), TokenFP: s.tokenFP(), Who: line(who, 200), Method: method, Role: role, IP: s.proxies.ClientIP(r), UserAgent: line(r.UserAgent(), 200),
		CreatedAt: now, LastSeen: now, ExpiresAt: now.Add(ttl)}
	if err := s.b.st.addSession(r.Context(), hash(v), se); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: v, Path: "/", Expires: se.ExpiresAt,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.proxies.IsHTTPS(r)})
	s.log.Info("sign-in", "method", method, "who", who, "role", role, "ip", se.IP)
	return nil
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"signedIn": false, "methods": []string{"token"}}
	if se, ok := s.current(r); ok {
		out["signedIn"], out["user"], out["role"] = true, se.Who, se.Role
	}
	if c, err := s.oidcSettings(r.Context()); err == nil && c != nil {
		out["provider"] = map[string]string{"name": c.Name, "issuer": c.Issuer}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	who := httpx.GuessKey(s.proxies.ClientIP(r))
	if d := s.limit.Wait(who); d > 0 {
		return tooMany(w, d)
	}
	var req struct {
		Secret string `json:"secret"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	ok := tokenIs(strings.TrimSpace(req.Secret), s.token)
	s.limit.Record(who, ok)
	if !ok {
		return errf(401, "wrong_secret", "the access token is in the file access-token in Bridge's data folder", "wrong token")
	}
	if err := s.setSession(w, r, "token", "token", oidc.Admin); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"signedIn": true, "role": oidc.Admin})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if se, ok := s.current(r); ok && httpx.SameOrigin(r) {
		if _, err := s.b.st.deleteSessions(r.Context(), `id=?`, se.ID); err != nil {
			return err
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(204)
	return nil
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	cur, _ := s.current(r)
	list, err := s.b.st.sessions(r.Context(), `WHERE expires>? AND token_fp=? ORDER BY last_seen DESC`, ms(time.Now()), s.tokenFP())
	if err != nil {
		return err
	}
	type view struct {
		Session
		Current bool `json:"current"`
	}
	out := []view{}
	for _, x := range list {
		out = append(out, view{x, x.ID == cur.ID})
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	n, err := s.b.st.deleteSessions(r.Context(), `id=?`, r.PathValue("id"))
	if err != nil {
		return err
	}
	if n == 0 {
		return settings.ErrNotFound
	}
	w.WriteHeader(204)
	return nil
}

func (s *Server) revokeSessions(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		KeepCurrent bool `json:"keepCurrent"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	keep := ""
	if cur, ok := s.current(r); ok && req.KeepCurrent {
		keep = cur.ID
	}
	n, err := s.b.st.deleteSessions(r.Context(), `id<>?`, keep)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"revoked": n})
	return nil
}

// ---------- the provider ----------

func (s *Server) newOIDC() *oidc.Client {
	return &oidc.Client{Path: "/api/v1/auth/oidc", Fallback: "access token", Config: s.oidcSettings,
		Key: func() []byte { return s.derive("bridge sign-in") }, HTTPS: s.proxies.IsHTTPS,
		Origin: func(r *http.Request) string {
			if s.b.url != "" {
				return s.b.url
			}
			if s.proxies.IsHTTPS(r) {
				return "https://" + r.Host
			}
			return "http://" + r.Host
		},
		SignIn: func(w http.ResponseWriter, r *http.Request, who, role string) error {
			return s.setSession(w, r, "oidc", who, role)
		},
		Refused: func(r *http.Request, why string) {
			s.log.Warn("provider sign-in failed", "reason", why, "ip", s.proxies.ClientIP(r))
		}}
}

func (s *Server) oidcSettings(ctx context.Context) (*oidc.Settings, error) {
	b, err := s.b.st.Setting(ctx, keyOIDC)
	if errors.Is(err, settings.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var c oidc.Settings
	return &c, json.Unmarshal(b, &c)
}

func (s *Server) writeOIDC(w http.ResponseWriter, r *http.Request, c *oidc.Settings) error {
	v := s.oidc.View(r, c)
	if se, ok := s.current(r); ok {
		v.SignedInAs = se.Who
	}
	writeJSON(w, 200, v)
	return nil
}

func (s *Server) getOIDC(w http.ResponseWriter, r *http.Request) error {
	c, err := s.oidcSettings(r.Context())
	if err != nil {
		return err
	}
	return s.writeOIDC(w, r, c)
}

func (s *Server) putOIDC(w http.ResponseWriter, r *http.Request) error {
	var req oidc.Settings
	if err := readJSON(r, &req); err != nil {
		return err
	}
	old, err := s.oidcSettings(r.Context())
	if err != nil {
		return err
	}
	req, err = s.oidc.Check(r.Context(), req, old)
	if bad := (*oidc.InputError)(nil); errors.As(err, &bad) {
		return errf(400, bad.Code, bad.Hint, "%s", bad.Message)
	} else if err != nil {
		return err
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := s.b.st.SetSetting(r.Context(), keyOIDC, b); err != nil {
		return err
	}
	if old != nil && !oidc.SameRules(old, &req) {
		if err := s.endProviderSessions(r.Context()); err != nil {
			return err
		}
	}
	s.log.Info("identity provider saved", "issuer", req.Issuer)
	return s.writeOIDC(w, r, &req)
}

func (s *Server) deleteOIDC(w http.ResponseWriter, r *http.Request) error {
	if err := s.b.st.SetSetting(r.Context(), keyOIDC, nil); err != nil {
		return err
	}
	if err := s.endProviderSessions(r.Context()); err != nil {
		return err
	}
	s.log.Info("identity provider removed")
	return s.writeOIDC(w, r, nil)
}

// endProviderSessions: roles came from rules that no longer hold.
func (s *Server) endProviderSessions(ctx context.Context) error {
	_, err := s.b.st.deleteSessions(ctx, `method='oidc'`)
	return err
}
