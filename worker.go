package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
					sched = &openScheduler{w: w, vus: vus, cursor: newMixCursor(w.seq, w.index), tolerance: params.lateTolerance}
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
