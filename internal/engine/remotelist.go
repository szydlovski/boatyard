package engine

import (
	"context"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"

	"boatyard/internal/usage"
)

// The state of services on other servers is part of every project page, so
// asking for it must never hold one up. Each server's containers are read
// in the background, a request waits a moment for the answer, and past
// that it gets the last one (if recent) or "unreachable".

const (
	// listWait is how long a request waits for a server's containers.
	listWait = 700 * time.Millisecond
	// listTimeout ends a read nobody waits for any more.
	listTimeout = 10 * time.Second
	// listKeep is how old an answer may be and still stand in for one
	// that is late.
	listKeep = 30 * time.Second
)

// remoteList is the last answer of one server, and the read under way.
type remoteList struct {
	mu      sync.Mutex
	items   []container.Summary
	ended   map[string]bool // see finishedOnes
	at      time.Time       // of items
	done    chan struct{}
	started time.Time
	err     error // of the last read that ended
}

// remoteContainers lists a server's Boatyard containers without waiting
// longer than listWait. ok is false when the server doesn't answer.
func (e *Engine) remoteContainers(ctx context.Context, serverID string) (items []container.Summary, ended map[string]bool, ok bool) {
	e.mu.Lock()
	l := e.lists[serverID]
	if l == nil {
		l = &remoteList{}
		e.lists[serverID] = l
	}
	e.mu.Unlock()
	v, err := e.on(ctx, serverID)
	if err != nil {
		return nil, nil, false // known to be out of reach
	}
	l.mu.Lock()
	if l.done == nil {
		l.done, l.started = make(chan struct{}), time.Now()
		go l.read(v)
	}
	done := l.done
	// A read that is already late is not waited for again.
	wait := time.NewTimer(time.Until(l.started.Add(listWait)))
	l.mu.Unlock()
	defer wait.Stop()
	select {
	case <-done:
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.items, l.ended, l.err == nil
	case <-wait.C:
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.items, l.ended, time.Since(l.at) < listKeep
}

func (l *remoteList) read(v *Engine) {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	items, err := usage.List(ctx, v.docker)
	var ended map[string]bool
	if err == nil {
		ended = finishedOnes(ctx, v.docker, items)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err = err; err == nil {
		l.items, l.ended, l.at = items, ended, time.Now()
	}
	close(l.done)
	l.done = nil
}
