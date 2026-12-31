package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestARestoreEndsBeforeTheDiskIsFull(t *testing.T) {
	was := roomEvery
	roomEvery = time.Millisecond
	defer func() { roomEvery = was }()
	var free atomic.Int64
	free.Store(1000)
	ctx, done := untilFull(context.Background(), 100, func(context.Context) (int64, bool) { return free.Load(), true },
		func(int64) error { return ErrDrillDisk })
	defer done()
	select {
	case <-ctx.Done():
		t.Fatal("ended with room left")
	case <-time.After(20 * time.Millisecond):
	}
	free.Store(99)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("it went on")
	}
	if !errors.Is(ownCause(ctx), ErrDrillDisk) {
		t.Errorf("cause %v", ownCause(ctx))
	}

	// Ended from outside, or done: that isn't Boatyard's doing.
	ctx, done = untilFull(context.Background(), 100, func(context.Context) (int64, bool) { return 0, false }, nil)
	done()
	if ownCause(ctx) != nil {
		t.Error("a finished restore has a cause")
	}
}

func TestDrillRoom(t *testing.T) {
	const gb = 1 << 30
	for _, c := range []struct {
		size int64
		db   bool
		fits bool
	}{{1 * gb, true, true}, {5 * gb, true, true}, {6 * gb, true, false}, {5 * gb, false, true}, {6 * gb, false, false}} {
		if err := drillFits(8*gb, c.size, c.db); (err == nil) != c.fits || err != nil && !errors.Is(err, ErrDrillDisk) {
			t.Errorf("%d GB, database %v: %v", c.size/gb, c.db, err)
		}
	}
}
