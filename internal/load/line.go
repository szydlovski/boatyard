// Package load keeps heavy work (builds, restores, restore drills, moves,
// backups) from taking the server down with it, in three ways:
//
//   - Line lets heavy jobs run one at a time, and restore drills only while
//     nothing else heavy runs.
//   - Box is a control group for what builds and drills run: they get the CPU
//     nobody else wants and a share of the memory, never all of it.
//   - Protect keeps CPU and memory for what an owner needs to get in and see
//     what is going on: SSH, Docker, the proxy and Boatyard itself.
//
// Guard watches how long everything else waits for memory, and holds heavy
// jobs still while that is too long.
package load

import (
	"context"
	"sync"
	"time"
)

// Line is where heavy jobs wait for their turn.
type Line struct {
	mu      sync.Mutex
	slots   int
	running []*turn
	waiting []*turn
	quiet   []*Quiet
	held    bool
}

type turn struct {
	what string
	in   chan struct{}
}

// NewLine lets slots jobs run at once; less than one counts as one.
func NewLine(slots int) *Line { return &Line{slots: max(slots, 1)} }

type inKey struct{}

// Enter waits until what may run, or ctx ends. A job that is part of one that
// has its turn already goes on at once. busy, if set, is told what runs now
// when there is a wait. patience, if not 0, is the longest wait: then the job
// runs beside the others. The job must use the context it gets, and call
// leave when it is done.
func (l *Line) Enter(ctx context.Context, what string, patience time.Duration, busy func(running string)) (_ context.Context, leave func(), err error) {
	if l == nil || ctx.Value(inKey{}) != nil {
		return ctx, func() {}, ctx.Err()
	}
	t := &turn{what: what, in: make(chan struct{})}
	l.mu.Lock()
	l.waiting = append(l.waiting, t)
	l.next()
	now := ""
	if len(l.running) > 0 {
		now = l.running[0].what
	}
	l.mu.Unlock()
	leave = sync.OnceFunc(func() { l.leave(t) })
	select {
	case <-t.in:
		return context.WithValue(ctx, inKey{}, true), leave, nil
	default:
	}
	if busy != nil {
		busy(now)
	}
	var late <-chan time.Time
	if patience > 0 {
		tm := time.NewTimer(patience)
		defer tm.Stop()
		late = tm.C
	}
	select {
	case <-t.in:
	case <-late:
		l.mu.Lock()
		l.admit(t)
		l.mu.Unlock()
	case <-ctx.Done():
		leave()
		return ctx, func() {}, ctx.Err()
	}
	return context.WithValue(ctx, inKey{}, true), leave, nil
}

// next lets waiting jobs in while there is a place. The caller holds l.mu.
func (l *Line) next() {
	for len(l.running) < l.slots && len(l.waiting) > 0 {
		l.admit(l.waiting[0])
	}
	l.tellQuiet()
}

func (l *Line) admit(t *turn) {
	for i, w := range l.waiting {
		if w == t {
			l.waiting = append(l.waiting[:i:i], l.waiting[i+1:]...)
			l.running = append(l.running, t)
			close(t.in)
			break
		}
	}
	l.tellQuiet()
}

func (l *Line) leave(t *turn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, list := range []*[]*turn{&l.running, &l.waiting} {
		for i, x := range *list {
			if x == t {
				*list = append((*list)[:i:i], (*list)[i+1:]...)
				break
			}
		}
	}
	l.next()
}

// Running says what runs now, and Waiting what waits.
func (l *Line) Running() []string { return l.names(func() []*turn { return l.running }) }
func (l *Line) Waiting() []string { return l.names(func() []*turn { return l.waiting }) }

func (l *Line) names(of func() []*turn) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []string{}
	for _, t := range of() {
		out = append(out, t.what)
	}
	return out
}

// Busy reports whether anything heavy runs, quiet jobs included.
func (l *Line) Busy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.running)+len(l.quiet) > 0
}

// Hold makes quiet jobs stand still, or lets them go on.
func (l *Line) Hold(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = on
	l.tellQuiet()
}

// Quiet is a job nobody waits for, such as a restore drill: it stands still
// whenever another heavy job runs or the server is short of memory.
type Quiet struct {
	l *Line

	mu   sync.Mutex
	free chan struct{} // closed while the job may run
	run  bool

	act    sync.Mutex // held while pausing or resuming, which may take long
	pause  func()
	resume func()
	paused bool

	kick chan struct{}
	done chan struct{}
}

// Quiet starts one. Call Wait before each piece of work, and Done at the end.
func (l *Line) Quiet() *Quiet {
	q := &Quiet{l: l, free: make(chan struct{}), kick: make(chan struct{}, 1), done: make(chan struct{})}
	if l == nil {
		close(q.free)
		q.run = true
		return q
	}
	l.mu.Lock()
	l.quiet = append(l.quiet, q)
	l.tellQuiet()
	l.mu.Unlock()
	go q.follow()
	return q
}

// tellQuiet passes on whether quiet jobs may run. The caller holds l.mu.
func (l *Line) tellQuiet() {
	run := !l.held && len(l.running)+len(l.waiting) == 0
	for _, q := range l.quiet {
		q.set(run)
	}
}

func (q *Quiet) set(run bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if run == q.run {
		return
	}
	if q.run = run; run {
		close(q.free)
	} else {
		q.free = make(chan struct{})
	}
	select {
	case q.kick <- struct{}{}:
	default:
	}
}

// Wait returns when the job may go on, or ctx's error.
func (q *Quiet) Wait(ctx context.Context) error {
	if q == nil {
		return ctx.Err()
	}
	for {
		q.mu.Lock()
		free, run := q.free, q.run
		q.mu.Unlock()
		if run {
			return ctx.Err()
		}
		select {
		case <-free:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Attach says how to stop what the job runs in its tracks, and how to let it
// go on. The function it returns ends that: after it, neither is called again,
// and what was stopped goes on.
func (q *Quiet) Attach(pause, resume func()) (detach func()) {
	if q == nil {
		return func() {}
	}
	q.act.Lock()
	q.pause, q.resume = pause, resume
	q.act.Unlock()
	q.apply()
	return func() {
		q.act.Lock()
		defer q.act.Unlock()
		if q.paused {
			q.resume()
		}
		q.pause, q.resume, q.paused = nil, nil, false
	}
}

// Paused reports whether the job is to stand still.
func (q *Quiet) Paused() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.run
}

func (q *Quiet) apply() {
	q.act.Lock()
	defer q.act.Unlock()
	still := q.Paused()
	if q.pause == nil || q.paused == still {
		return
	}
	if q.paused = still; still {
		q.pause()
	} else {
		q.resume()
	}
}

// follow pauses and resumes in the background: Docker may take a while, and
// whoever starts a build doesn't wait for it.
func (q *Quiet) follow() {
	for {
		select {
		case <-q.kick:
			q.apply()
		case <-q.done:
			return
		}
	}
}

// Done ends the job.
func (q *Quiet) Done() {
	if q == nil || q.l == nil {
		return
	}
	q.l.mu.Lock()
	defer q.l.mu.Unlock()
	for i, x := range q.l.quiet {
		if x == q {
			q.l.quiet = append(q.l.quiet[:i:i], q.l.quiet[i+1:]...)
			close(q.done)
			return
		}
	}
}

type quietKey struct{}

// WithQuiet lets what runs under ctx find its quiet job.
func WithQuiet(ctx context.Context, q *Quiet) context.Context {
	return context.WithValue(ctx, quietKey{}, q)
}

// QuietOf is the quiet job ctx belongs to, or nil.
func QuietOf(ctx context.Context) *Quiet {
	q, _ := ctx.Value(quietKey{}).(*Quiet)
	return q
}
