package bridge

import (
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"

	"boatyard/internal/report"
)

// What Bridge keeps of a report at most. An instance is someone's server: if
// it is taken over, it must not fill Bridge up or put anything but text and
// ordinary links in front of people.
const (
	maxBody     = 4 << 20 // unpacked
	maxServers  = 200
	maxServices = 5000
	maxItems    = 500
	maxAlerts   = 200
	maxStats    = 2000
)

// line is s as one line of at most n characters, without anything that
// could play tricks with how it is shown.
func line(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r), r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	return report.Cut(strings.TrimSpace(s), n)
}

// lines is line for text that may have several.
func lines(s string, n int) string {
	parts := strings.Split(report.Cut(s, n), "\n")
	for i, p := range parts {
		parts[i] = strings.TrimRight(line(p, n), " ")
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// link is s when it is an ordinary web address, else "".
func link(s string) string {
	u, err := url.Parse(s)
	if err != nil || len(s) > 500 || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return u.String()
}

func first[T any](in []T, n int) []T {
	if in == nil {
		return []T{}
	}
	return in[:min(n, len(in))]
}

func each[T any](in []T, f func(*T)) {
	for i := range in {
		f(&in[i])
	}
}

func number(f float64) float64 { return min(max(f, 0), 1e15) }

func bytesOf(n uint64) uint64 { return min(n, math.MaxInt64) }

func tidyStat(x *report.Stat) {
	x.Server = line(x.Server, 60)
	x.CPU, x.Load, x.NetRx, x.NetTx = number(x.CPU), number(x.Load), number(x.NetRx), number(x.NetTx)
	x.MemUsed, x.MemTotal, x.DiskUsed, x.DiskTotal = bytesOf(x.MemUsed), bytesOf(x.MemTotal), bytesOf(x.DiskUsed), bytesOf(x.DiskTotal)
}

// tidy cuts a report to size.
func tidy(r *report.Report, now time.Time) {
	r.Boot = line(r.Boot, 60)
	i := &r.Instance
	i.Name, i.Version, i.Newer = line(i.Name, 80), line(i.Version, 40), line(i.Newer, 40)
	if i.Name == "" {
		i.Name = "Boatyard"
	}
	i.Panel = strings.TrimSuffix(link(i.Panel), "/")

	r.Servers = first(r.Servers, maxServers)
	each(r.Servers, func(x *report.Server) {
		x.ID, x.Name, x.Status, x.OS, x.Docker = line(x.ID, 60), line(x.Name, 80), line(x.Status, 20), line(x.OS, 80), line(x.Docker, 40)
		if x.Now != nil {
			tidyStat(x.Now)
		}
	})
	r.Services = first(r.Services, maxServices)
	each(r.Services, func(x *report.Service) {
		x.ID, x.Project, x.Environment, x.Name = line(x.ID, 60), line(x.Project, 80), line(x.Environment, 80), line(x.Name, 80)
		x.Kind, x.Server, x.Desired, x.State, x.Health = line(x.Kind, 20), line(x.Server, 60), line(x.Desired, 20), line(x.State, 20), line(x.Health, 20)
		x.CPU, x.Memory = number(x.CPU), bytesOf(x.Memory)
		var urls []string
		for _, u := range first(x.URLs, 20) {
			if u = link(u); u != "" {
				urls = append(urls, u)
			}
		}
		x.URLs = urls
	})
	r.Attention = first(r.Attention, maxItems)
	each(r.Attention, func(x *report.Item) {
		x.Kind, x.Level, x.What, x.Message = line(x.Kind, 40), line(x.Level, 10), line(x.What, 200), line(x.Message, 500)
		x.Service, x.Server = line(x.Service, 60), line(x.Server, 60)
	})
	b := &r.Backups
	b.Jobs, b.Storage = first(b.Jobs, maxServices), first(b.Storage, 50)
	each(b.Jobs, func(x *report.BackupJob) {
		x.What, x.Service, x.Error = line(x.What, 250), line(x.Service, 60), line(x.Error, 500)
	})
	each(b.Storage, func(x *report.Storage) { x.Name, x.Error = line(x.Name, 80), line(x.Error, 500) })
	b.Warnings = first(b.Warnings, 50)
	each(b.Warnings, func(x *string) { *x = line(*x, 500) })
	r.Sites = first(r.Sites, maxServices)
	each(r.Sites, func(x *report.Site) {
		x.Host, x.Service, x.CertError = line(x.Host, 260), line(x.Service, 60), line(x.CertError, 500)
	})

	var alerts []report.Alert
	for _, x := range first(r.Alerts, maxAlerts) {
		x.ID, x.Kind, x.Severity = line(x.ID, 60), line(x.Kind, 40), line(x.Severity, 20)
		x.Title, x.Message, x.Link = line(x.Title, 300), lines(x.Message, 1000), link(x.Link)
		x.Channels = first(x.Channels, 10)
		each(x.Channels, func(c *string) { *c = line(*c, 20) })
		if x.ID == "" || x.Title == "" {
			continue
		}
		// Its clock may be wrong; the list is in order of time.
		if x.At.After(now) || x.At.Before(now.Add(-7*24*time.Hour)) {
			x.At = now
		}
		alerts = append(alerts, x)
	}
	r.Alerts = alerts
	var stats []report.Stat
	from, to := now.Add(-keepStats).Unix(), now.Add(10*time.Minute).Unix()
	for _, x := range first(r.Stats, maxStats) {
		if x.T < from || x.T > to {
			continue
		}
		tidyStat(&x)
		stats = append(stats, x)
	}
	r.Stats = stats
}
