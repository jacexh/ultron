package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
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
}

func newWorker(mix *Mix) *worker {
	return &worker{mix: mix, seq: mix.sequence(), stats: newShardedStats()}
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

	var recvErr error
	msgs := receive(ctx, c, &recvErr)
	ticker := time.NewTicker(first.welcome.reportInterval)
	defer ticker.Stop()

	vus := newVUPool(ctx, w)
	defer vus.abort()
	sched := &closedScheduler{w: w, vus: vus}
	defer sched.stopTimer()

	var seq uint64
	report := func() error {
		// Which segments are finished must be decided before draining, so
		// the drain holds their last Results.
		finished := sched.takeFinished()
		seq++
		return c.Send(ctx, workerMessage{stats: &statsReport{seq: seq, stats: w.stats.drain(), finished: finished}})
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
		s.w.current.Store(&segment{key: segmentKey{stage: sh.stage, phase: phase}, thinkTime: sh.thinkTime})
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
			p.vus = append(p.vus, &virtualUser{
				index:  i,
				cursor: newMixCursor(p.w.seq, i),
				shard:  p.w.stats.shard(i),
				wake:   make(chan struct{}, 1),
			})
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

// virtualUser executes Attacks one after another and records their Results
// into its shard. Its goroutine runs while it is active, plus the time it
// takes to finish the Attack in progress when it is deactivated.
type virtualUser struct {
	index  int
	cursor *mixCursor
	shard  *statsShard
	wake   chan struct{} // interrupts the Think Time when deactivated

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
	ctx := context.WithValue(p.ctx, vuIndexKey{}, vu.index)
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
		e := vu.cursor.next()
		start := time.Now()
		err := e.attacker.Fire(ctx)
		elapsed := time.Since(start)
		if ctx.Err() != nil {
			// The Run was aborted; a cancelled Attack is not counted.
			vu.shard.abandon(seg.key)
			vu.exit()
			return
		}
		vu.shard.finish(statKey{segment: seg.key, attacker: e.name}, elapsed, err != nil)

		// Think Time separates two Attacks, so it follows the Stage that
		// runs now, and it is cut short when the Virtual User is no longer
		// wanted.
		if next := w.current.Load(); next != nil && next.thinkTime > 0 && !vu.think(ctx, next.thinkTime) {
			vu.exit()
			return
		}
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
