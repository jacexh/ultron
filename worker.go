package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"runtime/debug"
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
	// current is the segment new Attacks start in; nil when no Stage runs.
	current atomic.Pointer[segment]

	// Set from the Controller's welcome, before any Virtual User runs.
	index          int
	limits         *limits
	cleanupTimeout time.Duration

	panics panicLog

	mu       sync.Mutex
	warnings []string // to send with the next report
}

func newWorker(mix *Mix) *worker {
	return &worker{mix: mix, seq: mix.sequence(), stats: newShardedStats()}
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
	wel := first.welcome
	w.index = wel.index
	w.limits = newLimits(wel.stepLimit, wel.categoryLimit, wel.metricLimit, w.warn)
	w.cleanupTimeout = wel.cleanupTimeout

	var recvErr error
	msgs := receive(ctx, c, &recvErr)
	ticker := time.NewTicker(first.welcome.reportInterval)
	defer ticker.Stop()

	vus := newVUPool(ctx, w)
	// However the Worker ends, its Virtual Users are discarded.
	defer vus.discard(w.cleanupTimeout)
	sched := &closedScheduler{w: w, vus: vus}
	defer sched.stopTimer()

	var seq uint64
	report := func() error {
		// Which segments are finished must be decided before draining, so
		// the drain holds their last Results.
		finished := sched.takeFinished()
		seq++
		return c.Send(ctx, workerMessage{stats: &statsReport{seq: seq, stats: w.stats.drain(), finished: finished, warnings: w.takeWarnings()}})
	}

	var stopped <-chan struct{} // closed once the Virtual Users stopped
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

		case <-sched.timer():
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
				sched.start(m.share)
			case m.stop != nil:
				sched.stop()
				stopped = vus.stop()
			default:
				return fmt.Errorf("ultron: unexpected message from the Controller: %+v", m)
			}
		}
	}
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
	// closing holds the segments no new Attack can start in but that have
	// not been reported finished yet.
	closing []segmentKey
}

// start switches to a new Stage share.
func (s *closedScheduler) start(share *stageShare) {
	s.closeStage()
	s.share = share
	s.began = time.Now().Add(-share.elapsed)
	s.advance()
}

// stop ends the current Stage without starting another.
func (s *closedScheduler) stop() {
	s.closeStage()
	s.share = nil
	s.w.current.Store(nil)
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
			s.closing = append(s.closing, segmentKey{stage: sh.stage, phase: PhaseRamp})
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
	if s.share == nil {
		return
	}
	for _, k := range s.share.segments() {
		if !slices.Contains(s.closing, k) {
			s.closing = append(s.closing, k)
		}
	}
}

// takeFinished removes and returns the closed segments that have no Attack in
// progress.
func (s *closedScheduler) takeFinished() []segmentKey {
	var finished []segmentKey
	s.closing = slices.DeleteFunc(s.closing, func(k segmentKey) bool {
		if s.w.stats.idle(k) {
			finished = append(finished, k)
			return true
		}
		return false
	})
	return finished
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

// vuPool holds the Virtual Users of a Worker for the whole Run. Virtual Users
// 0..active-1 are active; when fewer are needed, the ones with the highest
// index finish their current Attack and go idle, and they are the first to be
// reused when more are needed again.
type vuPool struct {
	w       *worker
	ctx     context.Context
	cancel  context.CancelFunc
	vus     []*virtualUser
	active  int
	running sync.WaitGroup
}

func newVUPool(ctx context.Context, w *worker) *vuPool {
	ctx, cancel := context.WithCancel(ctx)
	return &vuPool{w: w, ctx: ctx, cancel: cancel}
}

// scale makes n Virtual Users active.
func (p *vuPool) scale(n int) {
	for ; p.active < n; p.active++ {
		if p.active == len(p.vus) {
			i := len(p.vus)
			vu := &virtualUser{
				index:       i,
				workerIndex: p.w.index,
				cursor:      newMixCursor(p.w.seq, i),
				shard:       p.w.stats.shard(i),
				wake:        make(chan struct{}, 1),
			}
			vu.scope.limits = p.w.limits
			p.vus = append(p.vus, vu)
		}
		p.vus[p.active].activate(p)
	}
	for p.active > n {
		p.active--
		p.vus[p.active].deactivate()
	}
}

// stop lets every Virtual User finish its current Attack and stop. The
// returned channel is closed once all of them have stopped. The pool cannot
// be scaled afterwards.
func (p *vuPool) stop() <-chan struct{} {
	p.scale(0)
	done := make(chan struct{})
	go func() {
		p.running.Wait()
		close(done)
	}()
	return done
}

// abort cancels the Attacks in progress and waits for every Virtual User to
// return.
func (p *vuPool) abort() {
	p.cancel()
	p.running.Wait()
}

// discard aborts the Virtual Users and closes their states (see State),
// waiting for all Close calls together at most timeout. It is called when
// the Run ends, when the Worker loses the Controller and when the Worker
// shuts down. Nothing recorded while closing is counted: no Attack is open.
func (p *vuPool) discard(timeout time.Duration) {
	p.abort()
	var closing sync.WaitGroup
	for _, vu := range p.vus {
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

// virtualUser executes Attacks one after another and records their Results
// into its shard. Its goroutine runs while it is active, plus the time it
// takes to finish the Attack in progress when it is deactivated.
type virtualUser struct {
	index       int
	workerIndex int
	cursor      *mixCursor
	shard       *statsShard
	wake        chan struct{} // interrupts the Think Time when deactivated
	scope       attackScope

	stateMu sync.Mutex
	states  map[reflect.Type]any // see State

	mu      sync.Mutex
	active  bool // wanted by the pool
	running bool // its goroutine is alive
}

func (vu *virtualUser) activate(p *vuPool) {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	vu.active = true
	if vu.running {
		return // still finishing its last Attack: it just carries on
	}
	vu.running = true
	ctx := context.WithValue(p.ctx, vuKey{}, vu)
	p.running.Go(func() { vu.run(ctx, p.w) })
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

// proceed reports whether the Virtual User should go on; if not, it marks
// the goroutine as gone.
func (vu *virtualUser) proceed() bool {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	if !vu.active {
		vu.running = false
	}
	return vu.active
}

func (vu *virtualUser) wanted() bool {
	vu.mu.Lock()
	defer vu.mu.Unlock()
	return vu.active
}

func (vu *virtualUser) exit() {
	vu.mu.Lock()
	vu.running = false
	vu.mu.Unlock()
}

func (vu *virtualUser) run(ctx context.Context, w *worker) {
	for vu.proceed() {
		seg := vu.shard.begin(&w.current)
		if seg == nil {
			vu.exit() // no Stage runs: the Run is ending
			return
		}
		vu.attack(ctx, w, seg, vu.cursor.next())
		if ctx.Err() != nil {
			// The Run was aborted; a cancelled Attack is not counted.
			vu.shard.abandon(seg.key)
			vu.exit()
			return
		}
		vu.shard.finish(seg.key, &vu.scope)

		// Think Time separates two Attacks, so it follows the Stage that
		// runs now, and it is cut short when the Virtual User is no longer
		// wanted.
		if next := w.current.Load(); next != nil && next.thinkTime > 0 && !vu.think(ctx, next.thinkTime) {
			vu.exit()
			return
		}
	}
}

// attack runs one Attack of e and leaves its outcome in the Virtual User's
// scope.
func (vu *virtualUser) attack(ctx context.Context, w *worker, seg *segment, e *mixEntry) {
	sc := &vu.scope
	sc.begin(e.name)
	actx := ctx
	if seg.attackTimeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, seg.attackTimeout)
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
