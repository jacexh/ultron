package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// worker runs Virtual Users for the Controller it is connected to and
// reports their statistics once per report period.
type worker struct {
	mix   *Mix
	seq   []*mixEntry
	stats *shardedStats
	// current is the segment Closed Model Virtual Users start their Attacks
	// in; nil when no Closed Model Stage runs.
	current atomic.Pointer[segment]

	// beforeDispatch, if set, is called each time the Open Model scheduler
	// wakes up, before it looks at the clock. Tests use it to stall the
	// Worker.
	beforeDispatch func()

	// The fields below are used by the Worker's loop goroutine only.

	// closing holds the segments no new Attack can start in but that have
	// not been reported finished yet, with the timers that cancel their
	// remaining Attacks.
	closing map[segmentKey]*time.Timer
	// expired receives the closing segments whose finalization wait ran
	// out; loopDone is closed when the loop returns.
	expired         chan segmentKey
	loopDone        chan struct{}
	finalizeTimeout time.Duration
	// open counts the Open Model Attacks planned and Dropped since the last
	// report.
	open map[segmentKey]*openCounts
}

func newWorker(mix *Mix) *worker {
	return &worker{mix: mix, seq: mix.sequence(), stats: newShardedStats()}
}

// scheduler drives the Virtual Users of a Worker along the curve of its
// current Stage share. There is one per Load Model.
type scheduler interface {
	// start switches to a new Stage share of the scheduler's Load Model,
	// closing the segments of the previous one.
	start(share *stageShare)
	// advance is called when the timer fires.
	advance()
	// end stops scheduling and closes the segments of the current Stage.
	// The Virtual Users finish the Attack they are in, then go idle.
	end()
	timer() <-chan time.Time
}

// run serves one connection to a Controller until the Controller closes it
// or ctx ends.
func (w *worker) run(ctx context.Context, c workerConn) error {
	defer c.Close()

	reg := &registration{}
	for _, e := range w.mix.entries {
		reg.attackers = append(reg.attackers, attackerWeight{name: e.name, weight: e.weight})
	}
	if err := c.Send(ctx, workerMessage{register: reg}); err != nil {
		return err
	}
	first, err := c.Recv(ctx)
	if err != nil {
		return err
	}
	if first.welcome == nil {
		return errors.New("ultron: the Controller did not welcome the Worker")
	}
	params := first.welcome

	var recvErr error
	msgs := receive(ctx, c, &recvErr)
	ticker := time.NewTicker(params.reportInterval)
	defer ticker.Stop()

	w.closing = map[segmentKey]*time.Timer{}
	w.expired = make(chan segmentKey)
	w.loopDone = make(chan struct{})
	w.finalizeTimeout = params.finalizeTimeout
	w.open = map[segmentKey]*openCounts{}
	defer func() {
		close(w.loopDone)
		for _, t := range w.closing {
			t.Stop()
		}
	}()

	vus := newVUPool(ctx, w)
	defer vus.abort(params.abortTimeout)
	var sched scheduler
	defer func() {
		if sched != nil {
			sched.end()
		}
	}()
	timer := func() <-chan time.Time {
		if sched == nil {
			return nil
		}
		return sched.timer()
	}

	var seq uint64
	var warnings []string
	aborting := false // the Attacks are being cancelled: nothing is finished yet
	report := func() error {
		// Which segments are finished must be decided before draining, so
		// the drain holds their last Results.
		var finished []segmentKey
		if !aborting {
			finished = w.takeFinished()
		}
		seq++
		stats, lag := w.stats.drain()
		r := &statsReport{seq: seq, stats: stats, finished: finished, open: w.open, startLag: lag, warnings: warnings}
		w.open, warnings = map[segmentKey]*openCounts{}, nil
		return c.Send(ctx, workerMessage{stats: r})
	}

	var stopped <-chan struct{} // closed once the Virtual Users stopped
	var aborted <-chan int      // receives how many Attacks did not return
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)

		case <-ticker.C:
			if err := report(); err != nil {
				return err
			}

		case <-stopped:
			// Report the end of the Run without waiting for the next period.
			stopped = nil
			if err := report(); err != nil {
				return err
			}

		case hung := <-aborted:
			aborted, aborting = nil, false
			if hung > 0 {
				warnings = append(warnings, fmt.Sprintf("%d Attacks did not return within %v after the Run was aborted", hung, params.abortTimeout))
			}
			if err := report(); err != nil {
				return err
			}

		case k := <-w.expired:
			if _, ok := w.closing[k]; ok {
				vus.cancelAttacks(func(s segmentKey) bool { return s == k })
				if err := report(); err != nil {
					return err
				}
			}

		case <-timer():
			sched.advance()

		case m, ok := <-msgs:
			if !ok {
				if errors.Is(recvErr, io.EOF) {
					return nil
				}
				return recvErr
			}
			switch {
			case m.share != nil:
				switch s := sched.(type) {
				case *closedScheduler:
					if !m.share.open {
						s.start(m.share)
						continue
					}
				case *openScheduler:
					if m.share.open {
						s.start(m.share)
						continue
					}
				}
				// A new Load Model: the previous scheduler's Virtual Users
				// finish their Attack and go idle, the new one starts from
				// scratch.
				if sched != nil {
					sched.end()
				}
				if m.share.open {
					sched = &openScheduler{w: w, vus: vus, cursor: newMixCursor(w.seq, 0), tolerance: params.lateTolerance}
				} else {
					sched = &closedScheduler{w: w, vus: vus}
				}
				sched.start(m.share)
			case m.stop != nil:
				if sched != nil {
					sched.end()
					sched = nil
				}
				if m.stop.abort {
					aborting = true
					aborted = vus.abortAsync(params.abortTimeout)
				} else {
					stopped = vus.stop()
				}
			default:
				return fmt.Errorf("ultron: unexpected message from the Controller: %+v", m)
			}
		}
	}
}

// close marks segments as closed: no new Attack starts in them. Once their
// Attacks in progress complete they are reported finished; those still in
// progress after the finalization wait are cancelled. The caller makes sure
// no new Attack can start in them before the next report.
func (w *worker) close(keys ...segmentKey) {
	for _, k := range keys {
		if _, ok := w.closing[k]; ok {
			continue
		}
		w.closing[k] = time.AfterFunc(w.finalizeTimeout, func() {
			select {
			case w.expired <- k:
			case <-w.loopDone:
			}
		})
	}
}

// takeFinished removes and returns the closed segments that have no Attack in
// progress.
func (w *worker) takeFinished() []segmentKey {
	var finished []segmentKey
	for k, t := range w.closing {
		if w.stats.idle(k) {
			t.Stop()
			delete(w.closing, k)
			finished = append(finished, k)
		}
	}
	slices.SortFunc(finished, func(a, b segmentKey) int {
		if a.stage != b.stage {
			return a.stage - b.stage
		}
		return int(a.phase - b.phase)
	})
	return finished
}

// closedScheduler drives the Virtual Users of a Worker along the Closed Model
// curve of its current Stage share: it adds or removes them one at a time
// during the Ramp and moves new Attacks from the Ramp segment to the Steady
// one when the Ramp ends. It is used by the Worker's loop goroutine only.
type closedScheduler struct {
	w     *worker
	vus   *vuPool
	share *stageShare
	began time.Time // when the Stage started, on this Worker's clock
	ramp  *time.Timer
}

func (s *closedScheduler) start(share *stageShare) {
	s.closeStage()
	s.share = share
	s.began = time.Now().Add(-share.elapsed)
	s.advance()
}

func (s *closedScheduler) end() {
	s.closeStage()
	s.share = nil
	s.w.current.Store(nil)
	s.vus.scale(0)
}

// advance brings the level and the segment to where the share's curve is now
// and arms the timer for the next change.
func (s *closedScheduler) advance() {
	s.stopTimer()
	sh := s.share
	t := time.Since(s.began)
	phase := PhaseSteady
	if t < sh.ramp {
		phase = PhaseRamp
	}
	if cur := s.w.current.Load(); cur == nil || cur.key.stage != sh.stage || cur.key.phase != phase {
		s.w.current.Store(&segment{key: segmentKey{stage: sh.stage, phase: phase}, thinkTime: sh.thinkTime})
		if phase == PhaseSteady && sh.ramp > 0 {
			s.w.close(segmentKey{stage: sh.stage, phase: PhaseRamp})
		}
	}
	s.vus.scale(closedLevel(sh.from, sh.to, sh.ramp, t))
	if t < sh.ramp {
		s.ramp = time.NewTimer(nextLevelChange(sh.from, sh.to, sh.ramp, t) - t)
	}
}

// closeStage closes every segment of the current Stage. The caller replaces
// the current segment before the next report, which is when closed segments
// are checked for Attacks in progress.
func (s *closedScheduler) closeStage() {
	s.stopTimer()
	if s.share != nil {
		s.w.close(s.share.segments()...)
	}
}

func (s *closedScheduler) timer() <-chan time.Time {
	if s.ramp == nil {
		return nil
	}
	return s.ramp.C
}

func (s *closedScheduler) stopTimer() {
	if s.ramp != nil {
		s.ramp.Stop()
		s.ramp = nil
	}
}

// openScheduler starts the Attacks of an Open Model Stage share on an
// absolute schedule: Attack n is planned at the moment the share's rate curve
// has accumulated n Attacks, whenever the previous ones actually started. It
// hands each to an idle Virtual User, or Drops it. It is used by the Worker's
// loop goroutine only.
type openScheduler struct {
	w         *worker
	vus       *vuPool
	cursor    *mixCursor // picks the Attacker of each Attack started
	tolerance time.Duration

	share      *stageShare
	began      time.Time // when the Stage started, on this Worker's clock
	next       int64     // the next Attack to plan
	rampClosed bool
	t          *time.Timer
}

func (s *openScheduler) start(share *stageShare) {
	s.closeStage()
	s.share = share
	s.began = time.Now().Add(-share.elapsed)
	// Attacks planned before the Worker got the share are not its own.
	planned := openPlanned(share.fromRate, share.toRate, share.ramp, share.elapsed)
	s.next = int64(math.Ceil(planned - 1e-9))
	s.rampClosed = share.ramp == 0
	s.advance()
}

func (s *openScheduler) end() {
	s.closeStage()
	s.share = nil
}

func (s *openScheduler) closeStage() {
	s.stopTimer()
	if s.share != nil {
		s.w.close(s.share.segments()...)
	}
}

// advance starts or Drops every Attack planned until now, then arms the
// timer for the next one.
func (s *openScheduler) advance() {
	s.stopTimer()
	if s.w.beforeDispatch != nil {
		s.w.beforeDispatch()
	}
	sh := s.share
	now := time.Since(s.began)
	for {
		at, ok := openTime(sh.fromRate, sh.toRate, sh.ramp, s.next)
		if !ok || at > now {
			break
		}
		phase := PhaseSteady
		if at < sh.ramp {
			phase = PhaseRamp
		}
		key := segmentKey{stage: sh.stage, phase: phase}
		counts := s.w.open[key]
		if counts == nil {
			counts = &openCounts{}
			s.w.open[key] = counts
		}
		counts.planned++
		switch {
		case now-at > s.tolerance:
			counts.late++
		case !s.vus.dispatch(openJob{seg: key, entry: s.cursor.peek(), planned: s.began.Add(at)}, sh.maxVUs):
			counts.noVirtualUser++
		default:
			s.cursor.next()
		}
		s.next++
	}
	if !s.rampClosed && now >= sh.ramp {
		s.rampClosed = true
		s.w.close(segmentKey{stage: sh.stage, phase: PhaseRamp})
	}

	wake, ok := openTime(sh.fromRate, sh.toRate, sh.ramp, s.next)
	if !s.rampClosed && (!ok || sh.ramp < wake) {
		wake, ok = sh.ramp, true
	}
	if ok {
		s.t = time.NewTimer(wake - now)
	}
}

func (s *openScheduler) timer() <-chan time.Time {
	if s.t == nil {
		return nil
	}
	return s.t.C
}

func (s *openScheduler) stopTimer() {
	if s.t != nil {
		s.t.Stop()
		s.t = nil
	}
}

// openJob is one Open Model Attack handed to a Virtual User.
type openJob struct {
	seg     segmentKey
	entry   *mixEntry
	planned time.Time
}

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
		pool:   p,
		index:  i,
		cursor: newMixCursor(p.w.seq, i),
		shard:  p.w.stats.shard(i),
		wake:   make(chan struct{}, 1),
		jobs:   make(chan vuJob, 1),
	}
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
	vu.attack = statKey{segment: j.seg, attacker: j.entry.name}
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
		if vu.attacking && !vu.cancelled && match(vu.attack.segment) {
			vu.cancelled = true
			vu.shard.cancel(vu.attack)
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
	pool   *vuPool
	index  int
	cursor *mixCursor
	shard  *statsShard
	wake   chan struct{} // interrupts the Think Time when deactivated
	jobs   chan vuJob    // holds at most one job: it is only given when idle
	listed bool          // in pool.closed; used by the loop goroutine only

	mu        sync.Mutex
	role      vuRole
	active    bool // serving the Closed Model, and still wanted by it
	attacking bool // an Attack under attack is in progress
	attack    statKey
	cancelled bool // the Attack in progress was cancelled
	done      bool // the goroutine returned
	ctx       context.Context
	cancel    context.CancelFunc
}

// newContext returns the context of the Virtual User's next Attacks.
func (vu *virtualUser) newContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.WithValue(vu.pool.ctx, vuIndexKey{}, vu.index))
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
func (vu *virtualUser) beginClosed(current *atomic.Pointer[segment]) (*mixEntry, statKey, context.Context, bool) {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	if !vu.active {
		vu.role = vuIdle
		return nil, statKey{}, nil, false
	}
	seg := vu.shard.begin(current)
	if seg == nil {
		vu.role, vu.active = vuIdle, false
		return nil, statKey{}, nil, false
	}
	e := vu.cursor.next()
	vu.attack = statKey{segment: seg.key, attacker: e.name}
	vu.attacking = true
	return e, vu.attack, vu.ctx, true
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
		e, k, ctx, ok := vu.beginClosed(&w.current)
		if !ok {
			return
		}
		start := time.Now()
		err := e.attacker.Fire(ctx)
		elapsed := time.Since(start)
		if !vu.endAttack() {
			vu.shard.finish(k, elapsed, err != nil)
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
	start := time.Now()
	err := j.entry.attacker.Fire(ctx)
	end := time.Now()
	if !vu.endAttack() {
		vu.shard.finishOpen(statKey{segment: j.seg, attacker: j.entry.name}, end.Sub(start), end.Sub(j.planned), start.Sub(j.planned), err != nil)
	}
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

// vuIndexKey is the context key of the index of the Virtual User running an
// Attack.
type vuIndexKey struct{}

// virtualUserIndex returns the index of the Virtual User whose Attack ctx
// belongs to.
func virtualUserIndex(ctx context.Context) (int, bool) {
	i, ok := ctx.Value(vuIndexKey{}).(int)
	return i, ok
}
