package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"boatyard/internal/secret"
	"boatyard/internal/store"
)

func newRunner(t *testing.T) (*Runner, *Hub) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := NewHub()
	return NewRunner(st, hub, slog.New(slog.NewTextHandler(io.Discard, nil))), hub
}

// The final event must arrive after the service is free, or clients that
// refetch on it see a stale "busy".
func TestFinalEventAfterServiceIsFree(t *testing.T) {
	r, hub := newRunner(t)
	ch, cancel := hub.Subscribe()
	defer cancel()
	release := make(chan struct{})
	op, err := r.Start(context.Background(), Request{ServiceID: "svc_a", Kind: "deploy", Steps: []string{"one"}},
		func(ctx context.Context, rep *Reporter) error {
			rep.Step("one")
			<-release
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	// A second start while running is refused with the running op.
	_, err = r.Start(context.Background(), Request{ServiceID: "svc_a", Kind: "deploy"}, func(context.Context, *Reporter) error { return nil })
	var busy *BusyError
	if !errors.As(err, &busy) || busy.Op.ID != op.ID {
		t.Fatalf("want BusyError for %s, got %v", op.ID, err)
	}
	close(release)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Type == "op" && e.Op.State == "succeeded" {
				if b := r.Busy("svc_a"); b != "" {
					t.Fatalf("service still busy (%s) when success was announced", b)
				}
				return
			}
		case <-deadline:
			t.Fatal("no final event")
		}
	}
}

func TestIdempotencyKeyReturnsSameOp(t *testing.T) {
	r, _ := newRunner(t)
	done := make(chan struct{})
	job := func(context.Context, *Reporter) error { <-done; return nil }
	a, err := r.Start(context.Background(), Request{ServiceID: "svc_b", Kind: "deploy", IdemKey: "k1"}, job)
	if err != nil {
		t.Fatal(err)
	}
	// Retried while running: same op, not "busy".
	if again, err := r.Start(context.Background(), Request{ServiceID: "svc_b", Kind: "deploy", IdemKey: "k1"}, job); err != nil || again.ID != a.ID {
		t.Fatalf("retry while running must return %s, got %s (%v)", a.ID, again.ID, err)
	}
	close(done)
	r.Wait()
	b, err := r.Start(context.Background(), Request{ServiceID: "svc_b", Kind: "deploy", IdemKey: "k1"}, job)
	if err != nil || b.ID != a.ID {
		t.Fatalf("retry with the same key must return %s, got %s (%v)", a.ID, b.ID, err)
	}
}

func TestBriefOperationsAreWaitedFor(t *testing.T) {
	r, _ := newRunner(t)
	ctx := context.Background()
	release := make(chan struct{})
	if _, err := r.Start(ctx, Request{ServiceID: "svc_c", Kind: "clean up", Brief: true}, func(context.Context, *Reporter) error { <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { close(release) })
	stay := make(chan struct{})
	if _, err := r.Start(ctx, Request{ServiceID: "svc_c", Kind: "deploy"}, func(context.Context, *Reporter) error { <-stay; return nil }); err != nil {
		t.Fatalf("after a brief operation: %v", err)
	}
	var busy *BusyError
	if _, err := r.Start(ctx, Request{ServiceID: "svc_c", Kind: "deploy"}, nil); !errors.As(err, &busy) {
		t.Errorf("a deploy is not waited for: %v", err)
	}
	close(stay)
	r.Wait()
}

// A build's output is saved many lines at a time, whole and in order, and
// reaches whoever follows it live.
func TestLongOutput(t *testing.T) {
	r, hub := newRunner(t)
	ch, cancel := hub.Subscribe()
	defer cancel()
	const n = 3000
	op, err := r.Start(context.Background(), Request{ServiceID: "svc_a", Kind: "deploy"}, func(_ context.Context, rep *Reporter) error {
		w := rep.Writer()
		var out strings.Builder
		for i := range n {
			fmt.Fprintf(&out, "line %d\r\n\n", i)
		}
		out.WriteString("no newline")
		for rest := out.String(); rest != ""; { // cut anywhere, as a pipe does
			k := min(len(rest), 32<<10)
			if _, err := io.WriteString(w, rest[:k]); err != nil {
				return err
			}
			rest = rest[k:]
		}
		w.Flush()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	logs, err := r.st.Logs(context.Background(), op.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != n+2 {
		t.Fatalf("%d lines saved, want %d", len(logs), n+2)
	}
	for i, l := range logs[:n] {
		if want := fmt.Sprintf("line %d", i); l.Line != want || l.Seq != i+1 {
			t.Fatalf("line %d is %d %q, want %q", i+1, l.Seq, l.Line, want)
		}
	}
	if logs[n].Line != "no newline" || logs[n+1].Line != "✓ done" {
		t.Errorf("the end is %q, %q", logs[n].Line, logs[n+1].Line)
	}
	live := 0
	for {
		select {
		case e := <-ch:
			if e.Type == "log" {
				live++
			}
			continue
		default:
		}
		break
	}
	if live != len(logs) {
		t.Errorf("%d lines seen live, want %d", live, len(logs))
	}
}
