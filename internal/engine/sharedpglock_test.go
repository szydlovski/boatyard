package engine

import (
	"testing"
	"time"
)

// The panel reading the server's size doesn't make an upgrade fail; a backup
// that goes on does.
func TestLockSharedPG(t *testing.T) {
	old := sharedPGPatience
	defer func() { sharedPGPatience = old }()

	sharedPGPatience = 10 * time.Second
	sharedPGUse.RLock()
	time.AfterFunc(200*time.Millisecond, sharedPGUse.RUnlock)
	if !lockSharedPG(t.Context()) {
		t.Fatal("gave up on a short read")
	}
	sharedPGUse.Unlock()

	sharedPGPatience = 100 * time.Millisecond
	sharedPGUse.RLock()
	defer sharedPGUse.RUnlock()
	if lockSharedPG(t.Context()) {
		sharedPGUse.Unlock()
		t.Fatal("took the lock from under a backup")
	}
}
