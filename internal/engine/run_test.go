package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

type slowWriter struct{}

func (slowWriter) Write(b []byte) (int, error) {
	time.Sleep(6 * time.Second)
	return len(b), nil
}

// A command that ended well is no failure when its output takes longer to
// save than run waits for it. One that failed still is.
func TestRunSlowOutput(t *testing.T) {
	for _, tc := range []struct{ exit, want string }{{"0", ""}, {"3", "sh -c: exit status 3"}} {
		t.Run("exit "+tc.exit, func(t *testing.T) {
			t.Parallel()
			err := run(context.Background(), slowWriter{}, "", nil, "sh", "-c", "echo out; exit "+tc.exit)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}
