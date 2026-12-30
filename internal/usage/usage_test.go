package usage

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/client"
)

// Containers are summed per service, and one that restarts is named once.
func TestServices(t *testing.T) {
	var asked atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.47")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			if !strings.Contains(r.URL.Query().Get("filters"), "dev.boatyard.service") || r.URL.Query().Get("all") != "1" {
				t.Errorf("asked for %s", r.URL.RawQuery)
			}
			c := func(id, svc, state string) string {
				return fmt.Sprintf(`{"Id":%q,"State":%q,"Labels":{"dev.boatyard.service":%q}}`, id, state, svc)
			}
			fmt.Fprintf(w, "[%s]", strings.Join([]string{c("a1", "svc_a", "running"), c("a2", "svc_a", "running"),
				c("b1", "svc_b", "restarting"), c("b2", "svc_b", "restarting"), c("c1", "svc_c", "exited"), c("d1", "svc_d", "running")}, ","))
		case strings.Contains(r.URL.Path, "/containers/d1/"):
			http.Error(w, `{"message":"gone"}`, 404)
		case strings.HasSuffix(r.URL.Path, "/stats"):
			asked.Add(1)
			fmt.Fprint(w, `{"cpu_stats":{"cpu_usage":{"total_usage":300},"system_cpu_usage":2000,"online_cpus":2},
				"precpu_stats":{"cpu_usage":{"total_usage":200},"system_cpu_usage":1000},
				"memory_stats":{"usage":1000,"stats":{"inactive_file":400}}}`)
		}
	}))
	defer srv.Close()
	dc, err := client.New(client.WithHost("tcp://" + strings.TrimPrefix(srv.URL, "http://")))
	if err != nil {
		t.Fatal(err)
	}
	list, err := List(context.Background(), dc)
	if err != nil || len(list) != 6 {
		t.Fatalf("%d containers, %v", len(list), err)
	}
	var s Sampler
	got := s.Services(context.Background(), dc, list)
	if u := got.Usage["svc_a"]; len(got.Usage) != 1 || u.CPU != 40 || u.Memory != 1200 {
		t.Errorf("use %+v", got.Usage)
	}
	if !slices.Equal(got.Restarting, []string{"svc_b"}) || asked.Load() != 2 {
		t.Errorf("restarting %v, %d asked", got.Restarting, asked.Load())
	}
	if none := s.Services(context.Background(), dc, nil); none.Restarting == nil {
		t.Error("none restarting looks like nobody looked")
	}
}
