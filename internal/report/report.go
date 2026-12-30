// Package report is what a Boatyard instance tells Boatyard Bridge, and both
// ends of telling it. The types below are the whole of what leaves an
// instance: every field is filled in one by one, never copied from a spec,
// a setting or a log.
package report

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Format is the version of Report. Fields are only ever added, so a Bridge
// reads the reports of older and newer instances alike.
const Format = 1

// Report is an instance as it is now. Each one replaces the one before,
// except for Alerts and Stats, which are added to what Bridge has.
type Report struct {
	Format int       `json:"format"`
	Boot   string    `json:"boot"` // changes with every start of Boatyard
	At     time.Time `json:"at"`
	// ThroughBridge: Bridge sends this instance's alerts.
	ThroughBridge bool `json:"throughBridge"`

	Instance  Instance  `json:"instance"`
	Servers   []Server  `json:"servers"`
	Services  []Service `json:"services"`
	Attention []Item    `json:"attention"`
	Backups   Backups   `json:"backups"`
	Sites     []Site    `json:"sites"`

	Alerts []Alert `json:"alerts,omitempty"` // not accepted yet
	Stats  []Stat  `json:"stats,omitempty"`  // not accepted yet
}

type Instance struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Newer is a newer version that is out.
	Newer string `json:"newer,omitempty"`
	// Panel is the panel's address, for links: https://….
	Panel string `json:"panel,omitempty"`
}

// Main is the ID of the server Boatyard itself runs on.
const Main = "local"

type Server struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"` // online, offline, unreachable, waiting
	LastSeen   time.Time `json:"lastSeen,omitzero"`
	OS         string    `json:"os,omitempty"`
	Docker     string    `json:"docker,omitempty"`
	CPUs       int       `json:"cpus,omitempty"`
	Memory     int64     `json:"memory,omitempty"`
	Containers int       `json:"containers"` // running
	Now        *Stat     `json:"now,omitempty"`
}

// Stat is how busy a server is, at one moment or on average over 5 minutes.
type Stat struct {
	Server    string  `json:"server"`
	T         int64   `json:"t"`   // unix seconds
	CPU       float64 `json:"cpu"` // percent
	Load      float64 `json:"load"`
	MemUsed   uint64  `json:"memUsed"`
	MemTotal  uint64  `json:"memTotal"`
	DiskUsed  uint64  `json:"diskUsed"` // of the fullest disk
	DiskTotal uint64  `json:"diskTotal"`
	NetRx     float64 `json:"netRx"` // bytes per second
	NetTx     float64 `json:"netTx"`
}

type Service struct {
	ID          string    `json:"id"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Server      string    `json:"server"` // a Server's ID
	Desired     string    `json:"desired"`
	State       string    `json:"state"`
	Health      string    `json:"health,omitempty"`
	Busy        bool      `json:"busy,omitempty"` // an operation is running
	URLs        []string  `json:"urls,omitempty"`
	LastDeploy  time.Time `json:"lastDeploy,omitzero"`
	Undeployed  bool      `json:"undeployed,omitempty"` // has changes that aren't deployed
	CPU         float64   `json:"cpu"`                  // percent of one core
	Memory      uint64    `json:"memory"`
}

// Item is something that needs a look.
type Item struct {
	Kind    string `json:"kind"`
	Level   string `json:"level"` // bad, warn or hint
	What    string `json:"what,omitempty"`
	Message string `json:"message"`
	Service string `json:"service,omitempty"` // ID
	Server  string `json:"server,omitempty"`  // ID
}

type Backups struct {
	Jobs     []BackupJob `json:"jobs"`
	Storage  []Storage   `json:"storage"`
	Warnings []string    `json:"warnings,omitempty"`
}

// BackupJob is one thing that is backed up: Boatyard itself, or a service.
type BackupJob struct {
	What        string    `json:"what"` // "Boatyard", or project.environment.name
	Service     string    `json:"service,omitempty"`
	LastSuccess time.Time `json:"lastSuccess,omitzero"`
	LastFailure time.Time `json:"lastFailure,omitzero"`
	Error       string    `json:"error,omitempty"`
}

// Storage is a place backups go to.
type Storage struct {
	Name         string    `json:"name"`
	FailingSince time.Time `json:"failingSince,omitzero"`
	Error        string    `json:"error,omitempty"`
}

type Site struct {
	Host      string    `json:"host"`
	Service   string    `json:"service,omitempty"`   // ID
	Checked   bool      `json:"checked"`             // it has an uptime check
	Down      bool      `json:"down,omitempty"`      // which fails
	CertUntil time.Time `json:"certUntil,omitzero"`  // when its certificate expires
	CertError string    `json:"certError,omitempty"` // why it has none
}

// Alert is one the instance raised.
type Alert struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"` // critical, warning or info
	Title    string    `json:"title"`
	Message  string    `json:"message"`
	Link     string    `json:"link,omitempty"`
	// Send: Bridge should tell people. Otherwise the instance did, through
	// Channels, or tried to.
	Send     bool     `json:"send,omitempty"`
	Channels []string `json:"channels,omitempty"`
	Failed   bool     `json:"failed,omitempty"` // it reached nobody
}

// Reply is all Bridge ever answers: it can't ask an instance for anything.
type Reply struct {
	Accepted bool `json:"accepted"`
	// NoChannels: Bridge has nowhere to send alerts yet, so it didn't take
	// over those meant to be sent.
	NoChannels bool `json:"noChannels,omitempty"`
}

// ---- text ----

const (
	maxText    = 300
	maxMessage = 1000
)

var passwordInURL = regexp.MustCompile(`(://[^/\s:@]*):[^/\s@]+@`)

// Text makes an error or a message fit to leave the instance: passwords in
// addresses are taken out, and it is cut to 300 characters.
func Text(s string) string { return text(s, maxText) }

func text(s string, most int) string {
	s = passwordInURL.ReplaceAllString(strings.TrimSpace(s), "$1:…@")
	return Cut(s, most)
}

// Cut shortens s to at most n characters.
func Cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
