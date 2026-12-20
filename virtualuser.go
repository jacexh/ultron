package ultron

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// The Virtual Users of a Worker and the pool that holds them for a Run.

// vuPool holds the Virtual Users of a Worker for the whole Run. A Virtual
// User is idle, or serves the Closed Model scheduler, or runs one Open Model
// Attack. Idle Virtual Users are reused before new ones are created, and
// they keep their state.
type vuPool struct {
	w       *worker
	ctx     context.Context // ends when the Run is aborted
	cancel  context.CancelFunc
	quit    chan struct{} // closed when the Virtual Users stop
	running sync.WaitGroup

	// all, closed and draining are used by the Worker's loop goroutine
	// only.
	all []*virtualUser
	// closed are the Virtual Users serving the Closed Model, in the order
	// they joined.
	closed []*virtualUser
	// draining are Virtual Users that left the Closed Model, possibly still
	// finishing their Attack; the last one is the first to rejoin.
	draining []*virtualUser

	openBusy atomic.Int64 // Virtual Users running an Open Model Attack

	// abortEnded is closed once the first abort stopped waiting; used by
	// the Worker's loop goroutine only.
	abortEnded chan struct{}

	mu   sync.Mutex
	idle []*virtualUser // the last one is the first to be reused
}

func newVUPool(ctx context.Context, w *worker) *vuPool {
	ctx, cancel := context.WithCancel(ctx)
	return &vuPool{w: w, ctx: ctx, cancel: cancel, quit: make(chan struct{})}
}

// busy counts the Virtual Users serving the load: those of the Closed Model
// and those running an Open Model Attack.
func (p *vuPool) busy() int {
	if p == nil {
		return 0
	}
	return len(p.closed) + int(p.openBusy.Load())
}

// stopping reports whether the pool was told to stop or abort.
func (p *vuPool) stopping() bool {
	select {
	case <-p.quit:
		return true
	default:
		return p.abortEnded != nil
	}
}

// scale makes n Virtual Users serve the Closed Model.
func (p *vuPool) scale(n int) {
	for len(p.closed) < n {
		vu := p.rejoin()
		if vu == nil {
			vu = p.take()
			vu.assign(vuJob{closed: true})
		}
		vu.listed = true
		p.closed = append(p.closed, vu)
	}
	for len(p.closed) > n {
		vu := p.closed[len(p.closed)-1]
		p.closed = p.closed[:len(p.closed)-1]
		vu.listed = false
		vu.deactivate()
		p.draining = append(p.draining, vu)
	}
}

// rejoin brings back a Virtual User that left the Closed Model but is still
// finishing its Attack, so that it just carries on.
func (p *vuPool) rejoin() *virtualUser {
	for len(p.draining) > 0 {
		vu := p.draining[len(p.draining)-1]
		p.draining = p.draining[:len(p.draining)-1]
		if !vu.listed && vu.reactivate() {
			return vu
		}
	}
	return nil
}

// take returns an idle Virtual User, creating one if none is idle.
func (p *vuPool) take() *virtualUser {
	p.mu.Lock()
	if n := len(p.idle); n > 0 {
		vu := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return vu
	}
	p.mu.Unlock()
	i := len(p.all)
	vu := &virtualUser{
		pool:        p,
		index:       i,
		workerIndex: p.w.index,
		cursor:      newMixCursor(p.w.seq, i),
		shard:       p.w.stats.shard(i),
		wake:        make(chan struct{}, 1),
		jobs:        make(chan vuJob, 1),
	}
	vu.scope.limits = p.w.limits
	vu.ctx, vu.cancel = vu.newContext()
	p.all = append(p.all, vu)
	p.running.Go(vu.serve)
	return vu
}

// release puts a Virtual User that left its scheduler back into the idle
// list.
func (p *vuPool) release(vu *virtualUser) {
	p.mu.Lock()
	p.idle = append(p.idle, vu)
	p.mu.Unlock()
}

// dispatch hands an Open Model Attack to an idle Virtual User. It returns
// false, and starts nothing, if maxBusy Virtual Users are busy with Open
// Model Attacks already.
func (p *vuPool) dispatch(j openJob, maxBusy int) bool {
	if p.openBusy.Load() >= int64(maxBusy) {
		return false
	}
	p.openBusy.Add(1)
	vu := p.take()
	vu.mu.Lock()
	vu.role = vuOpen
	vu.shard.beginIn(j.seg)
	vu.inProgress = statKey{segment: j.seg, attacker: j.entry.name}
	vu.attacking = true
	vu.mu.Unlock()
	vu.assign(vuJob{open: &j})
	return true
}

// cancelAttacks cancels the Attacks in progress whose segment matches. They
// count as cancelled, and their segments no longer wait for them.
func (p *vuPool) cancelAttacks(match func(segmentKey) bool) {
	for _, vu := range p.all {
		vu.mu.Lock()
		if vu.attacking && !vu.cancelled && match(vu.inProgress.segment) {
			vu.cancelled = true
			vu.shard.cancel(vu.inProgress)
			vu.cancel()
		}
		vu.mu.Unlock()
	}
}

// stop lets every Virtual User finish its current Attack and stop. The
// returned channel is closed once all of them have stopped. The pool cannot
// be used afterwards.
func (p *vuPool) stop() <-chan struct{} {
	p.scale(0)
	close(p.quit)
	done := make(chan struct{})
	go func() {
		p.running.Wait()
		close(done)
	}()
	return done
}

// abortAsync cancels the Attacks in progress and stops every Virtual User.
// The returned channel receives how many Virtual Users had not returned
// after timeout, or 0 as soon as all of them have.
func (p *vuPool) abortAsync(timeout time.Duration) <-chan int {
	p.abortEnded = make(chan struct{})
	p.cancelAttacks(func(segmentKey) bool { return true })
	p.cancel()
	busy := slices.Clone(p.all)
	done := make(chan struct{})
	go func() {
		p.running.Wait()
		close(done)
	}()
	out := make(chan int, 1)
	go func() {
		t := time.NewTimer(timeout)
		defer t.Stop()
		defer close(p.abortEnded)
		select {
		case <-done:
			out <- 0
		case <-t.C:
			hung := 0
			for _, vu := range busy {
				if vu.alive() {
					hung++
				}
			}
			out <- hung
		}
	}()
	return out
}

// abort cancels the Attacks in progress and waits at most timeout for every
// Virtual User to return. After an earlier abort it waits no longer than
// that one did.
func (p *vuPool) abort(timeout time.Duration) {
	if p.abortEnded != nil {
		<-p.abortEnded
		return
	}
	<-p.abortAsync(timeout)
}

// discard aborts the Virtual Users (see abort) and closes their states (see State),
// waiting for all Close calls together at most timeout. It is called when
// the Run ends, when the Worker loses the Controller and when the Worker
// shuts down. Nothing recorded while closing is counted: no Attack is open.
func (p *vuPool) discard(abortTimeout, timeout time.Duration) {
	p.abort(abortTimeout)
	var closing sync.WaitGroup
	for _, vu := range p.all {
		states := vu.takeStates()
		if len(states) == 0 {
			continue
		}
		closing.Go(func() {
			for _, s := range states {
				c, ok := s.(interface{ Close() error })
				if !ok {
					continue
				}
				if err := c.Close(); err != nil {
					slog.Warn("ultron: closing the state of a Virtual User failed", "virtual_user", vu.index, "error", err)
				}
			}
		})
	}
	done := make(chan struct{})
	go func() {
		closing.Wait()
		close(done)
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		slog.Warn("ultron: gave up waiting for the states of Virtual Users to close", "timeout", timeout)
	}
}

type vuRole int

const (
	vuIdle vuRole = iota
	vuClosed
	vuOpen
)

// vuJob is work handed to an idle Virtual User: serving the Closed Model, or
// one Open Model Attack.
type vuJob struct {
	closed bool
	open   *openJob
}

// virtualUser executes Attacks one at a time and records their Results into
// its shard. Its goroutine lives as long as the pool; while idle it waits
// for a job.
type virtualUser struct {
	pool        *vuPool
	index       int
	workerIndex int
	cursor      *mixCursor
	shard       *statsShard
	wake        chan struct{} // interrupts the Think Time when deactivated
	jobs        chan vuJob    // holds at most one job: it is only given when idle
	listed      bool          // in pool.closed; used by the loop goroutine only
	scope       attackScope

	stateMu sync.Mutex
	states  map[reflect.Type]any // see State

	mu         sync.Mutex
	role       vuRole
	active     bool // serving the Closed Model, and still wanted by it
	attacking  bool // an Attack under inProgress is in progress
	inProgress statKey
	cancelled  bool // the Attack in progress was cancelled
	done       bool // the goroutine returned
	ctx        context.Context
	cancel     context.CancelFunc
}

// newContext returns the context of the Virtual User's next Attacks.
func (vu *virtualUser) newContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.WithValue(vu.pool.ctx, vuKey{}, vu))
}

func (vu *virtualUser) assign(j vuJob) {
	if j.closed {
		vu.mu.Lock()
		vu.role, vu.active = vuClosed, true
		vu.mu.Unlock()
	}
	vu.jobs <- j
}

func (vu *virtualUser) serve() {
	defer func() {
		vu.mu.Lock()
		vu.done = true
		vu.mu.Unlock()
	}()
	for {
		select {
		case j := <-vu.jobs:
			if j.closed {
				vu.runClosed()
				vu.pool.release(vu)
			} else {
				vu.runOpen(j.open)
				// Idle before it no longer counts as busy, so that the
				// scheduler finds it rather than creating another one.
				vu.pool.release(vu)
				vu.pool.openBusy.Add(-1)
			}
		case <-vu.pool.quit:
			return
		case <-vu.pool.ctx.Done():
			return
		}
	}
}

func (vu *virtualUser) alive() bool {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	return !vu.done
}

func (vu *virtualUser) deactivate() {
	vu.mu.Lock()
	vu.active = false
	vu.mu.Unlock()
	select {
	case vu.wake <- struct{}{}:
	default:
	}
}

// reactivate brings the Virtual User back to the Closed Model if it is still
// finishing its last Attack there.
func (vu *virtualUser) reactivate() bool {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	if vu.role != vuClosed {
		return false
	}
	vu.active = true
	return true
}

func (vu *virtualUser) wanted() bool {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	return vu.active
}

// leave makes the Virtual User idle.
func (vu *virtualUser) leave() {
	vu.mu.Lock()
	vu.role, vu.active = vuIdle, false
	vu.mu.Unlock()
}

// beginClosed starts an Attack in the current Closed Model segment. It
// returns false, leaving the Closed Model, when no Closed Model Stage runs
// or the Virtual User is no longer wanted.
func (vu *virtualUser) beginClosed(current *atomic.Pointer[segment]) (*mixEntry, *segment, context.Context, bool) {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	if !vu.active {
		vu.role = vuIdle
		return nil, nil, nil, false
	}
	seg := vu.shard.begin(current)
	if seg == nil {
		vu.role, vu.active = vuIdle, false
		return nil, nil, nil, false
	}
	e := vu.cursor.next()
	vu.inProgress = statKey{segment: seg.key, attacker: e.name}
	vu.attacking = true
	return e, seg, vu.ctx, true
}

// endAttack marks the end of the Attack in progress and reports whether it
// was cancelled, in which case it must not be recorded.
func (vu *virtualUser) endAttack() (cancelled bool) {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	vu.attacking = false
	if vu.cancelled {
		vu.cancelled = false
		vu.ctx, vu.cancel = vu.newContext()
		return true
	}
	return false
}

func (vu *virtualUser) runClosed() {
	w := vu.pool.w
	for {
		e, seg, ctx, ok := vu.beginClosed(&w.current)
		if !ok {
			return
		}
		vu.attack(ctx, w, seg.attackTimeout, e)
		if !vu.endAttack() {
			vu.shard.finish(seg.key, &vu.scope)
		}
		if vu.pool.ctx.Err() != nil {
			vu.leave()
			return
		}

		// Think Time separates two Attacks, so it follows the Stage that
		// runs now, and it is cut short when the Virtual User is no longer
		// wanted.
		if next := w.current.Load(); next != nil && next.thinkTime > 0 && !vu.think(vu.pool.ctx, next.thinkTime) {
			vu.leave()
			return
		}
	}
}

func (vu *virtualUser) runOpen(j *openJob) {
	defer vu.leave()
	vu.mu.Lock()
	ctx, cancelled := vu.ctx, vu.cancelled
	vu.mu.Unlock()
	if cancelled { // before it started
		vu.endAttack()
		return
	}
	lag := max(time.Since(j.planned), 0)
	vu.attack(ctx, vu.pool.w, j.attackTimeout, j.entry)
	if !vu.endAttack() {
		vu.shard.finishOpen(j.seg, &vu.scope, lag)
	}
}

// attack runs one Attack of e and leaves its outcome in the Virtual User's
// scope.
func (vu *virtualUser) attack(ctx context.Context, w *worker, timeout time.Duration, e *mixEntry) {
	sc := &vu.scope
	sc.begin(e.name)
	actx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	start := time.Now()
	panicked, err := vu.fire(actx, w, e)
	elapsed := time.Since(start)
	sc.end()

	var category string
	switch {
	case panicked:
		category = CategoryPanic
	case err != nil && errors.Is(actx.Err(), context.DeadlineExceeded):
		category = CategoryTimeout
	}
	sc.setOutcome(elapsed, err, category)
}

// fire calls Fire, turning a panic into an error.
func (vu *virtualUser) fire(ctx context.Context, w *worker, e *mixEntry) (panicked bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicked, err = true, fmt.Errorf("ultron: attacker %q panicked: %v", e.name, r)
			w.panics.log(e.name, r, debug.Stack())
		}
	}()
	return false, e.attacker.Fire(ctx)
}

func (vu *virtualUser) state(key reflect.Type) (any, bool) {
	vu.stateMu.Lock()
	defer vu.stateMu.Unlock()
	v, ok := vu.states[key]
	return v, ok
}

// setState stores v under key unless a value is already there, and returns
// the stored value.
func (vu *virtualUser) setState(key reflect.Type, v any) any {
	vu.stateMu.Lock()
	defer vu.stateMu.Unlock()
	if old, ok := vu.states[key]; ok {
		return old
	}
	if vu.states == nil {
		vu.states = map[reflect.Type]any{}
	}
	vu.states[key] = v
	return v
}

func (vu *virtualUser) takeStates() []any {
	vu.stateMu.Lock()
	defer vu.stateMu.Unlock()
	out := make([]any, 0, len(vu.states))
	for _, v := range vu.states {
		out = append(out, v)
	}
	vu.states = nil
	return out
}

// think waits d unless the Virtual User is deactivated first. It returns
// false if ctx ended.
func (vu *virtualUser) think(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			return true
		case <-vu.wake:
			if !vu.wanted() {
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
}
