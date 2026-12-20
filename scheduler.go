package ultron

import (
	"math"
	"time"
)

// The schedulers of a Worker: how its Virtual Users follow the curve of
// a Stage share under each Load Model.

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
		stopTimer(&s.ramp) // a Rebalance: the segments stay open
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
	stopTimer(&s.ramp)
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
	stopTimer(&s.ramp)
	if s.share != nil {
		s.w.close(s.share.segments()...)
	}
}

func (s *closedScheduler) timer() <-chan time.Time { return timerC(s.ramp) }

// openScheduler starts the Attacks of an Open Model Stage share on an
// absolute schedule: Attack n is planned at the moment the share's rate curve
// has accumulated n Attacks plus the share's phase, whenever the previous
// ones actually started. It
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
	wake       *time.Timer // for the next Attack planned, or the end of the Ramp
}

func (s *openScheduler) start(share *stageShare) {
	rebalance := s.share != nil && s.share.stage == share.stage
	if rebalance {
		stopTimer(&s.wake) // the segments stay open
	} else {
		s.closeStage()
	}
	s.share = share
	s.began = time.Now().Add(-share.elapsed)
	// Attacks planned before the Worker got the share are not its own.
	planned := openPlanned(share.fromRate, share.toRate, share.ramp, share.elapsed)
	s.next = max(int64(math.Ceil(planned-share.phase-1e-9)), 0)
	s.rampClosed = share.ramp == 0 || (rebalance && s.rampClosed)
	s.advance()
}

func (s *openScheduler) end() {
	s.closeStage()
	s.share = nil
}

func (s *openScheduler) closeStage() {
	stopTimer(&s.wake)
	if s.share != nil {
		s.w.close(s.share.segments()...)
	}
}

// advance starts or Drops every Attack planned until now, then arms the
// timer for the next one.
func (s *openScheduler) advance() {
	stopTimer(&s.wake)
	if s.w.beforeDispatch != nil {
		s.w.beforeDispatch()
	}
	sh := s.share
	now := time.Since(s.began)
	for {
		at, ok := openTime(sh.fromRate, sh.toRate, sh.ramp, float64(s.next)+sh.phase)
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

	wake, ok := openTime(sh.fromRate, sh.toRate, sh.ramp, float64(s.next)+sh.phase)
	if !s.rampClosed && (!ok || sh.ramp < wake) {
		wake, ok = sh.ramp, true
	}
	if ok {
		s.wake = time.NewTimer(wake - now)
	}
}

func (s *openScheduler) timer() <-chan time.Time { return timerC(s.wake) }

// openJob is one Open Model Attack handed to a Virtual User.
type openJob struct {
	seg           segmentKey
	entry         *mixEntry
	planned       time.Time
	attackTimeout time.Duration
}
