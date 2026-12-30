package brand

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"boatyard/internal/settings"
)

// View is an Appearance for clients.
type View struct {
	Appearance
	Themes []string `json:"themes"`
	// IconURL is where the icon is served, with a version so browsers
	// pick up a new one; "" while the instance uses the Boatyard icon.
	IconURL string `json:"iconUrl,omitempty"`
}

// ViewOf is a for clients.
func ViewOf(a Appearance) View {
	v := View{Appearance: a, Themes: Themes}
	if a.Icon != nil {
		v.IconURL = "/brand/icon-512.png?v=" + strconv.FormatInt(a.Icon.Updated.Unix(), 10)
	}
	return v
}

// iconSizes are the sizes /brand/icon-<n>.png serves, and the stock file
// each falls back to.
var iconSizes = map[int]string{512: "icon-512.png", 192: "icon-192.png", 180: "apple-touch-icon.png", 96: "badge-96.png", 32: "icon-192.png"}

// Web serves the panel's look.
type Web struct {
	Store settings.Store
	Panel fs.FS  // the built panel, or nil
	About string // what follows a custom name in the installed app's description
	Log   *slog.Logger
}

// Icon serves /brand/{file}; ErrNotFound when there is no such icon.
func (s Web) Icon(w http.ResponseWriter, r *http.Request) error {
	f := r.PathValue("file")
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(f, "icon-"), ".png"))
	stock, ok := iconSizes[n]
	if !ok || f != "icon-"+strconv.Itoa(n)+".png" {
		return settings.ErrNotFound
	}
	b, err := IconPNG(r.Context(), s.Store, n)
	if errors.Is(err, settings.ErrNotFound) {
		if s.Panel == nil {
			return settings.ErrNotFound
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, s.Panel, stock)
		return nil
	}
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, err = w.Write(b)
	return err
}

// Manifest is the installed app's manifest with this instance's name and
// icon, so two instances on one phone look like two apps.
func (s Web) Manifest(w http.ResponseWriter, r *http.Request) error {
	raw, err := fs.ReadFile(s.Panel, "manifest.json")
	if err != nil {
		return settings.ErrNotFound
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	a, err := Load(r.Context(), s.Store)
	if err != nil {
		return err
	}
	if a.Name != m["name"] {
		m["description"] = a.Name + s.About
	}
	m["name"], m["short_name"] = a.Name, a.Name
	m["theme_color"], m["background_color"] = Background[a.Theme], Background[a.Theme]
	if a.Icon != nil {
		v := "?v=" + strconv.FormatInt(a.Icon.Updated.Unix(), 10)
		m["icons"] = []map[string]string{
			{"src": "/brand/icon-192.png" + v, "sizes": "192x192", "type": "image/png"},
			{"src": "/brand/icon-512.png" + v, "sizes": "512x512", "type": "image/png"},
		}
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	return json.NewEncoder(w).Encode(m)
}

// Index serves the panel's index.html with the instance's look already in
// it, so the first paint, the tab title and an "add to home screen" are
// right before any script runs.
func (s Web) Index(w http.ResponseWriter, r *http.Request) {
	raw, err := fs.ReadFile(s.Panel, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := Load(r.Context(), s.Store)
	if err != nil {
		s.Log.Warn("load appearance", "err", err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(brandIndex(raw, ViewOf(a)))
}

func brandIndex(raw []byte, v View) []byte {
	a := v.Appearance
	name := html.EscapeString(a.Name)
	attrs := fmt.Sprintf(` data-theme="%s" style="%s"`, a.Theme, html.EscapeString(cssVars(a)))
	out := bytes.Replace(raw, []byte(`<html lang="en"`), []byte(`<html lang="en"`+attrs), 1)
	out = bytes.Replace(out, []byte(`<title>Boatyard</title>`), []byte(`<title>`+name+`</title>`), 1)
	out = bytes.Replace(out, []byte(`content="Boatyard"`), []byte(`content="`+name+`"`), 1)
	out = bytes.Replace(out, []byte(`name="theme-color" content="#0D0E10"`), []byte(`name="theme-color" content="`+Background[a.Theme]+`"`), 1)
	if Light[a.Theme] {
		out = bytes.Replace(out, []byte(`name="color-scheme" content="dark"`), []byte(`name="color-scheme" content="light"`), 1)
		out = bytes.Replace(out, []byte(`name="apple-mobile-web-app-status-bar-style" content="black"`), []byte(`name="apple-mobile-web-app-status-bar-style" content="default"`), 1)
	}
	if v.IconURL != "" {
		ver := strings.TrimPrefix(v.IconURL, "/brand/icon-512.png")
		out = bytes.Replace(out, []byte(`href="/apple-touch-icon.png"`), []byte(`href="/brand/icon-180.png`+ver+`"`), 1)
		// The inline SVG favicon is the one link rel="icon"; its href is a
		// data URL full of '>', so skip past the closing quote first.
		if i := bytes.Index(out, []byte(`<link rel="icon" href="`)); i >= 0 {
			start := i + len(`<link rel="icon" href="`)
			if q := bytes.IndexByte(out[start:], '"'); q >= 0 {
				if j := bytes.IndexByte(out[start+q:], '>'); j >= 0 {
					end := start + q + j + 1
					out = append(out[:i:i], append([]byte(`<link rel="icon" type="image/png" href="/brand/icon-192.png`+ver+`" />`), out[end:]...)...)
				}
			}
		}
	}
	js, _ := json.Marshal(v)
	tag := []byte(`<script type="application/json" id="boatyard-appearance">` + strings.ReplaceAll(string(js), "<", `<`) + `</script>`)
	return bytes.Replace(out, []byte(`</head>`), append(tag, []byte("\n  </head>")...), 1)
}

// cssVars are the adjustments as CSS custom properties on <html>.
func cssVars(a Appearance) string {
	var b strings.Builder
	if a.Accent != "" {
		b.WriteString("--accent:" + a.Accent + ";")
	}
	fmt.Fprintf(&b, "--boot-bg:%s;", Background[a.Theme]) // the loading screen's
	fmt.Fprintf(&b, "--d:%s;--r:%s", strconv.FormatFloat(float64(a.Density)/100, 'f', -1, 64), strconv.FormatFloat(float64(a.Radius)/100, 'f', -1, 64))
	return b.String()
}
