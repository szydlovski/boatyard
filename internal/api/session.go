package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/httpx"
	"boatyard/internal/store"
)

// Panel sign-in. People sign in with the API token or an OpenID Connect
// provider (Pipeville ID, see oidc.go) and get a session cookie backed by a
// row in the database, so it can be revoked; agents keep sending the token
// as a Bearer. The token stays the way in when the provider itself is down.

const (
	sessionCookie = "boatyard_session"
	sessionTTL    = 30 * 24 * time.Hour
	// oidcSessionTTL: a provider session carries the role its groups gave
	// at sign-in, so it is asked again daily. Signing in again is one
	// redirect while the provider's own session lasts.
	oidcSessionTTL = 12 * time.Hour
)

// ---------- who is connecting ----------

// Requests reach boatyard-server straight from a browser (SSH tunnel, LAN) or
// through Boatyard's own proxy (Caddy, and cloudflared behind it). Only those
// proxies, loopback and BOATYARD_TRUSTED_PROXIES may say who the client is
// (X-Forwarded-For) or that it used HTTPS (X-Forwarded-Proto); from anyone
// else those headers are ignored.

func (s *Server) trusted(ip netip.Addr) bool      { return httpx.Proxies(s.trustProxy).Trusted(ip) }
func (s *Server) clientIP(r *http.Request) string { return httpx.Proxies(s.trustProxy).ClientIP(r) }
func (s *Server) isHTTPS(r *http.Request) bool    { return httpx.Proxies(s.trustProxy).IsHTTPS(r) }

// ---------- sessions ----------

// sessionStore keeps panel sessions (store.Store in the daemon).
type sessionStore interface {
	CreateSession(ctx context.Context, secretHash string, se store.Session) (store.Session, error)
	SessionByHash(ctx context.Context, secretHash string, now time.Time) (store.Session, error)
	SessionByID(ctx context.Context, id string, now time.Time) (store.Session, error)
	TouchSession(ctx context.Context, id string, at time.Time) error
	Sessions(ctx context.Context, now time.Time) ([]store.Session, error)
	DeleteSession(ctx context.Context, id string) error
	DeleteSessions(ctx context.Context, keepID string) (int, error)
	DeleteSessionsByMethod(ctx context.Context, method string) (int, error)
}

// sessionKey derives a signing key from the API token for short-lived
// signed values (the OIDC flow cookie).
func (s *Server) sessionKey() []byte {
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte("boatyard session v1"))
	return m.Sum(nil)
}

// tokenFP fingerprints the API token, so sessions made under an older
// token stop working when it is rotated.
func (s *Server) tokenFP() string {
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte("boatyard session fingerprint"))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

func hashSecret(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

// current returns the session a request's cookie belongs to.
func (s *Server) current(r *http.Request) (store.Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || s.sessions == nil || !strings.HasPrefix(c.Value, "pfs_") {
		return store.Session{}, false
	}
	now := time.Now()
	se, err := s.sessions.SessionByHash(r.Context(), hashSecret(c.Value), now)
	if err != nil || !s.live(se, now) {
		return store.Session{}, false
	}
	if now.Sub(se.LastSeen) > 5*time.Minute {
		_ = s.sessions.TouchSession(r.Context(), se.ID, now)
	}
	return se, true
}

// live reports whether an unexpired session still counts.
func (s *Server) live(se store.Session, now time.Time) bool {
	if subtle.ConstantTimeCompare([]byte(se.TokenFP), []byte(s.tokenFP())) != 1 {
		return false
	}
	return se.Method != "oidc" || now.Sub(se.CreatedAt) <= oidcSessionTTL // made before this limit, or simply old
}

// signer names the panel sign-in behind a request, for sign-ins on other
// hosts that end with it: a session, or the token an agent sent.
func (s *Server) signer(r *http.Request) (string, bool) {
	id, ok := s.identify(r, false)
	if !ok {
		return "", false
	}
	switch {
	case id.Kind == "session":
		se, ok := s.current(r)
		return "session." + se.ID, ok
	case id.Kind == "token" && id.ReadOnly:
		if t := s.viewerToken(r.Context()); t != nil {
			return "viewer." + t.Hash, true
		}
	case id.Kind == "token":
		return "token." + s.tokenFP(), true
	case id.Kind == "app" && id.GrantID != "":
		return "app." + id.GrantID, true
	}
	return "", false
}

// stillSigned reports whether a signer's panel sign-in still counts.
func (s *Server) stillSigned(ctx context.Context, signer string) bool {
	kind, ref, _ := strings.Cut(signer, ".")
	switch kind {
	case "session":
		if s.sessions == nil {
			return false
		}
		now := time.Now()
		se, err := s.sessions.SessionByID(ctx, ref, now)
		return err == nil && s.live(se, now)
	case "viewer":
		t := s.viewerToken(ctx)
		return t != nil && t.Hash == ref
	case "token":
		return ref == s.tokenFP()
	case "app":
		return s.st != nil && s.st.OAuthGrantLive(ctx, ref, time.Now())
	}
	return false
}

// session returns who a valid session cookie belongs to.
func (s *Server) session(r *http.Request) (string, bool) {
	se, ok := s.current(r)
	return se.Who, ok
}

// setSession signs the browser in for sessionTTL. who is a label for
// people (the provider's email, or the method), never trusted for more.
func (s *Server) setSession(w http.ResponseWriter, r *http.Request, method, who, role string) error {
	if s.sessions == nil {
		return errors.New("sessions are not available")
	}
	secret := "pfs_" + randomString(32)
	now := time.Now()
	ua := r.UserAgent()
	if len(ua) > 200 {
		ua = ua[:200]
	}
	ttl := sessionTTL
	if method == "oidc" {
		ttl = oidcSessionTTL
	}
	se := store.Session{Who: who, Method: method, Role: role, IP: s.clientIP(r), UserAgent: ua, TokenFP: s.tokenFP(),
		CreatedAt: now, LastSeen: now, ExpiresAt: now.Add(ttl)}
	if _, err := s.sessions.CreateSession(r.Context(), hashSecret(secret), se); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: secret, Path: "/", Expires: se.ExpiresAt,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.isHTTPS(r),
	})
	return nil
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// checkSecret says how a typed secret signs in: "token" (the API token,
// admin) or viewerMethod (the read-only token).
func (s *Server) checkSecret(ctx context.Context, got string) (string, bool) {
	if got == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1 {
		return "token", true
	}
	if s.isViewerToken(ctx, got) {
		return viewerMethod, true
	}
	return "", false
}

func (s *Server) methods() []string { return []string{"token"} }

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) error {
	id, ok := s.identify(r, r.Context().Value(internalKey{}) != nil)
	out := map[string]any{"signedIn": ok, "methods": s.methods()}
	if ok {
		out["user"] = id.Who
		out["role"] = roleOf(id.ReadOnly)
	}
	if c, err := s.oidcConfig(r.Context()); err == nil && c != nil {
		out["provider"] = map[string]string{"name": c.Name, "issuer": c.Issuer}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	ip := s.clientIP(r)
	guess := httpx.GuessKey(ip)
	if d := s.limit.Wait(guess); d > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(d.Seconds())+1))
		return errf(429, "too_many_attempts", "", "too many failed sign-in attempts: try again in %d seconds", int(d.Seconds())+1)
	}
	var req struct {
		Secret string `json:"secret"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	method, ok := s.checkSecret(r.Context(), strings.TrimSpace(req.Secret))
	s.limit.Record(guess, ok)
	if !ok {
		return errf(401, "wrong_secret", "the API token is in data/api-token on the server; a read-only token comes from Settings → Access", "wrong token")
	}
	who, role := "token", store.RoleAdmin
	if method == viewerMethod {
		who, role = viewerTokenWho, store.RoleViewer
	}
	if err := s.setSession(w, r, method, who, role); err != nil {
		return err
	}
	s.log.Info("panel sign-in", "method", method, "role", role, "ip", ip)
	writeJSON(w, 200, map[string]any{"signedIn": true, "role": role})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if se, ok := s.current(r); ok && httpx.SameOrigin(r) {
		_ = s.sessions.DeleteSession(r.Context(), se.ID)
	}
	clearSessionCookie(w)
	w.WriteHeader(204)
	return nil
}

type sessionView struct {
	store.Session
	Current bool `json:"current"`
}

// listSessions shows every signed-in browser:
// GET /api/v1/auth/sessions
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	cur, _ := s.current(r)
	all, err := s.sessions.Sessions(r.Context(), time.Now())
	if err != nil {
		return err
	}
	fp := s.tokenFP()
	out := []sessionView{}
	for _, se := range all {
		if se.TokenFP != fp {
			continue // made under an older API token: already dead
		}
		out = append(out, sessionView{Session: se, Current: se.ID == cur.ID})
	}
	writeJSON(w, 200, out)
	return nil
}

// revokeSession signs one browser out: DELETE /api/v1/auth/sessions/{id}
func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	if err := s.sessions.DeleteSession(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	s.log.Info("panel session revoked", "session", r.PathValue("id"), "by", actor(r), "ip", s.clientIP(r))
	w.WriteHeader(204)
	return nil
}

// revokeSessions signs out every browser:
// POST /api/v1/auth/sessions/revoke {"keepCurrent": true}
func (s *Server) revokeSessions(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		KeepCurrent bool `json:"keepCurrent"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			return err
		}
	}
	keep := ""
	if cur, ok := s.current(r); ok && req.KeepCurrent {
		keep = cur.ID
	}
	n, err := s.sessions.DeleteSessions(r.Context(), keep)
	if err != nil {
		return err
	}
	if keep == "" {
		clearSessionCookie(w)
	}
	// Signing out everywhere also disconnects apps approved through the
	// identity provider: their access is tied to a person, not to the API
	// token, so it should end with that person's sessions. Token- and
	// read-only-token-approved apps are integrations and stay (the API
	// token, or the read-only token, controls those).
	apps, err := s.st.DeleteOAuthGrantsByMethod(r.Context(), "oidc")
	if err != nil {
		s.log.Warn("disconnect provider apps", "err", err)
	}
	s.log.Info("panel sessions revoked", "count", n, "apps", apps, "keptCurrent", keep != "", "by", actor(r), "ip", s.clientIP(r))
	writeJSON(w, 200, map[string]any{"revoked": n, "appsDisconnected": apps})
	return nil
}

// endProviderSessions signs out everyone who signed in with the identity
// provider: their roles came from groups that may no longer apply.
func (s *Server) endProviderSessions(ctx context.Context, why string) {
	if s.sessions == nil {
		return
	}
	if n, err := s.sessions.DeleteSessionsByMethod(ctx, "oidc"); err != nil {
		s.log.Warn("sign out provider sessions", "err", err)
	} else if n > 0 {
		s.log.Info("signed out provider sessions", "count", n, "why", why)
	}
	// The roles of apps approved through the provider came from the groups
	// the person was in; disconnect them too, or a departed person's
	// connected app or CLI would keep working for up to its refresh window.
	if n, err := s.st.DeleteOAuthGrantsByMethod(ctx, "oidc"); err != nil {
		s.log.Warn("disconnect provider apps", "err", err)
	} else if n > 0 {
		s.log.Info("disconnected provider apps", "count", n, "why", why)
	}
}
