package mcp

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	if os.Getenv("BOATYARD_SCRIPT_CHILD") == "1" {
		ServeScriptChild()
		os.Exit(0)
	}
	scriptCommand = func(ctx context.Context) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		cmd.Env = []string{"BOATYARD_SCRIPT_CHILD=1"}
		return cmd, nil
	}
	os.Exit(m.Run())
}

// setupIsolated is setup with scripts in a child process, as boatyard-server runs
// them.
func setupIsolated(t *testing.T, isolate bool) (*sdk.ClientSession, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{}
	hs := httptest.NewServer(api)
	t.Cleanup(hs.Close)
	srv := sdk.NewServer(&sdk.Implementation{Name: "boatyard", Version: Version}, nil)
	(&tools{c: &Client{BaseURL: hs.URL, Token: "test-token"}, poll: 5 * time.Millisecond, isolate: isolate}).register(srv)
	st, ct := sdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, api
}

// A script in a child process works as one in-process: API calls,
// waiting, redaction, errors.
func TestRunScriptIsolated(t *testing.T) {
	cs, api := setupIsolated(t, true)
	out, isErr := call(t, cs, "run_script", map[string]any{"script": `
		const s = api.call("services.get", {id: "demos.production.redis"});
		console.log("state", s.status.state);
		const op = api.call("services.restart", {id: "demos.production.redis"});
		const done = api.wait(op);
		return {env: s.spec.env, final: done.state};`})
	if isErr {
		t.Fatal(out)
	}
	for _, want := range []string{`"state running"`, `"final": "succeeded"`, `"REDIS_PASSWORD": "<hidden>"`, `"calls": 3`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Error("a secret leaked through a script")
	}
	if !api.did("POST /api/v1/services/demos.production.redis/restart") {
		t.Error("restart not sent")
	}
	out, isErr = call(t, cs, "run_script", map[string]any{"script": `api.call("services.get", {id: "demos.production.missing"})`})
	if !isErr || !strings.Contains(out, "not_found") {
		t.Errorf("API errors should throw: %s", out)
	}
}

// TestOutOfMemory: the ways a child ends when the kernel refuses it memory,
// and an ordinary crash, whose report starts with the reason.
func TestOutOfMemory(t *testing.T) {
	for _, s := range []string{
		"fatal error: runtime: out of memory\n",
		"SIGSEGV: segmentation violation\nPC=0x43bebc m=5 sigcode=1 addr=0x0\n\ngoroutine 0 [idle]:\nruntime.(*spanQueue).tryDrain(0x400?)\n",
	} {
		if !outOfMemory(s) {
			t.Errorf("not read as out of memory: %q", s)
		}
	}
	crash := "panic: boom\n\ngoroutine 1 [running]:\nmain.main()\n\t/x.go:1\ncs     0x33\nfs     0x0\ngs     0x0\n"
	if outOfMemory(crash) {
		t.Error("an ordinary crash read as out of memory")
	}
	if got, want := firstLines(crash, 2), "panic: boom | goroutine 1 [running]:"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestScriptMemoryIsBounded (security audit 2026-12-13, M1): a script
// that allocates without end stops with a memory error, and boatyard-server's
// own heap doesn't grow with it.
func TestScriptMemoryIsBounded(t *testing.T) {
	cs, _ := setupIsolated(t, true)
	for _, script := range []string{
		"let a=[]; for(;;) a.push('x'.repeat(1<<20)+a.length)",
		"let s='x'.repeat(2**31); return s.length",
	} {
		before := heapInUse()
		var peak atomic.Uint64
		peak.Store(before)
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
					if h := heapInUse(); h > peak.Load() {
						peak.Store(h)
					}
				}
			}
		}()
		out, isErr := call(t, cs, "run_script", map[string]any{"script": script, "timeoutSeconds": 20})
		close(stop)
		<-done
		if !isErr || !strings.Contains(out, "memory") {
			t.Errorf("%s: want a memory error, got %v %s", script, isErr, out)
		}
		if grew := int64(peak.Load()) - int64(before); grew > 128<<20 {
			t.Errorf("%s: boatyard-server's heap grew by %d MB", script, grew>>20)
		}
	}
}
