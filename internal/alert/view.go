package alert

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Hidden is what read-only users see in place of a secret address, and may
// send back.
const Hidden = "<hidden>"

type SMTPView struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Security    string `json:"security"`
	HasPassword bool   `json:"hasPassword"`
}

type EmailView struct {
	Provider        string    `json:"provider"`
	From            string    `json:"from"`
	To              []string  `json:"to"`
	SMTP            *SMTPView `json:"smtp,omitempty"`
	HasResendAPIKey bool      `json:"hasResendApiKey"`
}

type DeviceView struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Service string `json:"service"` // the push service's host
	// EndpointHash lets a browser find itself in the list without the
	// endpoint being shown: hex SHA-256 of the endpoint, first 16 chars.
	EndpointHash string    `json:"endpointHash"`
	CreatedAt    time.Time `json:"createdAt"`
	LastSentAt   time.Time `json:"lastSentAt,omitzero"`
	LastError    string    `json:"lastError,omitempty"`
}

// View is the notification settings for clients.
type View struct {
	PushPublicKey    string       `json:"pushPublicKey"`
	Devices          []DeviceView `json:"devices"`
	Email            *EmailView   `json:"email,omitempty"`
	WebhookURL       string       `json:"webhookUrl"`
	FailedOperations bool         `json:"failedOperations"`
	DiskFreePercent  int          `json:"diskFreePercent"`
	CPUPercent       int          `json:"cpuPercent"`
	MemoryPercent    int          `json:"memoryPercent"`
	Restarts         bool         `json:"restarts"`
	ChannelsView
	Recent []Sent `json:"recent"`
}

// ChannelsView is the chat part of the notification settings. The bot
// token is never sent back; the Discord URL is hidden from read-only users
// , like the webhook's.
type ChannelsView struct {
	DiscordURL    string        `json:"discordUrl"`
	Telegram      *TelegramView `json:"telegram,omitempty"`
	ServerOffline bool          `json:"serverOffline"`
	Certificates  bool          `json:"certificates"`
}

type TelegramView struct {
	Chat   string `json:"chat"`
	HasBot bool   `json:"hasBot"`
}

func viewChannels(c Channels) ChannelsView {
	v := ChannelsView{DiscordURL: c.DiscordURL, ServerOffline: c.ServerOffline, Certificates: c.Certificates}
	if c.Telegram != nil {
		v.Telegram = &TelegramView{Chat: c.Telegram.Chat, HasBot: c.Telegram.BotToken != ""}
	}
	return v
}

// keepLeftOut fills req with the current value of every setting the request
// left out, or sent back hidden as a read-only user sees it.
func keepLeftOut(sent map[string]json.RawMessage, cur Config, req *Config) {
	given := map[string]bool{}
	for k := range sent {
		given[strings.ToLower(k)] = true // encoding/json takes any case
	}
	for name, keep := range map[string]func(){
		"email":            func() { req.Email = cur.Email },
		"webhookUrl":       func() { req.WebhookURL = cur.WebhookURL },
		"failedOperations": func() { req.FailedOperations = cur.FailedOperations },
		"diskFreePercent":  func() { req.DiskFreePercent = cur.DiskFreePercent },
		"cpuPercent":       func() { req.CPUPercent = cur.CPUPercent },
		"memoryPercent":    func() { req.MemoryPercent = cur.MemoryPercent },
		"restarts":         func() { req.Restarts = cur.Restarts },
		"discordUrl":       func() { req.DiscordURL = cur.DiscordURL },
		"telegram":         func() { req.Telegram = cur.Telegram },
		"serverOffline":    func() { req.ServerOffline = cur.ServerOffline },
		"certificates":     func() { req.Certificates = cur.Certificates },
	} {
		if !given[strings.ToLower(name)] {
			keep()
		}
	}
	if req.WebhookURL == Hidden {
		req.WebhookURL = cur.WebhookURL
	}
	if req.DiscordURL == Hidden {
		req.DiscordURL = cur.DiscordURL
	}
}

// View is c and the devices as clients see them: secrets are left out.
func (n *Notifier) View(ctx context.Context, c Config) (View, error) {
	recent := n.Recent()
	if recent == nil {
		recent = []Sent{}
	}
	key, err := n.PublicKey(ctx)
	if err != nil {
		return View{}, err
	}
	ds, err := n.Devices(ctx)
	if err != nil {
		return View{}, err
	}
	v := View{PushPublicKey: key, Devices: []DeviceView{}, WebhookURL: c.WebhookURL,
		FailedOperations: c.FailedOperations, DiskFreePercent: c.DiskFreePercent, CPUPercent: c.CPUPercent,
		MemoryPercent: c.MemoryPercent, Restarts: c.Restarts, ChannelsView: viewChannels(c.Channels), Recent: recent}
	for _, d := range ds {
		host := d.Endpoint
		if u, err := url.Parse(d.Endpoint); err == nil {
			host = u.Host
		}
		sum := sha256.Sum256([]byte(d.Endpoint))
		v.Devices = append(v.Devices, DeviceView{ID: d.ID, Label: d.Label, Service: host, EndpointHash: hex.EncodeToString(sum[:])[:16], CreatedAt: d.CreatedAt, LastSentAt: d.LastSentAt, LastError: d.LastError})
	}
	if e := c.Email; e != nil {
		v.Email = &EmailView{Provider: e.Provider, From: e.From, To: e.To, HasResendAPIKey: e.ResendAPIKey != ""}
		if e.SMTP != nil {
			v.Email.SMTP = &SMTPView{Host: e.SMTP.Host, Port: e.SMTP.Port, Username: e.SMTP.Username, Security: e.SMTP.Security, HasPassword: e.SMTP.Password != ""}
		}
	}
	return v, nil
}

// DeviceLabel names a browser from its user agent: "Chrome on Android".
func DeviceLabel(ua string) string {
	osName := "a computer"
	for _, o := range [][2]string{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"}, {"Mac OS X", "Mac"}, {"Macintosh", "Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"}} {
		if strings.Contains(ua, o[0]) {
			osName = o[1]
			break
		}
	}
	b := "Browser"
	switch {
	case strings.Contains(ua, "Edg/"):
		b = "Edge"
	case strings.Contains(ua, "Firefox/"), strings.Contains(ua, "FxiOS/"):
		b = "Firefox"
	case strings.Contains(ua, "Chrome/"), strings.Contains(ua, "CriOS/"):
		b = "Chrome"
	case strings.Contains(ua, "Safari/"):
		b = "Safari"
	}
	return b + " on " + osName
}

// Update saves the settings in body, a JSON object. What it leaves out keeps
// its value, and blank secrets keep the stored ones; "email": null and
// "telegram": null turn them off. bad says that the request is at fault.
func (n *Notifier) Update(ctx context.Context, body []byte) (c Config, bad bool, err error) {
	var req Config
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return c, true, fmt.Errorf("invalid JSON body: %w", err)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(body, &sent); err != nil {
		return c, true, fmt.Errorf("invalid JSON body: %w", err)
	}
	cur, err := n.Config(ctx)
	if err != nil {
		return c, false, err // saving now could wipe what can't be read
	}
	keepLeftOut(sent, cur, &req)
	c, err = n.SetConfig(ctx, req)
	return c, true, err
}

// Subscription is a browser's PushSubscription as it sends it, plus a label.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	ExpirationTime *float64 `json:"expirationTime"` // browsers send it
	Label          string   `json:"label"`
}

// Device is the subscription for Subscribe; ua names it when it has no label.
func (s Subscription) Device(ua string) Device {
	if s.Label == "" {
		s.Label = DeviceLabel(ua)
	}
	return Device{Endpoint: s.Endpoint, P256dh: s.Keys.P256dh, Auth: s.Keys.Auth, Label: s.Label}
}

// Destinations counts where alerts go.
func (n *Notifier) Destinations(ctx context.Context) (int, error) {
	c, err := n.Config(ctx)
	if err != nil {
		return 0, err
	}
	ds, err := n.Devices(ctx)
	count := len(ds)
	for _, on := range []bool{c.Email != nil, c.WebhookURL != "", c.DiscordURL != "", c.Telegram != nil} {
		if on {
			count++
		}
	}
	return count, err
}
