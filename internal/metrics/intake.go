package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// Rules are the alert thresholds (from the alert settings).
type Rules struct {
	DiskFreePercent int  // less free space than this alerts; 0 is off
	CPUPercent      int  // 5-minute average over this alerts; 0 is off
	MemoryPercent   int  // same for memory
	Restarts        bool // alert when a container keeps restarting
}

// Alert is what the intake wants to tell people.
type Alert struct {
	Server                         string // whose samples say so: Local, or a server's id
	Kind, Severity, Title, Message string
}

// Row is one sample as a server sends it.
type Row struct {
	Res  int // seconds: 15 for one as taken, 300 for a 5-minute average
	At   time.Time
	Data []byte // a Sample as JSON
}

// Intake is the one place where samples arrive, the main server's own and
// those of every other server. It stores them and checks them against the
// alert rules; servers only say how they are.
type Intake struct {
	Store // reads and pruning; SaveMetric goes through Take
	Rules func(context.Context) Rules
	// Alert must not wait for the alert to be delivered: a server's report
	// is answered after it.
	Alert func(context.Context, Alert)
	// Services names the services by id: project.env.name.
	Services func(context.Context) map[string]string
	// ServerName names another server, for its alerts.
	ServerName func(ctx context.Context, id string) string

	mu sync.Mutex
	// open is what each server was last found to have wrong: cpu, memory,
	// disk:<path>, restart:<service>.
	open map[string]map[string]bool
}

// SaveMetric takes one sample; it makes the intake the Store of the main
// server's own Collector.
func (in *Intake) SaveMetric(ctx context.Context, server string, res int, ts time.Time, data []byte) error {
	return in.Take(ctx, server, []Row{{Res: res, At: ts, Data: data}})
}

// Take stores what a server sent and checks its newest figures. Older ones,
// which waited while the server couldn't report, only fill in its history:
// they say nothing about now. The check doesn't need the figures to be
// stored, as a full disk is the very thing that keeps them from being.
func (in *Intake) Take(ctx context.Context, server string, rows []Row) error {
	var failed error
	newest := map[int]Row{}
	for _, r := range rows {
		if err := in.Store.SaveMetric(ctx, server, r.Res, r.At, r.Data); err != nil {
			failed = err
		}
		if n, ok := newest[r.Res]; !ok || !r.At.Before(n.At) {
			newest[r.Res] = r
		}
	}
	if in.Rules == nil || len(newest) == 0 {
		return failed
	}
	rules := in.Rules(ctx)
	var s Sample
	if json.Unmarshal(newest[resRaw].Data, &s) == nil && s.Restarting != nil {
		in.checkRestarts(ctx, server, rules.Restarts, s.Restarting)
	}
	s = Sample{}
	if json.Unmarshal(newest[resAvg].Data, &s) == nil {
		in.checkDisks(ctx, server, rules.DiskFreePercent, s.Disks)
		in.checkLevels(ctx, server, rules, s)
	}
	return failed
}

// Forget drops what is known about a server that was removed.
func (in *Intake) Forget(server string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	delete(in.open, server)
}

func (in *Intake) isOpen(server, key string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.open[server][key]
}

// change notes that a problem started or ended, and reports whether that is
// news.
func (in *Intake) change(server, key string, open bool) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.open[server][key] == open {
		return false
	}
	if !open {
		delete(in.open[server], key)
		return true
	}
	if in.open == nil {
		in.open = map[string]map[string]bool{}
	}
	if in.open[server] == nil {
		in.open[server] = map[string]bool{}
	}
	in.open[server][key] = true
	return true
}

func (in *Intake) send(ctx context.Context, server string, a Alert) {
	if a.Server = server; in.Alert != nil {
		in.Alert(ctx, a)
	}
}

// on is " on <server>" for another server than the main one, whose alerts
// go without a name: most instances have no other.
func (in *Intake) on(ctx context.Context, server string) string {
	if server == Local {
		return ""
	}
	name := server
	if in.ServerName != nil {
		if n := in.ServerName(ctx, server); n != "" {
			name = n
		}
	}
	return " on " + name
}

// checkDisks alerts once when a disk's free space drops under the limit,
// and once more when it is 5 points over it.
func (in *Intake) checkDisks(ctx context.Context, server string, limit int, disks map[string]Disk) {
	if limit <= 0 {
		return
	}
	for _, p := range slices.Sorted(maps.Keys(disks)) {
		d, key := disks[p], "disk:"+p
		if d.Total == 0 || d.Used > d.Total {
			continue
		}
		free := d.Total - d.Used
		pct := float64(free) * 100 / float64(d.Total)
		switch {
		case pct < float64(limit) && in.change(server, key, true):
			advice := "The Server page shows what fills it and can clean up."
			if server != Local {
				advice = "The server's page shows what fills it and can clean up."
			}
			in.send(ctx, server, Alert{Kind: "disk_low", Severity: "critical",
				Title:   fmt.Sprintf("Disk almost full%s: %.0f%% free", in.on(ctx, server), pct),
				Message: fmt.Sprintf("%s has %s free of %s. Deploys, builds and backups fail when it fills up. %s", p, Size(free), Size(d.Total), advice)})
		case pct >= float64(limit)+5 && in.change(server, key, false):
			in.send(ctx, server, Alert{Kind: "disk_ok", Severity: "info",
				Title:   fmt.Sprintf("Disk space recovered%s: %.0f%% free", in.on(ctx, server), pct),
				Message: fmt.Sprintf("%s has %s free of %s.", p, Size(free), Size(d.Total))})
		}
	}
}

// checkLevels alerts once when a 5-minute average crosses a threshold and
// once more when it is 10 points under again.
func (in *Intake) checkLevels(ctx context.Context, server string, r Rules, avg Sample) {
	mem := 0.0
	if avg.MemTotal > 0 {
		mem = float64(avg.MemUsed) * 100 / float64(avg.MemTotal)
	}
	page := "The Server page"
	if server != Local {
		page = "The server's page"
	}
	for _, x := range []struct {
		key, what string
		limit     int
		v         float64
	}{{"cpu", "CPU", r.CPUPercent, avg.CPU}, {"memory", "Memory", r.MemoryPercent, mem}} {
		switch {
		case x.limit <= 0:
		case x.v >= float64(x.limit) && in.change(server, x.key, true):
			in.send(ctx, server, Alert{Kind: x.key + "_high", Severity: "warning",
				Title:   fmt.Sprintf("%s at %.0f%%%s", x.what, x.v, in.on(ctx, server)),
				Message: fmt.Sprintf("%s usage averaged %.0f%% over the last 5 minutes (alert at %d%%). %s shows which services use the most.", x.what, x.v, x.limit, page)})
		case x.v < float64(x.limit-10) && in.change(server, x.key, false):
			in.send(ctx, server, Alert{Kind: x.key + "_ok", Severity: "info",
				Title: fmt.Sprintf("%s back down to %.0f%%%s", x.what, x.v, in.on(ctx, server)), Message: fmt.Sprintf("%s usage averaged %.0f%% over the last 5 minutes.", x.what, x.v)})
		}
	}
}

// checkRestarts alerts once per service when its container starts
// restarting, and forgets it once it runs again.
func (in *Intake) checkRestarts(ctx context.Context, server string, alert bool, restarting []string) {
	const prefix = "restart:"
	in.mu.Lock()
	known := slices.Collect(maps.Keys(in.open[server]))
	in.mu.Unlock()
	for _, k := range known {
		if id, ok := strings.CutPrefix(k, prefix); ok && !slices.Contains(restarting, id) {
			in.change(server, k, false)
		}
	}
	var fresh []string
	for _, id := range restarting {
		if !in.isOpen(server, prefix+id) {
			fresh = append(fresh, id)
		}
	}
	if len(fresh) == 0 {
		return
	}
	var names map[string]string
	if in.Services != nil {
		names = in.Services(ctx)
	}
	slices.Sort(fresh)
	for _, id := range fresh {
		name := names[id]
		if name == "" {
			if server != Local {
				continue // left behind by a deleted service, or made up
			}
			name = id
		}
		if !in.change(server, prefix+id, true) || !alert {
			continue
		}
		in.send(ctx, server, Alert{Kind: "container_restarting", Severity: "critical",
			Title:   name + " keeps restarting",
			Message: fmt.Sprintf("Its container%s exits and Docker starts it again. Its logs show why: boatyard logs %s.", in.on(ctx, server), name)})
	}
}

// Size writes a number of bytes for people.
func Size(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	v, exp := float64(b)/unit, 0
	for v >= unit && exp < 5 {
		v, exp = v/unit, exp+1
	}
	return fmt.Sprintf("%.1f %ciB", v, "KMGTPE"[exp])
}
