package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"boatyard/internal/oidc"
)

// Every address that works without signing in, on purpose.
var public = []string{
	"POST /api/v1/join", "POST /api/v1/report", "POST /api/v1/leave", "GET /api/v1/health",
	"GET /api/v1/auth/session", "POST /api/v1/auth/login", "POST /api/v1/auth/logout",
	"GET /api/v1/auth/oidc/start", "GET /api/v1/auth/oidc/callback", "GET /api/v1/appearance", "GET /brand/{file}", "GET /manifest.json", "/",
}

func TestRoutesNeedSignIn(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	src = []byte(strings.NewReplacer(`"+report.JoinPath`, `/api/v1/join"`, `"+report.ReportPath`, `/api/v1/report"`, `"+report.LeavePath`, `/api/v1/leave"`).Replace(string(src)))
	var open []string
	for _, m := range regexp.MustCompile(`\b(open|h|m\.Handle|m\.HandleFunc)\("([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		if m[1] != "h" {
			open = append(open, m[2])
		}
	}
	slices.Sort(open)
	want := slices.Sorted(slices.Values(public))
	if !slices.Equal(open, want) {
		t.Fatalf("public routes:\n%q\nwant:\n%q", open, want)
	}
	x := newBench(t)
	n := 0
	for _, m := range regexp.MustCompile(`\bh\("(\w+) ([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		n++
		if c := x.call(m[1], strings.ReplaceAll(m[2], "{id}", "x"), "", nil, nil); c != 401 {
			t.Errorf("%s %s without signing in: HTTP %d", m[1], m[2], c)
		}
	}
	if n < 15 {
		t.Fatalf("only %d routes found", n)
	}
	// An instance's token opens nothing but its own three calls.
	if c := x.call("GET", "/api/v1/overview", x.join("Alpha").token, nil, nil); c != 401 {
		t.Errorf("an instance's token reads the overview: HTTP %d", c)
	}
}

func (x *bench) browser(cookies []*http.Cookie, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	return w
}

func TestSignIn(t *testing.T) {
	x := newBench(t)
	if w := x.browser(nil, "POST", "/api/v1/auth/login", `{"secret":"nope"}`); w.Code != 401 {
		t.Fatalf("wrong token: HTTP %d", w.Code)
	}
	in := x.browser(nil, "POST", "/api/v1/auth/login", `{"secret":" secret-token "}`)
	cookies := in.Result().Cookies()
	if in.Code != 200 || len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("HTTP %d %+v", in.Code, cookies)
	}
	if w := x.browser(cookies, "GET", "/api/v1/overview", ""); w.Code != 200 {
		t.Fatalf("signed in: HTTP %d", w.Code)
	}
	r := httptest.NewRequest("DELETE", "/api/v1/instances/x", nil)
	r.AddCookie(cookies[0])
	r.Header.Set("Origin", "https://evil.example.com")
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("another site's request: HTTP %d", w.Code)
	}
	// A new token ends every session.
	old := x.h
	x.h = NewServer(x.b, Options{Token: "another"}).Handler()
	if w := x.browser(cookies, "GET", "/api/v1/overview", ""); w.Code != 401 {
		t.Fatalf("after the token changed: HTTP %d", w.Code)
	}
	x.h = old
	x.browser(cookies, "POST", "/api/v1/auth/logout", "")
	if w := x.browser(cookies, "GET", "/api/v1/overview", ""); w.Code != 401 {
		t.Fatalf("signed out: HTTP %d", w.Code)
	}
}

func TestViewersOnlyLook(t *testing.T) {
	x := newBench(t)
	x.admin("PUT", "/api/v1/system/alerts", map[string]any{"webhookUrl": "https://hooks.example.com/abc"}, nil)
	now := time.Now()
	s := NewServer(x.b, Options{Token: "secret-token"})
	if err := x.st.addSession(context.Background(), hash("v"), Session{ID: "s", TokenFP: s.tokenFP(), Method: "oidc", Role: oidc.Viewer, CreatedAt: now, LastSeen: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	c := []*http.Cookie{{Name: sessionCookie, Value: "v"}}
	if w := x.browser(c, "GET", "/api/v1/system/alerts", ""); w.Code != 200 || strings.Contains(w.Body.String(), "hooks.example.com") {
		t.Errorf("HTTP %d %s", w.Code, w.Body)
	}
	for _, p := range []string{"POST /api/v1/join-codes", "DELETE /api/v1/instances/x", "PUT /api/v1/auth/oidc", "POST /api/v1/system/alerts/test"} {
		m, path, _ := strings.Cut(p, " ")
		if w := x.browser(c, m, path, "{}"); w.Code != 403 {
			t.Errorf("%s: HTTP %d", p, w.Code)
		}
	}
}
