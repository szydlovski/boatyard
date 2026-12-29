// Package tailnet makes Passify a device on the owner's Tailscale network.
// It runs inside passifyd (no tailscaled, no change to the server's own
// network) and does three things: it dials devices there (backups, and the
// apps that may), and answers there for the panel and for private services,
// each as a device of its own. Off unless someone turns it on.
package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"passify/internal/store"
)

const (
	keyConfig = "tailscale"
	keyNames  = "tailscale.names"
	// DefaultTag is what devices are tagged with when Passify itself makes
	// their keys, so that one access rule covers them all.
	DefaultTag = "tag:passify"
)

// Config is how Passify joins the network.
type Config struct {
	Enabled bool `json:"enabled"`
	// Hostname is this server's device name.
	Hostname string `json:"hostname"`
	// Key signs devices in: an auth key, or an OAuth client secret with
	// which Passify makes auth keys itself. Without one a person opens a
	// sign-in link for every device.
	Key string `json:"key,omitempty"`
	// Tags for the devices, with an OAuth client secret only.
	Tags []string `json:"tags,omitempty"`
	// Panel serves the panel at this server's device name.
	Panel bool `json:"panel"`
	// Domains of the owner's that lead to other devices.
	Domains []DeviceDomain `json:"domains,omitempty"`
}

// Key kinds, as the API names them.
const (
	KeyNone  = ""
	KeyAuth  = "auth"
	KeyOAuth = "oauth"
)

// KeyKind says what the key is, without showing it.
func (c Config) KeyKind() string {
	switch {
	case c.Key == "":
		return KeyNone
	case strings.HasPrefix(c.Key, "tskey-client-"):
		return KeyOAuth
	}
	return KeyAuth
}

var (
	hostnameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	tagRe      = regexp.MustCompile(`^tag:[a-zA-Z][a-zA-Z0-9-]*$`)
	keyRe      = regexp.MustCompile(`^tskey-[A-Za-z0-9-]+$`)
)

// Normalize trims what a person typed and fills in the defaults.
func (c *Config) Normalize() {
	c.Hostname = strings.ToLower(strings.TrimSpace(c.Hostname))
	if c.Hostname == "" {
		c.Hostname = DefaultHostname()
	}
	c.Key = strings.TrimSpace(c.Key)
	var tags []string
	for _, t := range c.Tags {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if !strings.HasPrefix(t, "tag:") {
			t = "tag:" + t
		}
		if !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	if len(tags) == 0 {
		tags = []string{DefaultTag}
	}
	c.Tags = tags
	c.normalizeDomains()
}

// Validate expects a normalized config.
func (c Config) Validate() error {
	if !hostnameRe.MatchString(c.Hostname) {
		return errors.New("the device name must be lowercase letters, digits and dashes")
	}
	if c.Key != "" && !keyRe.MatchString(c.Key) {
		return errors.New("the key must start with tskey-auth- or tskey-client-")
	}
	if strings.HasPrefix(c.Key, "tskey-api-") {
		return errors.New("that is an API access token; Passify needs an OAuth client secret (tskey-client-…) or an auth key (tskey-auth-…)")
	}
	for _, t := range c.Tags {
		if !tagRe.MatchString(t) {
			return fmt.Errorf("%q is not a tag; tags look like tag:passify", t)
		}
	}
	return c.validateDomains()
}

// DefaultHostname is passify-<this server's name>.
func DefaultHostname() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(strings.ToLower(h), ".")
	h = strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(h, "-"), "-")
	if h == "" || h == "localhost" || strings.HasPrefix(h, "passify") {
		if hostnameRe.MatchString(h) && strings.HasPrefix(h, "passify") {
			return h
		}
		return "passify"
	}
	h = "passify-" + h
	if len(h) > 63 {
		h = strings.TrimRight(h[:63], "-")
	}
	return h
}

// authKey is what tsnet signs a device in with. Keys made from an OAuth
// client secret would by default be for devices that vanish when they go
// offline.
func (c Config) authKey() (key string, tags []string) {
	if c.KeyKind() == KeyOAuth {
		return c.Key + "?ephemeral=false&preauthorized=true", c.Tags
	}
	return c.Key, nil
}

func loadConfig(ctx context.Context, st *store.Store) (Config, error) {
	var c Config
	b, err := st.Setting(ctx, keyConfig)
	if errors.Is(err, store.ErrNotFound) || (err == nil && len(b) == 0) {
		c.Normalize()
		return c, nil
	}
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	c.Normalize()
	return c, err
}
