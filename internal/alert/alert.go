// Package alert tells people when something needs them: a deploy failed,
// a backup failed, the disk is filling up. Alerts go to the devices that
// turned on notifications in the panel (Web Push), to email (SMTP or
// Resend), Discord, Telegram and/or a webhook that takes JSON.
package alert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"boatyard/internal/settings"
)

const keyConfig = "alerts"

// Config says where alerts go (besides subscribed devices) and what
// raises one.
type Config struct {
	// Email sends alerts by email; nil is off.
	Email *EmailConfig `json:"email,omitempty"`
	// WebhookURL receives {"title","message","severity","kind","at",...}
	// as JSON, and also as "text" for Slack-compatible receivers.
	WebhookURL string `json:"webhookUrl,omitempty"`
	// FailedOperations alerts on failed deploys, rollbacks and restarts.
	FailedOperations bool `json:"failedOperations"`
	// DiskFreePercent alerts when free space on a server's data or Docker disk
	// drops below this; 0 turns it off.
	DiskFreePercent int `json:"diskFreePercent"`
	// CPUPercent and MemoryPercent alert when a server's 5-minute average
	// reaches them; 0 turns them off.
	CPUPercent    int `json:"cpuPercent"`
	MemoryPercent int `json:"memoryPercent"`
	// Restarts alerts when a service's container keeps restarting.
	Restarts bool `json:"restarts"`
	Channels
}

// DefaultConfig: failed operations, under 10 % free disk, 90 % CPU or
// memory, restarting containers, and servers that go offline.
func DefaultConfig() Config {
	return Config{FailedOperations: true, DiskFreePercent: 10, CPUPercent: 90, MemoryPercent: 90, Restarts: true,
		Channels: Channels{ServerOffline: true}}
}

// Alert is one message.
type Alert struct {
	Kind     string `json:"kind"`     // operation_failed, backup_failed, disk_low, test
	Severity string `json:"severity"` // warning, critical, info
	Title    string `json:"title"`
	Message  string `json:"message"`
	Link     string `json:"link,omitempty"`
	// Instance is the Boatyard instance's name, so alerts from several
	// instances can be told apart; filled in when sent.
	Instance string `json:"instance,omitempty"`
	// Own is about the relay itself: it never goes through it.
	Own bool `json:"-"`
	// Ref is the sender's own note on what it is about, for OnSent.
	Ref string `json:"-"`
}

// Result is how one destination took an alert.
type Result struct {
	Channel string `json:"channel"` // push, email, webhook, discord, telegram
	Target  string `json:"target"`  // device label, recipients, URL host
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	// Pending: Boatyard Bridge hasn't confirmed yet that it took it.
	Pending bool `json:"pending,omitempty"`
}

// Notifier sends alerts.
type Notifier struct {
	st   settings.Store
	log  *slog.Logger
	http *http.Client
	// PanelURL is the panel's public URL ("" if none): the link in
	// alerts and the contact in push requests.
	PanelURL func() string
	// Instance is the instance's name ("Boatyard" until it is renamed).
	Instance func() string
	// Relay, when set, may take over the delivery of an alert (Boatyard
	// Bridge). Whoever takes one sees to it that it arrives, if need be with
	// DeliverOwn, and puts it among the recent ones with Record.
	Relay func(context.Context, Sent) (Result, bool)
	// OnSent hears of every alert this Notifier delivered itself.
	OnSent func(Sent)
	// Now is the clock, for how long problems last.
	Now func() time.Time
	// resendURL is Resend's API, swapped in tests.
	resendURL string
	// telegramURL is Telegram's bot API, and now the clock, for tests.
	telegramURL string

	mu   sync.Mutex
	last map[string]time.Time // dedup key → last sent
	// recent keeps the latest alerts for the panel.
	recent []Sent
	pushMu sync.Mutex // device list read-modify-write

	probMu   sync.Mutex
	problems map[string]Problem // see problem.go
}

// Sent is an alert as it went out.
type Sent struct {
	Alert
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Results []Result  `json:"results"`
	Error   string    `json:"error,omitempty"`
}

// New returns a Notifier that keeps its configuration in st.
func New(st settings.Store, log *slog.Logger) *Notifier {
	return &Notifier{st: st, log: log, http: &http.Client{Timeout: 20 * time.Second}, last: map[string]time.Time{},
		PanelURL: func() string { return "" }, Instance: func() string { return "Boatyard" }, resendURL: "https://api.resend.com/emails",
		telegramURL: "https://api.telegram.org", Now: time.Now}
}

func (n *Notifier) Config(ctx context.Context) (Config, error) {
	b, err := n.st.Setting(ctx, keyConfig)
	if errors.Is(err, settings.ErrNotFound) {
		return DefaultConfig(), nil
	}
	if err != nil {
		return Config{}, err
	}
	c := DefaultConfig()
	return c, json.Unmarshal(b, &c)
}

// SetConfig saves c. Blank email secrets (SMTP password, Resend API key)
// keep the stored ones.
func (n *Notifier) SetConfig(ctx context.Context, c Config) (Config, error) {
	c.WebhookURL = strings.TrimSpace(c.WebhookURL)
	if c.WebhookURL != "" {
		p, err := url.Parse(c.WebhookURL)
		if err != nil || p.Host == "" || (p.Scheme != "https" && p.Scheme != "http") {
			return c, fmt.Errorf("%q is not an http(s) URL", c.WebhookURL)
		}
	}
	if c.DiskFreePercent < 0 || c.DiskFreePercent > 90 {
		return c, errors.New("disk threshold must be between 0 and 90 %")
	}
	for _, v := range []int{c.CPUPercent, c.MemoryPercent} {
		if v != 0 && (v < 20 || v > 100) {
			return c, errors.New("CPU and memory thresholds must be between 20 and 100 %, or 0 for off")
		}
	}
	old, _ := n.Config(ctx)
	if c.Email != nil {
		if err := c.Email.prepare(old.Email); err != nil {
			return c, err
		}
	}
	if err := c.Channels.prepare(old.Channels); err != nil {
		return c, err
	}
	b, _ := json.Marshal(c)
	return c, n.st.SetSetting(ctx, keyConfig, b)
}

// Recent is the latest alerts, newest first.
func (n *Notifier) Recent() []Sent {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Sent(nil), n.recent...)
}

// Send delivers a to every destination. dedup, when set, keeps the same
// alert from going out more than once per window.
func (n *Notifier) Send(ctx context.Context, a Alert, dedup string, window time.Duration) error {
	if dedup != "" {
		n.mu.Lock()
		if t, ok := n.last[dedup]; ok && time.Since(t) < window {
			n.mu.Unlock()
			return nil
		}
		n.last[dedup] = time.Now()
		n.mu.Unlock()
	}
	_, err := n.deliver(ctx, a, Only{})
	return err
}

// Only narrows a delivery: one channel, or one device.
type Only struct {
	Channel string `json:"channel,omitempty"` // push, email, webhook, discord, telegram; "" is all
	Device  string `json:"device,omitempty"`  // a push device id
}

func (o Only) wants(ch string) bool { return o.Channel == "" || o.Channel == ch }

func (n *Notifier) deliver(ctx context.Context, a Alert, only Only) ([]Result, error) {
	if a.Link == "" {
		a.Link = n.PanelURL()
	}
	if a.Instance == "" {
		a.Instance = n.Instance()
	}
	s := Sent{Alert: a, ID: "alr_" + randomID(), At: time.Now().UTC()}
	if n.Relay != nil && !a.Own && a.Kind != "test" {
		if r, ok := n.Relay(ctx, s); ok {
			return []Result{r}, nil
		}
	}
	return n.deliverOwn(ctx, s, only)
}

// DeliverOwn sends an alert that a relay took but couldn't pass on.
func (n *Notifier) DeliverOwn(ctx context.Context, s Sent) ([]Result, error) {
	return n.deliverOwn(ctx, s, Only{})
}

// Record puts an alert among the recent ones, or changes the one there.
func (n *Notifier) Record(s Sent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if i := slices.IndexFunc(n.recent, func(x Sent) bool { return x.ID == s.ID }); i >= 0 {
		n.recent[i] = s
		return
	}
	n.recent = append([]Sent{s}, n.recent...)
	if len(n.recent) > 30 {
		n.recent = n.recent[:30]
	}
}

func (n *Notifier) deliverOwn(ctx context.Context, s Sent, only Only) ([]Result, error) {
	a := s.Alert
	cfg, err := n.Config(ctx)
	if err != nil {
		return nil, err
	}
	var results []Result
	if only.wants("push") {
		results = append(results, n.pushAll(ctx, a, only.Device)...)
	}
	if only.wants("email") && cfg.Email != nil && only.Device == "" {
		r := Result{Channel: "email", Target: strings.Join(cfg.Email.To, ", ")}
		if err := n.email(ctx, *cfg.Email, a); err != nil {
			r.Error = err.Error()
		} else {
			r.OK = true
		}
		results = append(results, r)
	}
	if only.wants("webhook") && cfg.WebhookURL != "" && only.Device == "" {
		r := Result{Channel: "webhook", Target: hostOf(cfg.WebhookURL)}
		if err := n.webhook(ctx, cfg.WebhookURL, a); err != nil {
			r.Error = err.Error()
		} else {
			r.OK = true
		}
		results = append(results, r)
	}
	results = append(results, n.chats(ctx, cfg, a, only)...)
	var errs []error
	if len(results) == 0 {
		errs = append(errs, errors.New("nowhere to send it: turn on notifications on a device, or set up email, Discord, Telegram or a webhook"))
	}
	for _, r := range results {
		if !r.OK {
			errs = append(errs, fmt.Errorf("%s %s: %s", r.Channel, r.Target, r.Error))
		}
	}
	err = errors.Join(errs...)
	if s.Results = results; s.Results == nil {
		s.Results = []Result{}
	}
	if err != nil {
		s.Error = err.Error()
		if len(results) > 0 {
			n.log.Warn("alert not delivered everywhere", "title", a.Title, "err", err)
		}
	}
	n.log.Info("alert", "kind", a.Kind, "title", a.Title, "destinations", len(results))
	if len(results) == 0 { // tried again until there is somewhere to send it
		n.mu.Lock()
		n.recent = slices.DeleteFunc(n.recent, func(x Sent) bool { return len(x.Results) == 0 && x.Kind == a.Kind && x.Title == a.Title })
		n.mu.Unlock()
	}
	n.Record(s)
	if n.OnSent != nil && a.Kind != "test" {
		n.OnSent(s)
	}
	return results, err
}

// Test sends a test alert, to every destination or only one. Every
// destination's result comes back, also when some fail.
func (n *Notifier) Test(ctx context.Context, only Only, by string) ([]Result, error) {
	msg := "Notifications from this server reach you."
	if by != "" {
		msg = "Sent by " + by + " from the panel. Notifications from this server reach you."
	}
	return n.deliver(ctx, Alert{Kind: "test", Severity: "info", Title: "Boatyard test notification", Message: msg}, only)
}

func (n *Notifier) webhook(ctx context.Context, u string, a Alert) error {
	body := map[string]any{
		"kind": a.Kind, "severity": a.Severity, "title": a.Title, "message": a.Message,
		"link": a.Link, "instance": a.Instance, "at": time.Now().UTC(), "text": a.Title + "\n" + a.Message,
	}
	return n.postJSON(ctx, u, body)
}

// do sends req; a non-2xx answer is an error carrying the status.
func (n *Notifier) do(req *http.Request) (int, error) {
	res, err := n.http.Do(req)
	if err != nil {
		return 0, withoutURL(err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return res.StatusCode, fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(msg)))
	}
	return res.StatusCode, nil
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return p.Host
	}
	return u
}

func validAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address != ""
}
