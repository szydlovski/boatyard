package bridge

import (
	"compress/gzip"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/alert"
	"boatyard/internal/brand"
	"boatyard/internal/httpx"
	"boatyard/internal/oidc"
	"boatyard/internal/report"
	"boatyard/internal/secret"
	"boatyard/internal/settings"
)

// Server is Bridge on the web: the instances' three calls, sign-in, and the
// panel with its API. Where the panel's pages are the same as Boatyard's
// (sign-in, notifications, look), so are the paths and answers.
type Server struct {
	b       *Bridge
	log     *slog.Logger
	token   string // the access token
	version string
	started time.Time
	updates *Updates // nil in tests that don't need them
	panel   fs.FS
	proxies httpx.Proxies
	limit   *httpx.Limiter // wrong tokens
	joins   *httpx.Limiter // wrong join codes
	oidc    *oidc.Client
}

// Options for NewServer.
type Options struct {
	Token   string // what one signs in with
	Version string
	Updates *Updates
	Panel   fs.FS // the built panel, or nil
	Proxies httpx.Proxies
}

// NewServer serves b.
func NewServer(b *Bridge, o Options) *Server {
	s := &Server{b: b, log: b.log, token: o.Token, version: o.Version, started: time.Now().UTC(), updates: o.Updates, panel: o.Panel, proxies: o.Proxies, limit: httpx.NewLimiter(), joins: httpx.NewLimiter()}
	s.oidc = s.newOIDC()
	return s
}

type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *apiError) Error() string { return e.Message }

func errf(status int, code, hint, format string, a ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, a...), Hint: hint}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errf(400, "bad_request", "", "invalid JSON body: %v", err)
	}
	return nil
}

type handler func(http.ResponseWriter, *http.Request) error

func (s *Server) wrap(fn handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := fn(w, r)
		if err == nil {
			return
		}
		var ae *apiError
		switch {
		case errors.As(err, &ae):
		case errors.Is(err, settings.ErrNotFound):
			ae = errf(404, "not_found", "", "not found")
		default:
			ref := secret.Hex(4)
			s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err, "ref", ref)
			ae = errf(500, "internal", "Bridge's log has the details under ref "+ref, "internal error")
		}
		writeJSON(w, ae.Status, map[string]any{"error": ae})
	})
}

// Handler is all of it.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	// Public ones. An instance shows its own token.
	open := func(p string, fn handler) { m.Handle(p, s.wrap(fn)) }
	open("POST "+report.JoinPath, s.join)
	open("POST "+report.ReportPath, s.report)
	open("POST "+report.LeavePath, s.leave)
	open("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) error {
		writeJSON(w, 200, map[string]any{"ok": true})
		return nil
	})
	open("GET /api/v1/auth/session", s.sessionInfo)
	open("POST /api/v1/auth/login", s.login)
	open("POST /api/v1/auth/logout", s.logout)
	m.HandleFunc("GET /api/v1/auth/oidc/start", s.oidc.Start)
	m.HandleFunc("GET /api/v1/auth/oidc/callback", s.oidc.Callback)
	open("GET /api/v1/appearance", s.getAppearance)
	look := brand.Web{Store: s.b.st, Panel: s.panel, About: ", Boatyard Bridge: several Boatyard instances at a glance.", Log: s.log}
	open("GET /brand/{file}", look.Icon)
	if s.panel != nil {
		open("GET /manifest.json", look.Manifest)
		m.Handle("/", httpx.SPA(s.panel, look.Index))
	}

	// Signed in; whoever may only read gets the GETs alone.
	h := func(p string, fn handler) { m.Handle(p, s.auth(s.wrap(fn))) }
	h("GET /api/v1/system", s.system)
	h("GET /api/v1/system/update", s.getUpdate)
	h("POST /api/v1/system/update", s.postUpdate)
	h("GET /api/v1/overview", s.overview)
	h("GET /api/v1/services", s.services)
	h("GET /api/v1/instances/{id}", s.instance)
	h("GET /api/v1/instances/{id}/stats", s.instanceStats)
	h("DELETE /api/v1/instances/{id}", s.removeInstance)
	h("POST /api/v1/join-codes", s.joinCode)
	h("GET /api/v1/alerts", s.listAlerts)

	h("GET /api/v1/auth/sessions", s.listSessions)
	h("DELETE /api/v1/auth/sessions/{id}", s.revokeSession)
	h("POST /api/v1/auth/sessions/revoke", s.revokeSessions)
	h("GET /api/v1/auth/oidc", s.getOIDC)
	h("PUT /api/v1/auth/oidc", s.putOIDC)
	h("DELETE /api/v1/auth/oidc", s.deleteOIDC)
	h("PUT /api/v1/appearance", s.putAppearance)
	h("PUT /api/v1/appearance/icon", s.putIcon)
	h("DELETE /api/v1/appearance/icon", s.deleteIcon)
	h("GET /api/v1/system/alerts", s.getAlerts)
	h("PUT /api/v1/system/alerts", s.putAlerts)
	h("POST /api/v1/system/alerts/test", s.testAlert)
	h("POST /api/v1/system/alerts/devices", s.subscribePush)
	h("DELETE /api/v1/system/alerts/devices/{id}", s.unsubscribePush)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			http.NotFound(w, r)
			return
		}
		m.ServeHTTP(w, r)
	})
}

// ---------- the instances' calls ----------

// readPacked reads a gzipped JSON body. Fields Bridge doesn't know are left
// alone: the instance may be newer.
func readPacked(w http.ResponseWriter, r *http.Request, most int64, v any) error {
	var in io.Reader = http.MaxBytesReader(w, r.Body, most)
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(in)
		if err != nil {
			return errf(400, "bad_request", "", "the body is not gzip")
		}
		in = z
	}
	b, err := io.ReadAll(io.LimitReader(in, most+1))
	if err != nil {
		return errf(400, "bad_request", "", "the body can't be read")
	}
	if int64(len(b)) > most {
		return errf(413, "too_large", "", "the report is over %d MB", most>>20)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errf(400, "bad_request", "", "invalid JSON body")
	}
	return nil
}

func (s *Server) join(w http.ResponseWriter, r *http.Request) error {
	who := httpx.GuessKey(s.proxies.ClientIP(r))
	if d := s.joins.Take(who); d > 0 {
		return tooMany(w, d)
	}
	var h report.Hello
	if err := readPacked(w, r, 64<<10, &h); err != nil {
		return err
	}
	wel, err := s.b.join(r.Context(), h)
	if errors.Is(err, errCode) {
		return errf(403, "bad_code", "", "%s", err)
	} else if err != nil {
		return err
	}
	s.joins.Record(who, true)
	writeJSON(w, 200, wel)
	return nil
}

func tooMany(w http.ResponseWriter, d time.Duration) error {
	secs := int(d.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	return errf(429, "too_many_attempts", "", "too many failed attempts: try again in %d seconds", secs)
}

func bearer(r *http.Request) string {
	t, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(t)
}

func (s *Server) reporting(r *http.Request) (*instance, error) {
	in := s.b.byBearer(bearer(r))
	if in == nil {
		return nil, errf(401, report.CodeRemoved, "", "Boatyard Bridge doesn't know this instance (any more)")
	}
	return in, nil
}

func (s *Server) report(w http.ResponseWriter, r *http.Request) error {
	in, err := s.reporting(r)
	if err != nil {
		return err
	}
	if !s.b.allowed(in) {
		return errf(429, "too_many_reports", "", "reports come in too often")
	}
	var rep report.Report
	if err := readPacked(w, r, maxBody, &rep); err != nil {
		return err
	}
	ans, err := s.b.Accept(r.Context(), in, rep)
	if errors.Is(err, settings.ErrNotFound) { // removed this moment
		return errf(401, report.CodeRemoved, "", "Boatyard Bridge doesn't know this instance any more")
	} else if err != nil {
		return err
	}
	writeJSON(w, 200, ans)
	return nil
}

func (s *Server) leave(w http.ResponseWriter, r *http.Request) error {
	in, err := s.reporting(r)
	if err != nil {
		return err
	}
	if err := s.b.Remove(r.Context(), in.ID); err != nil && !errors.Is(err, settings.ErrNotFound) {
		return err
	}
	writeJSON(w, 200, report.Reply{Accepted: true})
	return nil
}

// ---------- what the screens show ----------

type counts struct {
	Servers       int `json:"servers"`
	ServersOnline int `json:"serversOnline"`
	Services      int `json:"services"`
	Running       int `json:"running"`
}

// instanceView is an instance on the overview.
type instanceView struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Joined   time.Time `json:"joined"`
	LastSeen time.Time `json:"lastSeen"`
	// State is ok, attention, quiet, or waiting for the first report.
	State string `json:"state"`
	// Twice: two machines report as this instance.
	Twice         bool          `json:"twice,omitempty"`
	Version       string        `json:"version,omitempty"`
	Newer         string        `json:"newer,omitempty"`
	Panel         string        `json:"panel,omitempty"`
	ThroughBridge bool          `json:"throughBridge"`
	Counts        counts        `json:"counts"`
	Attention     []report.Item `json:"attention"`
	// Disk is the fullest disk of all its servers.
	Disk       *disk     `json:"disk,omitempty"`
	LastBackup time.Time `json:"lastBackup,omitzero"`
	// BackupJobs is how many things are backed up.
	BackupJobs int `json:"backupJobs"`
}

type disk struct {
	Server string `json:"server"`
	Used   uint64 `json:"used"`
	Total  uint64 `json:"total"`
}

// view: b.mu is held.
func (b *Bridge) view(in *instance, now time.Time) instanceView {
	v := instanceView{ID: in.ID, Name: in.Name, Joined: in.Joined, LastSeen: in.LastSeen, State: "ok", Attention: []report.Item{},
		Twice: !in.twice.IsZero() && now.Sub(in.twice) < twiceFor}
	r := in.Report
	if r == nil {
		if v.State = "waiting"; now.Sub(in.LastSeen) >= quietAfter {
			v.State = "quiet"
		}
		return v
	}
	v.Version, v.Newer, v.Panel, v.ThroughBridge, v.Attention = r.Instance.Version, r.Instance.Newer, r.Instance.Panel, r.ThroughBridge, r.Attention
	v.Counts.Servers, v.Counts.Services = len(r.Servers), len(r.Services)
	for _, x := range r.Servers {
		if x.Status == "online" {
			v.Counts.ServersOnline++
		}
		if n := x.Now; n != nil && n.DiskTotal > 0 && (v.Disk == nil || float64(n.DiskUsed)/float64(n.DiskTotal) > float64(v.Disk.Used)/float64(v.Disk.Total)) {
			v.Disk = &disk{x.Name, n.DiskUsed, n.DiskTotal}
		}
	}
	for _, x := range r.Services {
		if x.State == "running" {
			v.Counts.Running++
		}
	}
	v.BackupJobs = len(r.Backups.Jobs)
	for _, x := range r.Backups.Jobs {
		if x.LastSuccess.After(v.LastBackup) {
			v.LastBackup = x.LastSuccess
		}
	}
	for _, x := range r.Attention {
		if x.Level == "bad" {
			v.State = "attention"
		}
	}
	if now.Sub(in.LastSeen) >= quietAfter {
		v.State = "quiet"
	}
	return v
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) error {
	n, err := s.b.Alerts.Destinations(r.Context())
	if err != nil {
		return err
	}
	_, all := s.b.Alerts.Open(r.Context(), keyQuietAll)
	out := struct {
		Version   string         `json:"version"`
		Newer     string         `json:"newer,omitempty"`
		Instances []instanceView `json:"instances"`
		// AllQuiet: nobody reports, so it's likely Bridge's own connection.
		AllQuiet bool `json:"allQuiet,omitempty"`
		// Destinations is how many places Bridge sends alerts to.
		Destinations int `json:"destinations"`
	}{Version: s.version, Instances: []instanceView{}, AllQuiet: all, Destinations: n}
	now := s.b.now()
	if s.updates != nil {
		out.Newer = s.updates.Info().Latest
	}
	s.b.mu.Lock()
	for _, in := range s.b.instances {
		out.Instances = append(out.Instances, s.b.view(in, now))
	}
	s.b.mu.Unlock()
	sortBy(out.Instances, func(v instanceView) string { return strings.ToLower(v.Name) + v.ID })
	httpx.JSON(w, r, 200, out)
	return nil
}

func (s *Server) find(r *http.Request) (*instance, instanceView, *report.Report, error) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	in := s.b.instances[r.PathValue("id")]
	if in == nil {
		return nil, instanceView{}, nil, settings.ErrNotFound
	}
	return in, s.b.view(in, s.b.now()), in.Report, nil // a report is never changed once stored
}

func (s *Server) instance(w http.ResponseWriter, r *http.Request) error {
	in, v, rep, err := s.find(r)
	if err != nil {
		return err
	}
	alerts, err := s.b.st.queryAlerts(r.Context(), `WHERE instance=? ORDER BY at DESC LIMIT 10`, in.ID)
	if err != nil {
		return err
	}
	out := struct {
		instanceView
		Servers  []report.Server  `json:"servers"`
		Services []report.Service `json:"services"`
		Backups  report.Backups   `json:"backups"`
		Sites    []report.Site    `json:"sites"`
		Alerts   []alertRow       `json:"alerts"`
	}{instanceView: v, Servers: []report.Server{}, Services: []report.Service{}, Sites: []report.Site{},
		Backups: report.Backups{Jobs: []report.BackupJob{}, Storage: []report.Storage{}}, Alerts: alerts}
	if rep != nil {
		out.Servers, out.Services, out.Backups, out.Sites = rep.Servers, rep.Services, rep.Backups, rep.Sites
	}
	httpx.JSON(w, r, 200, out)
	return nil
}

// instanceStats: GET …/stats?server=&hours=, about 240 points at most.
func (s *Server) instanceStats(w http.ResponseWriter, r *http.Request) error {
	in, _, _, err := s.find(r)
	if err != nil {
		return err
	}
	hours, err := strconv.Atoi(r.URL.Query().Get("hours"))
	if err != nil || hours < 1 || hours > 30*24 {
		return errf(400, "bad_hours", "", "hours is a number from 1 to 720")
	}
	step := max(300, int64(hours)*3600/240/300*300)
	st, err := s.b.st.stats(r.Context(), in.ID, r.URL.Query().Get("server"), s.b.now().Add(-time.Duration(hours)*time.Hour), step)
	if err != nil {
		return err
	}
	httpx.JSON(w, r, 200, map[string]any{"step": step, "points": st})
	return nil
}

// serviceView is a service with where it runs.
type serviceView struct {
	report.Service
	Instance     string `json:"instance"`
	InstanceName string `json:"instanceName"`
	ServerName   string `json:"serverName"`
	Panel        string `json:"panel,omitempty"`
	// Quiet: this is what was so when the instance was last heard.
	Quiet bool `json:"quiet,omitempty"`
}

func (s *Server) services(w http.ResponseWriter, r *http.Request) error {
	out := []serviceView{}
	now := s.b.now()
	s.b.mu.Lock()
	for _, in := range s.b.instances {
		if in.Report == nil {
			continue
		}
		names := map[string]string{}
		for _, x := range in.Report.Servers {
			names[x.ID] = x.Name
		}
		quiet := now.Sub(in.LastSeen) >= quietAfter
		for _, x := range in.Report.Services {
			out = append(out, serviceView{Service: x, Instance: in.ID, InstanceName: in.Name, ServerName: names[x.Server], Panel: in.Report.Instance.Panel, Quiet: quiet})
		}
	}
	s.b.mu.Unlock()
	sortBy(out, func(v serviceView) string {
		return strings.ToLower(strings.Join([]string{v.InstanceName, v.Instance, v.Project, v.Environment, v.Name}, "\x00"))
	})
	httpx.JSON(w, r, 200, out)
	return nil
}

// listAlerts: GET /api/v1/alerts?instance=&before=<unix ms>, newest first.
func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) error {
	const page = 100
	where, args := "WHERE 1", []any{}
	if v := r.URL.Query().Get("instance"); v != "" {
		where, args = where+" AND instance=?", append(args, v)
	}
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return errf(400, "bad_before", "", "before is a time in milliseconds")
		}
		where, args = where+" AND at<?", append(args, n)
	}
	list, err := s.b.st.queryAlerts(r.Context(), where+" ORDER BY at DESC, id LIMIT "+strconv.Itoa(page+1), args...)
	if err != nil {
		return err
	}
	more := len(list) > page
	httpx.JSON(w, r, 200, map[string]any{"alerts": list[:min(page, len(list))], "more": more})
	return nil
}

func (s *Server) removeInstance(w http.ResponseWriter, r *http.Request) error {
	if err := s.b.Remove(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func (s *Server) joinCode(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		URL string `json:"url"` // where this browser sees Bridge
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	code, until, err := s.b.JoinCode(r.Context(), req.URL)
	if err != nil {
		return errf(400, "bad_url", "", "%s", err)
	}
	s.log.Info("join code made", "ip", s.proxies.ClientIP(r))
	writeJSON(w, 200, map[string]any{"code": code, "expires": until})
	return nil
}

// ---------- notifications ----------

func (s *Server) getAlerts(w http.ResponseWriter, r *http.Request) error {
	c, err := s.b.Alerts.Config(r.Context())
	if err != nil {
		return err
	}
	return s.writeAlerts(w, r, c)
}

func (s *Server) writeAlerts(w http.ResponseWriter, r *http.Request, c alert.Config) error {
	v, err := s.b.Alerts.View(r.Context(), c)
	if err != nil {
		return err
	}
	if s.readOnly(r) { // whoever has these addresses can post there
		if v.WebhookURL != "" {
			v.WebhookURL = alert.Hidden
		}
		if v.DiscordURL != "" {
			v.DiscordURL = alert.Hidden
		}
	}
	writeJSON(w, 200, v)
	return nil
}

func (s *Server) putAlerts(w http.ResponseWriter, r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	c, bad, err := s.b.Alerts.Update(r.Context(), body)
	if err != nil && bad {
		return errf(400, "invalid", "", "%s", err)
	} else if err != nil {
		return err
	}
	s.log.Info("notification settings saved")
	return s.writeAlerts(w, r, c)
}

func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) error {
	var only alert.Only
	if r.ContentLength != 0 {
		if err := readJSON(r, &only); err != nil {
			return err
		}
	}
	res, err := s.b.Alerts.Test(r.Context(), only, "you")
	if err != nil && len(res) == 0 {
		return errf(400, "not_delivered", "", "%s", err)
	}
	ok := 0
	for _, x := range res {
		if x.OK {
			ok++
		}
	}
	writeJSON(w, 200, map[string]any{"results": res, "delivered": ok, "failed": len(res) - ok})
	return nil
}

func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request) error {
	var req alert.Subscription
	if err := readJSON(r, &req); err != nil {
		return err
	}
	d, err := s.b.Alerts.Subscribe(r.Context(), req.Device(r.UserAgent()))
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	writeJSON(w, 201, alert.DeviceView{ID: d.ID, Label: d.Label, CreatedAt: d.CreatedAt})
	return nil
}

func (s *Server) unsubscribePush(w http.ResponseWriter, r *http.Request) error {
	if err := s.b.Alerts.Unsubscribe(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// ---------- look ----------

func (s *Server) getAppearance(w http.ResponseWriter, r *http.Request) error {
	a, err := brand.Load(r.Context(), s.b.st)
	if err != nil {
		return err
	}
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

func (s *Server) putAppearance(w http.ResponseWriter, r *http.Request) error {
	var req brand.Appearance
	if err := readJSON(r, &req); err != nil {
		return err
	}
	a, err := brand.Save(r.Context(), s.b.st, brand.Appearance{Name: req.Name, Theme: req.Theme, Accent: req.Accent, Density: req.Density, Radius: req.Radius})
	if err != nil {
		return errf(400, "invalid_appearance", "", "%v", err)
	}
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
	a, err := brand.SetIcon(r.Context(), s.b.st, req.PNG, brand.Icon{Kind: req.Kind, Letter: req.Letter, Color: strings.ToLower(req.Color)})
	if err != nil {
		return errf(400, "invalid_icon", "send a square PNG, 512×512 works best", "%v", err)
	}
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

func (s *Server) deleteIcon(w http.ResponseWriter, r *http.Request) error {
	a, err := brand.ClearIcon(r.Context(), s.b.st)
	if err != nil {
		return err
	}
	writeJSON(w, 200, brand.ViewOf(a))
	return nil
}

// Setup gives a new Bridge its name.
func Setup(ctx context.Context, st *Store) error {
	const key = "setup"
	if _, err := st.Setting(ctx, key); !errors.Is(err, settings.ErrNotFound) {
		return err
	}
	a := brand.Default()
	a.Name = "Boatyard Bridge"
	if _, err := brand.Save(ctx, st, a); err != nil {
		return err
	}
	return st.SetSetting(ctx, key, []byte("1"))
}

func tokenIs(got, want string) bool { return want != "" && hmac.Equal([]byte(got), []byte(want)) }
