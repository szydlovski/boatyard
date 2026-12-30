package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"boatyard/internal/brand"
	"boatyard/internal/metrics"
	"boatyard/internal/report"
	"boatyard/internal/store"
)

// Boatyard Bridge watches several instances from outside. This one reports
// to it (see internal/report); nothing comes back but "accepted".

// reportSlow is what a report repeats for a few minutes, because finding it
// out goes through every volume, or asks the proxy.
const reportSlow = 5 * time.Minute

type reportCache struct {
	mu      sync.Mutex
	at      time.Time
	backups report.Backups
	certs   map[string]report.Site // by host
}

func (s *Server) newBridge() *report.Sender {
	b := &report.Sender{Settings: s.st, Alerts: s.alerts, Log: s.log, Version: s.version, Build: s.buildReport, Stats: s.reportStats}
	b.Attach()
	return b
}

// BridgeLoop reports to Boatyard Bridge while this instance is connected to
// one.
func (s *Server) BridgeLoop(ctx context.Context) {
	if s.bridge == nil {
		return
	}
	s.eng.OnContainerEvent(s.bridge.Soon)
	events, stop := s.hub.Subscribe()
	defer stop()
	go func() {
		for e := range events {
			if e.Op != nil && e.Op.State != "succeeded" && e.Op.State != "failed" || e.Log != nil {
				continue
			}
			s.bridge.Soon()
		}
	}()
	go func() { // to report that a newer version is out
		for sleep(ctx, time.Hour) {
			if l, _ := s.bridge.Link(ctx); l != nil && !l.Removed {
				s.checkRelease(ctx, false)
			}
		}
	}()
	s.bridge.Run(ctx)
}

// ---- what a report says ----

func (s *Server) buildReport(ctx context.Context) (report.Report, error) {
	var r report.Report
	name, _ := brand.Load(ctx, s.st)
	r.Instance = report.Instance{Name: name.Name, Version: s.version, Panel: s.alertLink("")}
	s.rel.mu.Lock()
	if i := s.rel.info; i != nil && i.Available {
		r.Instance.Newer = i.Latest
	}
	s.rel.mu.Unlock()

	remotes, err := s.st.RemoteServers(ctx)
	if err != nil {
		return r, err
	}
	usage := map[string]metrics.Usage{} // by service
	add := func(sv report.Server, last *metrics.Sample) {
		if last != nil {
			now := stat(sv.ID, *last)
			sv.Now = &now
			for id, u := range last.Services {
				usage[id] = u
			}
		}
		r.Servers = append(r.Servers, sv)
	}
	info, err := s.eng.ServerInfo(ctx)
	if err != nil {
		return r, err
	}
	if n, err := s.st.Setting(ctx, mainServerNameKey); err == nil && len(n) > 0 {
		info.Name = string(n)
	}
	now := time.Now()
	add(report.Server{ID: report.Main, Name: info.Name, Status: info.Status, LastSeen: now.UTC(), OS: info.OS, Docker: info.Docker,
		CPUs: info.CPUs, Memory: info.MemoryBytes, Containers: info.ContainersRunning}, s.lastSample(ctx, metrics.Local, now))
	byName := map[string]string{"": report.Main}
	for _, x := range remotes {
		v := remoteView(x, now)
		v.reach(s.reach(x.ID))
		byName[x.Name] = x.ID
		add(report.Server{ID: x.ID, Name: x.Name, Status: v.Status, LastSeen: x.LastSeen, OS: v.OS, Docker: v.Docker,
			CPUs: v.CPUs, Memory: v.MemoryBytes, Containers: v.ContainersRunning}, s.lastSample(ctx, x.ID, now))
	}

	svcs, err := s.servicesView(ctx, store.ServiceFilter{})
	if err != nil {
		return r, err
	}
	deploys, err := s.st.LastDeploys(ctx)
	if err != nil {
		return r, err
	}
	for _, v := range svcs {
		on := report.Main
		if v.DeployedRevision > 0 {
			on = cmp.Or(s.eng.Placement(v.ID), report.Main)
		} else if v.Spec != nil {
			on = cmp.Or(byName[v.Spec.Server], report.Main)
		}
		u := usage[v.ID]
		r.Services = append(r.Services, report.Service{ID: v.ID, Project: v.Project, Environment: v.Environment, Name: v.Name, Kind: string(v.Kind),
			Server: on, Desired: v.Desired, State: v.Status.State, Health: v.Status.Health, Busy: v.ActiveOpID != "", URLs: v.URLs,
			LastDeploy: deploys[v.ID], Undeployed: v.Pending, CPU: u.CPU, Memory: u.Memory})
	}

	items, err := s.attention(ctx, svcs, reportSlow)
	if err != nil {
		return r, err
	}
	for _, x := range items {
		r.Attention = append(r.Attention, report.Item{Kind: x.Kind, Level: x.Level, What: x.What, Message: report.Text(x.Message), Service: x.ServiceID, Server: x.ServerID})
	}
	certs := s.reportSlow(ctx, &r)
	s.reportSites(ctx, &r, certs)
	return r, nil
}

// lastSample is the newest figures of a server, unless they are old.
func (s *Server) lastSample(ctx context.Context, server string, now time.Time) *metrics.Sample {
	if server == metrics.Local {
		if s.metrics == nil {
			return nil
		}
		return s.metrics.Latest()
	}
	rows, err := s.st.Metrics(ctx, server, int(metrics.Interval.Seconds()), now.Add(-serverSilence), now)
	if err != nil || len(rows) == 0 {
		return nil
	}
	var x metrics.Sample
	if json.Unmarshal(rows[len(rows)-1], &x) != nil {
		return nil
	}
	return &x
}

func stat(server string, x metrics.Sample) report.Stat {
	out := report.Stat{Server: server, T: x.T, CPU: x.CPU, Load: x.Load1, MemUsed: x.MemUsed, MemTotal: x.MemTotal, NetRx: x.NetRx, NetTx: x.NetTx}
	for _, d := range x.Disks {
		if d.Total > 0 && (out.DiskTotal == 0 || float64(d.Used)/float64(d.Total) > float64(out.DiskUsed)/float64(out.DiskTotal)) {
			out.DiskUsed, out.DiskTotal = d.Used, d.Total
		}
	}
	return out
}

// reportStats reads the 5-minute averages Bridge doesn't have.
func (s *Server) reportStats(ctx context.Context, after map[string]int64, start time.Time) ([]report.Stat, error) {
	ids := []string{metrics.Local}
	remotes, err := s.st.RemoteServers(ctx)
	if err != nil {
		return nil, err
	}
	for _, x := range remotes {
		ids = append(ids, x.ID)
	}
	var out []report.Stat
	for _, id := range ids {
		from := start
		if t := time.Unix(after[id]+1, 0); t.After(from) {
			from = t
		}
		rows, err := s.st.Metrics(ctx, id, 300, from, time.Now())
		if err != nil {
			return nil, err
		}
		for _, b := range rows {
			var x metrics.Sample
			if json.Unmarshal(b, &x) == nil {
				out = append(out, stat(id, x))
			}
		}
	}
	return out, nil
}

// reportSlow fills in the backups and returns the certificates.
func (s *Server) reportSlow(ctx context.Context, r *report.Report) map[string]report.Site {
	c := &s.reported
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) >= reportSlow {
		b, ok := s.reportBackups(ctx)
		certs := map[string]report.Site{}
		if hosts, err := s.eng.CertificateHosts(ctx); err == nil {
			if have, err := s.eng.Certificates(ctx); err == nil {
				for _, h := range hosts {
					x := report.Site{Host: h}
					if y, found := have[h]; found {
						x.CertUntil = y.NotAfter
						if y.State == "error" {
							x.CertError = report.Text(y.Message)
						}
					}
					certs[h] = x
				}
			}
		}
		if ctx.Err() == nil && ok {
			c.backups, c.certs, c.at = b, certs, time.Now()
		}
	}
	r.Backups = c.backups
	return c.certs
}

func (s *Server) reportBackups(ctx context.Context) (report.Backups, bool) {
	var out report.Backups
	if s.backups == nil {
		return out, true
	}
	b, err := s.backupsState(ctx)
	if err != nil {
		return out, false
	}
	for i, w := range []string{b.System.Warning, b.Apps.Warning} {
		if w != "" && (i == 0 || w != b.System.Warning) {
			out.Warnings = append(out.Warnings, report.Text(w))
		}
	}
	seen := map[string]bool{}
	for _, t := range slices.Concat(b.System.Targets, b.Apps.Targets) {
		if seen[t.Storage.ID] {
			continue
		}
		seen[t.Storage.ID] = true
		x := report.Storage{Name: t.Storage.Name}
		if t.Status != nil {
			x.FailingSince, x.Error = t.Status.FailingSince, report.Text(t.Status.Error)
		}
		out.Storage = append(out.Storage, x)
	}
	// Runs come newest first, so the first one of each kind counts.
	note := func(j *report.BackupJob, at time.Time, state, why string) {
		switch {
		case state == "failed" && j.LastFailure.IsZero():
			j.LastFailure = at
			if j.LastSuccess.IsZero() {
				j.Error = report.Text(why)
			}
		case (state == "succeeded" || state == "partial") && j.LastSuccess.IsZero():
			j.LastSuccess = at
		}
	}
	if b.System.Enabled {
		j := report.BackupJob{What: "Boatyard"}
		for _, x := range b.System.Runs {
			note(&j, x.FinishedAt, x.State, cmp.Or(x.Problem, x.Error))
		}
		out.Jobs = append(out.Jobs, j)
	}
	for _, a := range b.Apps.Services {
		if a.Policy == nil || !a.Policy.Enabled {
			continue
		}
		j := report.BackupJob{What: a.Service, Service: a.ServiceID}
		for _, x := range b.Apps.Runs {
			if x.State == "running" || x.Safety {
				continue
			}
			state, why := "", ""
			for _, it := range x.Items {
				if it.ServiceID != a.ServiceID {
					continue
				}
				if it.Error != "" {
					state, why = "failed", it.Error
					break
				}
				state = "succeeded"
			}
			note(&j, x.FinishedAt, state, why)
		}
		out.Jobs = append(out.Jobs, j)
	}
	return out, true
}

// reportSites lists the domains that are checked or have a certificate.
func (s *Server) reportSites(ctx context.Context, r *report.Report, certs map[string]report.Site) {
	down := map[string]bool{}
	if s.alerts != nil {
		for _, k := range s.alerts.OpenKeys(ctx, siteProblem) {
			down[k] = true
		}
	}
	service := map[string]string{}
	for _, v := range r.Services {
		for _, u := range v.URLs {
			_, h, _ := strings.Cut(u, "://")
			h, _, _ = strings.Cut(h, "/")
			service[h] = v.ID
		}
	}
	seen := map[string]bool{}
	if ts, err := s.eng.UptimeTargets(ctx); err == nil {
		for _, t := range ts {
			x := certs[t.Host]
			x.Host, x.Service, x.Checked = t.Host+t.Path, t.Service.ID, true
			x.Down = down[siteProblem+t.Service.ID+" "+uptimeKey(t)]
			seen[t.Host] = true
			r.Sites = append(r.Sites, x)
		}
	}
	for h, x := range certs {
		if !seen[h] {
			x.Service = service[h]
			r.Sites = append(r.Sites, x)
		}
	}
	slices.SortFunc(r.Sites, func(a, b report.Site) int { return strings.Compare(a.Host, b.Host) })
}

// ---- the connection, for the panel and the CLI ----

type bridgeView struct {
	Connected bool      `json:"connected"`
	URL       string    `json:"url,omitempty"`
	JoinedAt  time.Time `json:"joinedAt,omitzero"`
	// Alerts: notifications go out through Bridge.
	Alerts bool `json:"alerts"`
	// Removed: Bridge disconnected this instance.
	Removed bool `json:"removed,omitempty"`
	report.State
}

func (s *Server) bridgeOff() error {
	if s.bridge == nil {
		return errf(503, "bridge_unavailable", "", "Boatyard Bridge is not available on this server")
	}
	return nil
}

func (s *Server) writeBridge(w http.ResponseWriter, r *http.Request) error {
	l, st := s.bridge.Link(r.Context())
	v := bridgeView{}
	if l != nil {
		v = bridgeView{Connected: !l.Removed, URL: l.URL, JoinedAt: l.JoinedAt, Alerts: l.Alerts, Removed: l.Removed, State: st}
	}
	writeJSON(w, 200, v)
	return nil
}

// getBridge: GET /api/v1/system/bridge
func (s *Server) getBridge(w http.ResponseWriter, r *http.Request) error {
	if err := s.bridgeOff(); err != nil {
		return err
	}
	return s.writeBridge(w, r)
}

// joinBridge: POST /api/v1/system/bridge {"code", "check"?}. With check it
// only says which Bridge the code is for.
func (s *Server) joinBridge(w http.ResponseWriter, r *http.Request) error {
	if err := s.bridgeOff(); err != nil {
		return err
	}
	var req struct {
		Code  string `json:"code"`
		Check bool   `json:"check"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	c, err := report.ParseCode(req.Code)
	if err != nil {
		return errf(400, "invalid_code", "", "%s", err)
	}
	if req.Check {
		writeJSON(w, 200, map[string]any{"url": c.URL})
		return nil
	}
	if err := s.bridge.Join(r.Context(), c); err != nil {
		return errf(502, "join_failed", "a code works once, for an hour; make a new one in Boatyard Bridge if this one is used up", "%s", err)
	}
	s.log.Info("connected to Boatyard Bridge", "url", c.URL, "by", actor(r))
	return s.writeBridge(w, r)
}

// putBridge: PUT /api/v1/system/bridge {"alerts": true}
func (s *Server) putBridge(w http.ResponseWriter, r *http.Request) error {
	if err := s.bridgeOff(); err != nil {
		return err
	}
	var req struct {
		Alerts bool `json:"alerts"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if l, _ := s.bridge.Link(r.Context()); l == nil || l.Removed {
		return errf(409, "not_connected", "", "connect Boatyard Bridge first")
	}
	if err := s.bridge.SetAlerts(r.Context(), req.Alerts); err != nil {
		return err
	}
	s.log.Info("notifications through Boatyard Bridge", "on", req.Alerts, "by", actor(r))
	return s.writeBridge(w, r)
}

// leaveBridge: DELETE /api/v1/system/bridge
func (s *Server) leaveBridge(w http.ResponseWriter, r *http.Request) error {
	if err := s.bridgeOff(); err != nil {
		return err
	}
	if err := s.bridge.Leave(r.Context()); err != nil {
		return err
	}
	s.log.Info("disconnected from Boatyard Bridge", "by", actor(r))
	return s.writeBridge(w, r)
}
