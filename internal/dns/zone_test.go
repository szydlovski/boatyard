package dns

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A page asks which domains a zone covers. A provider that takes the call and
// doesn't answer must not hold it up.
func TestCoveredDoesNotWait(t *testing.T) {
	ctx := t.Context()
	m, _ := newManager(t)
	if _, err := m.AddConnection(ctx, "cloudflare", "cf", "cf-token"); err != nil {
		t.Fatal(err)
	}
	asked, stop := make(chan struct{}, 10), make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer hung.Close()
	defer close(stop)
	m.SetCloudflareBase(hung.URL)
	m.mu.Lock()
	m.zonesAt = time.Time{}
	m.mu.Unlock()

	start := time.Now()
	for range 3 {
		if !m.Covered(ctx, "app.acme.dev") || m.Covered(ctx, "app.other.org") {
			t.Error("the last known zones don't count")
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("waited %v", d)
	}
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Error("an old list isn't read again")
	}
	if len(asked) > 0 {
		t.Error("read more than once at a time")
	}
}
