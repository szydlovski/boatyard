package httpx

import (
	"compress/gzip"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSON(t *testing.T) {
	long := map[string]string{"a": strings.Repeat("service ", 1000)}
	for name, c := range map[string]struct {
		accept string
		v      any
		packed bool
	}{
		"long":            {"gzip, br", long, true},
		"short":           {"gzip", map[string]string{"a": "b"}, false},
		"without gzip":    {"", long, false},
		"gzip turned off": {"gzip;q=0", long, false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Encoding", c.accept)
		w := httptest.NewRecorder()
		JSON(w, r, 200, c.v)
		body := w.Body
		if got := w.Header().Get("Content-Encoding") == "gzip"; got != c.packed {
			t.Errorf("%s: packed = %v", name, got)
		} else if got {
			if body.Len() > 1000 {
				t.Errorf("%s: %d bytes", name, body.Len())
			}
			z, err := gzip.NewReader(body)
			if err != nil {
				t.Fatal(err)
			}
			var v map[string]string
			if err := json.NewDecoder(z).Decode(&v); err != nil || v["a"] != long["a"] {
				t.Errorf("%s: unpacked to something else (%v)", name, err)
			}
		}
	}
}
