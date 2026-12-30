//go:build !windows

package oldname

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Names Boatyard itself gave out, wherever they stand in a text. What a
// person named, such as a domain, a bucket or a Tailscale tag with "passify"
// in it, isn't Boatyard's to change.
var given = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`(^|[^\w.-])passify-(postgres|storage|caddy|registry|cloudflared)($|[^\w-])`), "${1}boatyard-${2}${3}"},
	{regexp.MustCompile(`dev\.passify\.`), "dev.boatyard."},
	{regexp.MustCompile(`\.(s3|web)\.passify\.internal`), ".${1}.boatyard.internal"},
	{regexp.MustCompile(`/opt/passify(/|$|["'\s:,])`), "/opt/boatyard${1}"},
	{regexp.MustCompile(`/passify\.(override|checked)\.json`), "/boatyard.${1}.json"},
}

// Text puts the new names in a text.
func Text(s string) string {
	if !strings.Contains(s, "passify") {
		return s
	}
	for _, g := range given {
		// Twice: two names with one character between them share it.
		s = g.re.ReplaceAllString(g.re.ReplaceAllString(s, g.to), g.to)
	}
	return Image(s)
}

var imageRef = regexp.MustCompile(`^(127\.0\.0\.1:\d+/)?passify/([a-z0-9][a-z0-9._-]*)((:[\w.-]+)?(@sha256:[0-9a-f]+)?)$`)

// Image is the new name of an image Boatyard built, or ref itself.
func Image(ref string) string { return imageRef.ReplaceAllString(ref, "${1}boatyard/${2}${3}") }

// JSON puts the new names in every string of a JSON document, keys too.
// Numbers stay as they are written.
func JSON(b []byte) ([]byte, error) {
	if !strings.Contains(string(b), "assify") {
		return b, nil
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(walk(v))
}

func walk(v any) any {
	switch v := v.(type) {
	case string:
		return Text(v)
	case []any:
		for i := range v {
			v[i] = walk(v[i])
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[Text(k)] = walk(x)
		}
		return out
	}
	return v
}
