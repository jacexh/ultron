package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"reflect"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// worker serves one connection to a Controller: it runs Virtual Users for
// the Runs the Controller hands it and reports their statistics once per
// report period. A Worker that reconnects is a new worker.
type worker struct {
	mix   *Mix
	seq   []*mixEntry
	stats *shardedStats
	// current is the segment Closed Model Virtual Users start their Attacks
	// in; nil when no Closed Model Stage runs.
	current atomic.Pointer[segment]

	// name is the display name the Worker registers with.
	name string
	// protocolVersion is the version the Worker registers with; tests
	// change it.
	protocolVersion int

	// Set from the Controller's welcome, before any Virtual User runs.
	index          int
	limits         *limits
	cleanupTimeout time.Duration

	panics panicLog

	mu       sync.Mutex
	warnings []string // to send with the next report

	// beforeDispatch, if set, is called each time the Open Model scheduler
	// wakes up, before it looks at the clock. Tests use it to stall the
	// Worker.
	beforeDispatch func()

	// The fields below are used by the Worker's loop goroutine only, and
	// belong to the Run in progress.

	// closing holds the segments no new Attack can start in but that have
	// not been reported finished yet, with the timers that cancel their
	// remaining Attacks.
	closing map[segmentKey]*time.Timer
	// expired receives the closing segments whose finalization wait ran
	// out; runDone is closed when the Run ends on the Worker.
	expired         chan segmentKey
	runDone         chan struct{}
	finalizeTimeout time.Duration
	// open counts the Open Model Attacks planned and Dropped since the last
	// report.
	open map[segmentKey]*openCounts
}

func newWorker(mix *Mix) *worker {
	return &worker{mix: mix, seq: mix.sequence(), stats: newShardedStats(), protocolVersion: protocolVersion}
}

// warn queues a warning for the Controller.
func (w *worker) warn(msg string) {
	w.mu.Lock()
	w.warnings = append(w.warnings, msg)
	w.mu.Unlock()
}

func (w *worker) takeWarnings() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.warnings
	w.warnings = nil
	return out
}

// scheduler drives the Virtual Users of a Worker along the curve of its
// current Stage share. There is one per Load Model.
type scheduler interface {
	// start switches to a new Stage share of the scheduler's Load Model.
	// A share of another Stage closes the segments of the previous one; a
	// share of the same Stage (a Rebalance) only moves to the new curve.
	start(share *stageShare)
	// advance is called when the timer fires.
	advance()
	// end stops scheduling and closes the segments of the current Stage.
	// The Virtual Users finish the Attack they are in, then go idle.
	end()
	timer() <-chan time.Time
}

// errControllerLost means a Worker heard nothing from its Controller for
// the loss timeout, or the connection broke.
var errControllerLost = errors.New("ultron: lost contact with the Controller")

// RejectedError is returned by RunWorker when the Controller refuses the
// Worker, for example because its Mix differs from the Run's.
type RejectedError struct {
	// Reason is the Controller's explanation.
	Reason string
}

func (e *RejectedError) Error() string {
	return "ultron: the Controller rejected the Worker: " + e.Reason
}

// handshakeTimeout bounds the wait for the Controller's answer to a
// registration.
const handshakeTimeout = defaultLossTimeout

func (w *worker) registration() *registration {
	reg := &registration{protocolVersion: w.protocolVersion, version: moduleVersion(), fingerprint: w.mix.fingerprint(), name: w.name}
	for _, e := range w.mix.entries {
		reg.attackers = append(reg.attackers, attackerWeight{name: e.name, weight: e.weight})
	}
	return reg
}

// run serves one connection to a Controller until the connection breaks, the
// Controller goes silent for its loss timeout, or ctx ends; the Run in
// progress is then dropped and its Virtual Users discarded. welcomed is
// called once the Controller accepted the Worker. When oneShot, run returns
// with ended set as soon as the Controller says a Run is over.
func (w *worker) run(ctx context.Context, c workerConn, oneShot bool, welcomed func()) (ended bool, err error) {
	defer c.Close()

	if err := c.Send(ctx, workerMessage{register: w.registration()}); err != nil {
		return false, err
	}
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	first, err := c.Recv(hctx)
	cancel()
	switch {
	case err != nil:
		return false, err
	case first.reject != nil:
		return false, &RejectedError{Reason: first.reject.reason}
	case first.welcome == nil:
		return false, errors.New("ultron: the Controller did not welcome the Worker")
	}
	welcomed()
	params := first.welcome
	w.index = params.index
	w.limits = newLimits(params.stepLimit, params.categoryLimit, params.metricLimit, w.warn)
	w.cleanupTimeout = params.cleanupTimeout
	w.finalizeTimeout = params.finalizeTimeout

	var recvErr error
	msgs := receive(ctx, c, &recvErr)
	ticker := time.NewTicker(params.reportInterval)
	defer ticker.Stop()
	loss := time.NewTimer(params.lossTimeout)
	defer loss.Stop()
	// Messages leave through their own goroutine: a send blocked by a
	// stalled network must not keep the loop from noticing the loss.
	outbox, sendFailed := sendAll(ctx, c)
	defer close(outbox)
	send := func(m workerMessage) error {
		select {
		case outbox <- m:
			return nil
		case err := <-sendFailed:
			return err
		case <-loss.C:
			return errControllerLost
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}

	// The Run in progress, if inRun.
	var (
		inRun    bool
		runID    uint64
		vus      *vuPool
		sched    scheduler
		stopped  <-chan struct{} // closed once the Virtual Users stopped
		aborted  <-chan int      // receives how many Attacks did not return
		aborting bool            // the Attacks are being cancelled: nothing is finished yet
	)
	startRun := func(id uint64) {
		inRun, runID = true, id
		w.closing = map[segmentKey]*time.Timer{}
		w.expired = make(chan segmentKey)
		w.runDone = make(chan struct{})
		w.open = map[segmentKey]*openCounts{}
		vus = newVUPool(ctx, w)
	}
	// endRun stops the Run in progress and discards its Virtual Users.
	endRun := func() {
		if !inRun {
			return
		}
		if sched != nil {
			sched.end()
			sched = nil
		}
		vus.discard(params.abortTimeout, w.cleanupTimeout)
		close(w.runDone)
		for _, t := range w.closing {
			t.Stop()
		}
		w.closing, w.expired, w.open = nil, nil, nil
		w.current.Store(nil)
		w.stats.drain() // nobody wants what is left
		w.takeWarnings()
		inRun, vus, stopped, aborted, aborting = false, nil, nil, nil, false
	}
	defer endRun()
	timer := func() <-chan time.Time {
		if sched == nil {
			return nil
		}
		return sched.timer()
	}

	var seq uint64
	lastReport := time.Now()
	report := func() error {
		// Which segments are finished must be decided before draining, so
		// the drain holds their last Results.
		var finished []segmentKey
		if !aborting {
			finished = w.takeFinished()
		}
		seq++
		now := time.Now()
		stats, lag := w.stats.drain()
		r := &statsReport{
			run: runID, seq: seq, covers: now.Sub(lastReport), stats: stats, finished: finished, open: w.open,
			startLag: lag, warnings: w.takeWarnings(), virtualUsers: vus.busy(),
		}
		lastReport = now
		w.open = map[segmentKey]*openCounts{}
		return send(workerMessage{stats: r})
	}

	for {
		select {
		case <-ctx.Done():
			return false, context.Cause(ctx)

		case <-loss.C:
			return false, errControllerLost

		case err := <-sendFailed:
			return false, err

		case <-ticker.C:
			var err error
			if inRun {
				err = report()
			} else {
				err = send(workerMessage{heartbeat: true})
			}
			if err != nil {
				return false, err
			}

		case <-stopped:
			// Report the end of the Run without waiting for the next period.
			stopped = nil
			if err := report(); err != nil {
				return false, err
			}

		case hung := <-aborted:
			aborted, aborting = nil, false
			if hung > 0 {
				w.warn(fmt.Sprintf("worker %d: %d Attacks did not return within %v after the Run was aborted", w.index, hung, params.abortTimeout))
			}
			if err := report(); err != nil {
				return false, err
			}

		case k := <-w.expired:
			if _, ok := w.closing[k]; ok {
				vus.cancelAttacks(func(s segmentKey) bool { return s == k })
				if err := report(); err != nil {
					return false, err
				}
			}

		case <-timer():
			sched.advance()

		case m, ok := <-msgs:
			if !ok {
				if errors.Is(recvErr, io.EOF) || errors.Is(recvErr, errConnClosed) {
					return false, errControllerLost
				}
				return false, recvErr
			}
			loss.Reset(params.lossTimeout)
			switch {
			case m.heartbeat:
			case m.share != nil:
				if inRun && runID != m.share.run {
					endRun()
				}
				if !inRun {
					startRun(m.share.run)
				}
				if vus.stopping() {
					continue // the Run is stopping: no new load
				}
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
				if !inRun || vus.stopping() {
					continue
				}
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
			case m.runEnd != nil:
				if inRun && runID == m.runEnd.run {
					endRun()
				}
				if oneShot {
					return true, nil
				}
			default:
				return false, fmt.Errorf("ultron: unexpected message from the Controller: %+v", m)
			}
		}
	}
}

// sendAll sends the messages queued in outbox over c, in order, until outbox
// is closed or a send fails; sendFailed then receives the error. Closing c
// ends a send that blocks.
func sendAll(ctx context.Context, c workerConn) (outbox chan<- workerMessage, sendFailed <-chan error) {
	out := make(chan workerMessage, pipeBuffer)
	failed := make(chan error, 1)
	go func() {
		for m := range out {
			if err := c.Send(ctx, m); err != nil {
				failed <- err
				return
			}
		}
	}()
	return out, failed
}

// close marks segments as closed: no new Attack starts in them. Once their
// Attacks in progress complete they are reported finished; those still in
// progress after the finalization wait are cancelled. The caller makes sure
// no new Attack can start in them before the next report.
func (w *worker) close(keys ...segmentKey) {
	expired, done := w.expired, w.runDone
	for _, k := range keys {
		if _, ok := w.closing[k]; ok {
			continue
		}
		w.closing[k] = time.AfterFunc(w.finalizeTimeout, func() {
			select {
			case expired <- k:
			case <-done:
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
	if s.share != nil && s.share.stage == share.stage {
		s.stopTimer() // a Rebalance: the segments stay open
	} else {
		s.closeStage()
	}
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
		s.w.current.Store(&segment{key: segmentKey{stage: sh.stage, phase: phase}, thinkTime: sh.thinkTime, attackTimeout: sh.attackTimeout})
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
	rebalance := s.share != nil && s.share.stage == share.stage
	if rebalance {
		s.stopTimer() // the segments stay open
	} else {
		s.closeStage()
	}
	s.share = share
	s.began = time.Now().Add(-share.elapsed)
	// Attacks planned before the Worker got the share are not its own.
	planned := openPlanned(share.fromRate, share.toRate, share.ramp, share.elapsed)
	s.next = int64(math.Ceil(planned - 1e-9))
	s.rampClosed = share.ramp == 0 || (rebalance && s.rampClosed)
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
		case !s.vus.dispatch(openJob{seg: key, entry: s.cursor.peek(), planned: s.began.Add(at), attackTimeout: sh.attackTimeout}, sh.maxVUs):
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
	seg           segmentKey
	entry         *mixEntry
	planned       time.Time
	attackTimeout time.Duration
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

// panicLogInterval is how often at most the stack of a panic is logged per
// Attacker.
const panicLogInterval = 10 * time.Second

// panicLog logs panics in Fire, at most one stack per Attacker per
// panicLogInterval.
type panicLog struct {
	mu         sync.Mutex
	last       map[string]time.Time
	suppressed map[string]int
}

func (l *panicLog) log(attacker string, r any, stack []byte) {
	l.mu.Lock()
	now := time.Now()
	if last, ok := l.last[attacker]; ok && now.Sub(last) < panicLogInterval {
		l.suppressed[attacker]++
		l.mu.Unlock()
		return
	}
	if l.last == nil {
		l.last, l.suppressed = map[string]time.Time{}, map[string]int{}
	}
	l.last[attacker] = now
	suppressed := l.suppressed[attacker]
	l.suppressed[attacker] = 0
	l.mu.Unlock()
	slog.Error("ultron: Fire panicked", "attacker", attacker, "panic", fmt.Sprint(r), "suppressed_since_last", suppressed, "stack", string(stack))
}
