package api

import (
	"testing"

	"boatyard/internal/oldname"
)

// The move to the name Boatyard gives sign-ins the print that counts now.
func TestMovedSignInsCount(t *testing.T) {
	s := &Server{token: "pfy_abc"}
	if got := oldname.TokenPrint([]byte("pfy_abc\n"), "boatyard"); got != s.tokenFP() {
		t.Errorf("%s, want %s", got, s.tokenFP())
	}
}
