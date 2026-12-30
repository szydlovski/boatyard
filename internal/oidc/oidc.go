// Package oidc is sign-in with an OpenID Connect provider, for the panels of
// Boatyard and Boatyard Bridge.
package oidc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Sign-in with an OpenID Connect provider (any, e.g. Pipeville ID). The panel runs the
// authorization code flow with PKCE as a confidential client. Who may sign in
// is decided by the provider (Pipeville ID only lets groups granted the app
// through); Boatyard can narrow it further to some groups.
//
// The ID token comes straight from the provider's token endpoint over TLS,
// in exchange for the client secret, so its signature is not checked again
// (OpenID Connect Core 3.1.3.7, step 6). Issuer, audience, expiry and nonce
// are.

// Roles a sign-in can give.
const (
	Admin  = "admin"
	Viewer = "viewer"
)

const (
	cookie  = "boatyard_oidc"
	flowTTL = 10 * time.Minute
)

// Client signs people in to one app with its provider.
type Client struct {
	Path     string // where Start and Callback are served, without a slash at the end
	Fallback string // the other way in, for messages: "API token"
	// Config returns the provider's settings, nil when none is set up.
	Config func(context.Context) (*Settings, error)
	Key    func() []byte // signs the flow's cookie
	Origin func(*http.Request) string
	HTTPS  func(*http.Request) bool
	// SignIn starts a session for someone the provider vouches for.
	SignIn func(w http.ResponseWriter, r *http.Request, who, role string) error
	// Refused hears why a sign-in failed.
	Refused func(r *http.Request, why string)

	mu   sync.Mutex
	docs map[string]*Discovery
}

// RedirectURI is where the provider sends people back.
func (c *Client) RedirectURI(r *http.Request) string { return c.Origin(r) + c.Path + "/callback" }

var client = &http.Client{Timeout: 10 * time.Second}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Settings are a provider, and who may sign in with it.
type Settings struct {
	Name         string   `json:"name"`
	Issuer       string   `json:"issuer"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"`
	Groups       []string `json:"groups,omitempty"`
	// ReadOnlyGroups may sign in read-only (role viewer). Someone in both
	// lists is an admin.
	ReadOnlyGroups []string `json:"readOnlyGroups,omitempty"`
	// AllowAnyone lets in everyone the provider lets through when Groups
	// is empty. It must be chosen on purpose: without it and without
	// groups, nobody signs in through the provider.
	AllowAnyone bool `json:"allowAnyone,omitempty"`
}

// noGroups is why a provider with no groups (admin or read-only) and
// without allowAnyone signs nobody in.
const noGroups = "nobody can sign in with %s: no groups are set"

// Discovery is what a provider says about itself.
type Discovery struct {
	Issuer           string   `json:"issuer"`
	AuthEndpoint     string   `json:"authorization_endpoint"`
	TokenEndpoint    string   `json:"token_endpoint"`
	EndSession       string   `json:"end_session_endpoint"`
	TokenAuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	Scopes           []string `json:"scopes_supported"`
	ChallengeMethods []string `json:"code_challenge_methods_supported"`
	fetched          time.Time
}

// Claims are what an ID token says.
type Claims struct {
	Iss    string          `json:"iss"`
	Sub    string          `json:"sub"`
	Aud    json.RawMessage `json:"aud"`
	Azp    string          `json:"azp"`
	Exp    int64           `json:"exp"`
	Nonce  string          `json:"nonce"`
	Email  string          `json:"email"`
	Name   string          `json:"name"`
	Groups []string        `json:"groups"`
}

func (c Claims) audiences() []string {
	var one string
	if json.Unmarshal(c.Aud, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(c.Aud, &many)
	return many
}

// CheckIDToken reads the ID token's claims and checks they are meant for
// this client and this sign-in.
func CheckIDToken(raw string, c *Settings, nonce string, now time.Time) (Claims, string, error) {
	cl, err := CheckClaims(raw, c, nonce, now)
	if err != nil {
		return cl, "", err
	}
	role, err := c.RoleFor(cl)
	return cl, role, err
}

// RoleFor decides what someone the provider let in may do here: admin when
// in an admin group (or anyone is let in), viewer when only in a read-only
// group, nothing otherwise.
func (c *Settings) RoleFor(cl Claims) (string, error) {
	in := func(groups []string) bool {
		return slices.ContainsFunc(cl.Groups, func(g string) bool { return slices.Contains(groups, g) })
	}
	switch {
	case len(c.Groups) == 0 && len(c.ReadOnlyGroups) == 0 && !c.AllowAnyone:
		return "", fmt.Errorf(noGroups, c.Name)
	case len(c.Groups) == 0 && len(c.ReadOnlyGroups) == 0:
		return Admin, nil // allowAnyone
	case in(c.Groups):
		return Admin, nil
	case in(c.ReadOnlyGroups):
		return Viewer, nil
	}
	who := cl.Email
	if who == "" {
		who = cl.Sub
	}
	return "", fmt.Errorf("%s is not in %s, which may use this panel", who, strings.Join(append(slices.Clone(c.Groups), c.ReadOnlyGroups...), " or "))
}

// CheckClaims reads the ID token's claims and checks they are meant for
// this client and this sign-in.
func CheckClaims(raw string, c *Settings, nonce string, now time.Time) (Claims, error) {
	var cl Claims
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return cl, errors.New("the provider sent no usable ID token")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(b, &cl) != nil {
		return cl, errors.New("the provider sent an unreadable ID token")
	}
	aud := cl.audiences()
	switch {
	case cl.Iss != c.Issuer:
		return cl, fmt.Errorf("the ID token comes from %q, not %q", cl.Iss, c.Issuer)
	case !slices.Contains(aud, c.ClientID):
		return cl, errors.New("the ID token is meant for another app")
	case len(aud) > 1 && cl.Azp != c.ClientID:
		return cl, errors.New("the ID token was issued to another app")
	case now.Unix() > cl.Exp+60:
		return cl, errors.New("the ID token has expired; check this server's clock")
	case subtle.ConstantTimeCompare([]byte(cl.Nonce), []byte(nonce)) != 1:
		return cl, errors.New("the ID token belongs to another sign-in; try again")
	case cl.Sub == "":
		return cl, errors.New("the ID token names nobody")
	}
	return cl, nil
}

func exchange(ctx context.Context, d *Discovery, c *Settings, code string, f Flow) (string, error) {
	if code == "" {
		return "", errors.New("the provider sent no authorization code")
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {f.Redirect},
		"code_verifier": {f.Verifier},
	}
	basic := len(d.TokenAuthMethods) == 0 || slices.Contains(d.TokenAuthMethods, "client_secret_basic")
	if !basic {
		form.Set("client_id", c.ClientID)
		form.Set("client_secret", c.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(c.ClientSecret))
	}
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("can't reach the token endpoint: %w", err)
	}
	defer res.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out)
	if res.StatusCode != 200 || out.Error != "" {
		msg := out.Desc
		if msg == "" {
			msg = out.Error
		}
		if msg == "" {
			msg = res.Status
		}
		if out.Error == "invalid_client" {
			msg += " (check the client ID and secret in Settings)"
		}
		return "", fmt.Errorf("the provider refused the sign-in: %s", msg)
	}
	if out.IDToken == "" {
		return "", errors.New("the provider sent no ID token; is the openid scope allowed for this app?")
	}
	return out.IDToken, nil
}

// discover fetches the provider's metadata, kept for an hour.
func (c *Client) discover(ctx context.Context, issuer string) (*Discovery, error) {
	c.mu.Lock()
	if d := c.docs[issuer]; d != nil && time.Since(d.fetched) < time.Hour {
		c.mu.Unlock()
		return d, nil
	}
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach %s: %w", issuer, err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s has no OpenID configuration (HTTP %d)", issuer, res.StatusCode)
	}
	var d Discovery
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("%s sent an unreadable OpenID configuration: %w", issuer, err)
	}
	if d.Issuer != issuer {
		return nil, fmt.Errorf("the provider calls itself %q, not %q", d.Issuer, issuer)
	}
	if d.AuthEndpoint == "" || d.TokenEndpoint == "" {
		return nil, fmt.Errorf("%s does not list its authorization and token endpoints", issuer)
	}
	if len(d.ChallengeMethods) > 0 && !slices.Contains(d.ChallengeMethods, "S256") {
		return nil, fmt.Errorf("%s does not support PKCE (S256)", issuer)
	}
	d.fetched = time.Now()
	c.mu.Lock()
	if c.docs == nil {
		c.docs = map[string]*Discovery{}
	}
	c.docs[issuer] = &d
	c.mu.Unlock()
	return &d, nil
}

// validIssuer allows https, and http only for a provider on this machine.
func validIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q is not a URL", issuer)
	}
	if u.Scheme == "https" {
		return nil
	}
	if h := u.Hostname(); u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1") {
		return nil
	}
	return fmt.Errorf("the issuer must be an https:// URL")
}

// ---------- the flow ----------

// Flow is one sign-in on its way.
type Flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Redirect string `json:"r"`
	Exp      int64  `json:"e"`
	Next     string `json:"x,omitempty"` // panel path to return to
}

// LocalPath accepts only a path on this panel ("/oauth/authorize?…"),
// never another site ("//evil", "https://…", "/\\evil").
func LocalPath(p string) bool {
	return len(p) < 2048 && strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") &&
		// Browsers drop tabs and line breaks, so "/\t/evil" is "//evil".
		!strings.ContainsFunc(p, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f })
}

// Seal signs a flow for the browser to keep meanwhile.
func (c *Client) Seal(f Flow) string {
	b, _ := json.Marshal(f)
	v := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, c.Key())
	m.Write([]byte("oidc flow." + v))
	return v + "." + hex.EncodeToString(m.Sum(nil))
}

// Open reads the flow a browser brings back.
func (c *Client) Open(r *http.Request) (Flow, error) {
	var f Flow
	ck, err := r.Cookie(cookie)
	if err != nil {
		return f, errors.New("the sign-in took too long or was started in another browser; try again")
	}
	v, sig, ok := strings.Cut(ck.Value, ".")
	m := hmac.New(sha256.New, c.Key())
	m.Write([]byte("oidc flow." + v))
	if !ok || !hmac.Equal([]byte(hex.EncodeToString(m.Sum(nil))), []byte(sig)) {
		return f, errors.New("the sign-in state is not valid; try again")
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || json.Unmarshal(b, &f) != nil {
		return f, errors.New("the sign-in state is not valid; try again")
	}
	if time.Now().Unix() > f.Exp {
		return f, errors.New("the sign-in took too long; try again")
	}
	return f, nil
}

// Challenge is the PKCE challenge of a verifier.
func Challenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// signinFailed sends the browser back to the sign-in screen with a reason.
func (c *Client) failed(w http.ResponseWriter, r *http.Request, msg string) {
	c.Refused(r, msg)
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: "", Path: c.Path, MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/?signin_error="+url.QueryEscape(msg), http.StatusSeeOther)
}

// Start sends the browser to the provider.
func (c *Client) Start(w http.ResponseWriter, r *http.Request) {
	set, err := c.Config(r.Context())
	if err != nil || set == nil {
		c.failed(w, r, "sign-in with an identity provider is not set up; use the "+c.Fallback)
		return
	}
	// The flow's cookie must be set on the host the provider returns to.
	origin := c.Origin(r)
	if u, _ := url.Parse(origin); u != nil && u.Host != r.Host {
		to := origin + c.Path + "/start"
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	d, err := c.discover(r.Context(), set.Issuer)
	if err != nil {
		c.failed(w, r, set.Name+" is not answering: "+err.Error()+". Use the "+c.Fallback+" for now.")
		return
	}
	f := Flow{State: random(24), Nonce: random(24), Verifier: random(48),
		Redirect: c.RedirectURI(r), Exp: time.Now().Add(flowTTL).Unix()}
	if n := r.URL.Query().Get("next"); LocalPath(n) {
		f.Next = n
	}
	// Lax, not Strict: the provider's redirect back is a cross-site navigation.
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: c.Seal(f), Path: c.Path,
		MaxAge: int(flowTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: c.HTTPS(r)})

	scope := []string{"openid", "email", "profile"}
	if len(set.Groups) > 0 || len(set.ReadOnlyGroups) > 0 || slices.Contains(d.Scopes, "groups") {
		scope = append(scope, "groups")
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {set.ClientID},
		"redirect_uri":          {f.Redirect},
		"scope":                 {strings.Join(scope, " ")},
		"state":                 {f.State},
		"nonce":                 {f.Nonce},
		"code_challenge":        {Challenge(f.Verifier)},
		"code_challenge_method": {"S256"},
	}
	sep := "?"
	if strings.Contains(d.AuthEndpoint, "?") {
		sep = "&"
	}
	http.Redirect(w, r, d.AuthEndpoint+sep+q.Encode(), http.StatusSeeOther)
}

// Callback takes the browser back from the provider and signs it in.
func (c *Client) Callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := c.Open(r)
	if err != nil {
		c.failed(w, r, err.Error())
		return
	}
	set, err := c.Config(r.Context())
	if err != nil || set == nil {
		c.failed(w, r, "sign-in with an identity provider is not set up any more")
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		c.failed(w, r, "the sign-in state does not match; try again")
		return
	}
	if e := q.Get("error"); e != "" {
		msg := q.Get("error_description")
		if msg == "" {
			msg = e
		}
		if e == "access_denied" {
			msg = set.Name + " did not let you in: " + msg
		}
		c.failed(w, r, msg)
		return
	}
	if iss := q.Get("iss"); iss != "" && iss != set.Issuer { // RFC 9207
		c.failed(w, r, "the answer came from another identity provider")
		return
	}
	d, err := c.discover(r.Context(), set.Issuer)
	if err != nil {
		c.failed(w, r, err.Error())
		return
	}
	idToken, err := exchange(r.Context(), d, set, q.Get("code"), f)
	if err != nil {
		c.failed(w, r, err.Error())
		return
	}
	cl, role, err := CheckIDToken(idToken, set, f.Nonce, time.Now())
	if err != nil {
		c.failed(w, r, err.Error())
		return
	}
	who := cl.Email
	if who == "" {
		who = cl.Name
	}
	if who == "" {
		who = cl.Sub
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: "", Path: c.Path, MaxAge: -1, HttpOnly: true})
	if err := c.SignIn(w, r, who, role); err != nil {
		c.failed(w, r, "can't save the session: "+err.Error())
		return
	}
	next := "/"
	if LocalPath(f.Next) {
		next = f.Next
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// ---------- settings ----------

// View is the settings without the secret.
type View struct {
	Configured     bool     `json:"configured"`
	Name           string   `json:"name,omitempty"`
	Issuer         string   `json:"issuer,omitempty"`
	ClientID       string   `json:"clientId,omitempty"`
	HasSecret      bool     `json:"hasSecret"`
	Groups         []string `json:"groups"`
	ReadOnlyGroups []string `json:"readOnlyGroups"`
	AllowAnyone    bool     `json:"allowAnyone"`
	RedirectURI    string   `json:"redirectUri"`
	SignedInAs     string   `json:"signedInAs,omitempty"`
	// Warning says why the setup is risky or doesn't work as it stands.
	Warning string `json:"warning,omitempty"`
}

// View shows c, nil when there is none.
func (cl *Client) View(r *http.Request, c *Settings) View {
	v := View{RedirectURI: cl.RedirectURI(r), Groups: []string{}, ReadOnlyGroups: []string{}}
	if c != nil {
		v.Configured, v.Name, v.Issuer, v.ClientID, v.HasSecret = true, c.Name, c.Issuer, c.ClientID, c.ClientSecret != ""
		if c.Groups != nil {
			v.Groups = c.Groups
		}
		if c.ReadOnlyGroups != nil {
			v.ReadOnlyGroups = c.ReadOnlyGroups
		}
		open := len(c.Groups) == 0 && len(c.ReadOnlyGroups) == 0
		v.AllowAnyone = c.AllowAnyone && open
		switch {
		case open && !c.AllowAnyone:
			v.Warning = fmt.Sprintf(noGroups, c.Name)
		case v.AllowAnyone:
			v.Warning = "anyone " + c.Name + " lets in can control this server; limit it to a group"
		}
	}
	return v
}

// InputError is a setting that can't be right.
type InputError struct{ Code, Hint, Message string }

func (e *InputError) Error() string { return e.Message }

// Check tidies settings someone entered and asks the provider whether it is
// one. A secret left blank keeps the one in old.
func (c *Client) Check(ctx context.Context, req Settings, old *Settings) (Settings, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Issuer = strings.TrimSuffix(strings.TrimSpace(req.Issuer), "/")
	req.ClientID = strings.TrimSpace(req.ClientID)
	req.ClientSecret = strings.TrimSpace(req.ClientSecret)
	if req.Name == "" {
		// Named after the issuer's host until it is given a name.
		if u, err := url.Parse(req.Issuer); err == nil && u.Host != "" {
			req.Name = u.Host
		} else {
			req.Name = "your identity provider"
		}
	}
	clean := func(in []string, skip []string) []string {
		var out []string
		for _, g := range in {
			if g = strings.TrimSpace(g); g != "" && !slices.Contains(out, g) && !slices.Contains(skip, g) {
				out = append(out, g)
			}
		}
		return out
	}
	req.Groups = clean(req.Groups, nil)
	req.ReadOnlyGroups = clean(req.ReadOnlyGroups, req.Groups) // in both: admin
	if len(req.Groups) > 0 || len(req.ReadOnlyGroups) > 0 {
		req.AllowAnyone = false
	} else if !req.AllowAnyone {
		return req, &InputError{"groups_required", "name the groups that may use this panel (e.g. admin) or see it read-only, or set allowAnyone to let in everyone the provider lets through", fmt.Sprintf("choose who may sign in with %s", req.Name)}
	}
	if err := validIssuer(req.Issuer); err != nil {
		return req, &InputError{"bad_issuer", "the issuer is the provider's base URL, e.g. https://id.example.com", err.Error()}
	}
	if req.ClientID == "" {
		return req, &InputError{"missing_client_id", "create an app for Boatyard in the provider and copy its client ID", "the client ID is missing"}
	}
	if req.ClientSecret == "" && old != nil && old.ClientID == req.ClientID && old.Issuer == req.Issuer {
		req.ClientSecret = old.ClientSecret // left blank: keep it
	}
	if req.ClientSecret == "" {
		return req, &InputError{"missing_client_secret", "the provider shows the secret once, when the app is created", "the client secret is missing"}
	}
	c.mu.Lock()
	delete(c.docs, req.Issuer)
	c.mu.Unlock()
	if _, err := c.discover(ctx, req.Issuer); err != nil {
		return req, &InputError{"bad_issuer", "check the issuer URL", err.Error()}
	}
	return req, nil
}

// SameRules reports whether two settings let in the same people.
func SameRules(a, b *Settings) bool {
	return a.Issuer == b.Issuer && a.AllowAnyone == b.AllowAnyone && slices.Equal(a.Groups, b.Groups) && slices.Equal(a.ReadOnlyGroups, b.ReadOnlyGroups)
}
