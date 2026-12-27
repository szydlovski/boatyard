package httpx

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// SPA serves the built panel and falls back to index.html so client-side
// routes like /p/acme load on refresh. Hashed assets are cached for good.
func SPA(panel fs.FS, index http.HandlerFunc) http.Handler {
	files := http.FileServerFS(panel)
	var packed packedFiles
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if st, err := fs.Stat(panel, p); p == "" || err != nil || st.IsDir() {
			// A tab from before an update may ask for a script this version
			// doesn't have. The page itself would be a confusing answer.
			if strings.HasPrefix(p, "assets/") {
				http.NotFound(w, r)
				return
			}
			index(w, r)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case p == "sw.js" || p == "manifest.json" || p == "favicon.svg" || strings.HasSuffix(p, ".png"):
			// A new version of the panel (or its icon) must reach browsers
			// and installed apps.
			w.Header().Set("Cache-Control", "no-cache")
		}
		if kind := packable[path.Ext(p)]; kind != "" && strings.HasPrefix(p, "assets/") {
			w.Header().Set("Vary", "Accept-Encoding")
			if small := packed.of(panel, p); small != nil && r.Header.Get("Range") == "" && takesGzip(r) {
				w.Header().Set("Content-Type", kind)
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(small)))
				if r.Method != http.MethodHead {
					_, _ = w.Write(small)
				}
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

// packable are the panel's files worth compressing, with their types.
var packable = map[string]string{
	".js":  "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8",
	".svg": "image/svg+xml",
}

// packedFiles keeps the panel's hashed files compressed. Each is compressed
// when first asked for; its name changes with its content, so it never gets
// stale.
type packedFiles struct{ files sync.Map } // name → func() []byte

// of returns the file compressed, or nil when it can't be read.
func (p *packedFiles) of(panel fs.FS, name string) []byte {
	pack, _ := p.files.LoadOrStore(name, sync.OnceValue(func() []byte {
		raw, err := fs.ReadFile(panel, name)
		if err != nil {
			return nil
		}
		var b bytes.Buffer
		z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
		_, _ = z.Write(raw) // a buffer takes everything
		_ = z.Close()
		return b.Bytes()
	}))
	return pack.(func() []byte)()
}

// takesGzip reports whether the browser accepts gzip.
func takesGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			_, val, given := strings.Cut(q, "=")
			return !given || strings.Trim(val, " 0.") != "" // q=0 is a no
		}
	}
	return false
}

// JSON writes v, gzipped when it is worth it and the caller takes it.
func JSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "Accept-Encoding")
	b, _ := json.Marshal(v)
	if len(b) >= 2048 && takesGzip(r) {
		var small bytes.Buffer
		z, _ := gzip.NewWriterLevel(&small, gzip.BestSpeed)
		_, _ = z.Write(b)
		_ = z.Close()
		h.Set("Content-Encoding", "gzip")
		b = small.Bytes()
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
