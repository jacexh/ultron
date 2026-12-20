package ultron

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// This file is the seam between Controller and Worker. Each Worker talks to
// the Controller over one bidirectional message stream (conn). The in-process
// adapter below passes the messages as Go values; a network adapter encodes
// them, sketches included, and carries them over gRPC.

// workerMessage is sent by a Worker to the Controller. Exactly one field is
// set.
type workerMessage struct {
	register *registration
	stats    *statsReport
}

// controllerMessage is sent by the Controller to a Worker. Exactly one field
// is set.
type controllerMessage struct {
	welcome *welcome
	share   *stageShare
	stop    *stopOrder
}

// registration is the first message of a Worker.
type registration struct {
	attackers []attackerWeight // the Mix, in order
}

type attackerWeight struct {
	name   string
	weight uint32
}

// welcome accepts a Worker and hands it the run parameters.
type welcome struct {
	index          int // the Worker's index, unique within the Controller
	reportInterval time.Duration
	// The most Step names, Failure categories and custom metric names per
	// Attacker.
	stepLimit, categoryLimit, metricLimit int
	// cleanupTimeout bounds the wait for the states of discarded Virtual
	// Users to close.
	cleanupTimeout time.Duration
	// lateTolerance is how late an Open Model Attack may start before it
	// is Dropped instead.
	lateTolerance time.Duration
	// abortTimeout is how long an abort waits for Fire to return.
	abortTimeout time.Duration
	// finalizeTimeout is how long the Attacks of a segment that no new
	// Attack can start in may take before they are cancelled.
	finalizeTimeout time.Duration
}

// stageShare tells a Worker its share of a Stage's load. Starting a Stage,
// Rebalance and a Worker joining mid-Stage all use it: the Worker jumps to
// where the share's curve is after elapsed, without a transition of its own.
// Receiving it closes the segments of the Stage the Worker ran before.
type stageShare struct {
	stage int
	open  bool // the Open Model; the Closed Model otherwise
	// from and to are the Worker's Concurrency at the start and at the end
	// of the Ramp under the Closed Model.
	from, to int
	// fromRate and toRate are the Worker's Arrival Rate at the start and at
	// the end of the Ramp under the Open Model, and maxVUs caps its busy
	// Virtual Users.
	fromRate, toRate float64
	maxVUs           int
	ramp             time.Duration
	thinkTime        time.Duration
	// attackTimeout, if positive, bounds each Attack.
	attackTimeout time.Duration
	// elapsed is how long ago the Stage started. A duration rather than a
	// point in time, so the Worker does not depend on clocks agreeing.
	elapsed time.Duration
}

// segments returns the keys of the segments of the shared Stage.
func (s *stageShare) segments() []segmentKey {
	keys := make([]segmentKey, 0, 2)
	if s.ramp > 0 {
		keys = append(keys, segmentKey{stage: s.stage, phase: PhaseRamp})
	}
	return append(keys, segmentKey{stage: s.stage, phase: PhaseSteady})
}

// stopOrder tells a Worker to stop. Without abort its Virtual Users finish
// their current Attack first; with abort the Attacks in progress are
// cancelled. It closes the segments of the Stage the Worker ran.
type stopOrder struct {
	abort bool
}

// statsReport carries what a Worker recorded during one report period. The
// Controller adds it up into cumulative statistics.
type statsReport struct {
	seq   uint64 // 1, 2, 3, ... per Worker
	stats statsSet
	// finished lists the segments the Worker will send no more data for: no
	// new Attack can start in them and the last one has completed. A
	// Worker lists every segment of a Stage once the Stage is over for it,
	// including segments it never started an Attack in.
	finished []segmentKey
	// open counts, per segment, the Open Model Attacks planned and those
	// Dropped.
	open map[segmentKey]*openCounts
	// startLag aggregates the Start Lag of the Open Model Attacks that
	// started during the period.
	startLag lagStats
	// warnings the Worker raised since its previous report.
	warnings []string
}

// openCounts counts the planned Attacks of an Open Model segment.
type openCounts struct {
	planned       uint64 // started or Dropped
	noVirtualUser uint64 // Dropped: no Virtual User was free
	late          uint64 // Dropped: the Worker was too late
}

func (c *openCounts) merge(o *openCounts) {
	c.planned += o.planned
	c.noVirtualUser += o.noVirtualUser
	c.late += o.late
}

// conn is one end of a Worker↔Controller message stream.
type conn[Out, In any] interface {
	// Send delivers m to the other end.
	Send(ctx context.Context, m Out) error
	// Recv waits for the next message. It returns io.EOF once the other end
	// has closed and every message it sent has been received.
	Recv(ctx context.Context) (In, error)
	// Close ends the stream for both ends.
	Close() error
}

type (
	workerConn     = conn[workerMessage, controllerMessage]
	controllerConn = conn[controllerMessage, workerMessage]
)

// listener hands the Controller the conns of Workers that connect.
type listener interface {
	Accept(ctx context.Context) (controllerConn, error)
}

var errConnClosed = errors.New("ultron: connection closed")

// inProcessListener is the in-process adapter: Dial creates a pipe whose
// Controller end comes out of Accept.
type inProcessListener struct {
	pending chan controllerConn
}

func newInProcessListener() *inProcessListener {
	return &inProcessListener{pending: make(chan controllerConn, 1)}
}

// Dial connects a Worker. It does not wait for Accept.
func (l *inProcessListener) Dial() workerConn {
	c, w := newPipe()
	go func() { l.pending <- c }()
	return w
}

func (l *inProcessListener) Accept(ctx context.Context) (controllerConn, error) {
	select {
	case c := <-l.pending:
		return c, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// pipeBuffer lets a few messages queue up so that neither side blocks the
// other in the common case.
const pipeBuffer = 16

func newPipe() (controllerConn, workerConn) {
	toWorker := make(chan controllerMessage, pipeBuffer)
	toController := make(chan workerMessage, pipeBuffer)
	closed := &pipeState{done: make(chan struct{})}
	return &pipeEnd[controllerMessage, workerMessage]{out: toWorker, in: toController, state: closed},
		&pipeEnd[workerMessage, controllerMessage]{out: toController, in: toWorker, state: closed}
}

type pipeState struct {
	once sync.Once
	done chan struct{}
}

type pipeEnd[Out, In any] struct {
	out   chan<- Out
	in    <-chan In
	state *pipeState
}

func (p *pipeEnd[Out, In]) Send(ctx context.Context, m Out) error {
	select {
	case <-p.state.done:
		return errConnClosed
	default:
	}
	select {
	case p.out <- m:
		return nil
	case <-p.state.done:
		return errConnClosed
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (p *pipeEnd[Out, In]) Recv(ctx context.Context) (In, error) {
	var zero In
	select {
	case m := <-p.in:
		return m, nil
	default:
	}
	select {
	case m := <-p.in:
		return m, nil
	case <-p.state.done:
		// Deliver what was sent before the close.
		select {
		case m := <-p.in:
			return m, nil
		default:
			return zero, io.EOF
		}
	case <-ctx.Done():
		return zero, context.Cause(ctx)
	}
}

func (p *pipeEnd[Out, In]) Close() error {
	p.state.once.Do(func() { close(p.state.done) })
	return nil
}

// receive pumps the messages of c into a channel until c fails or ctx ends.
// The channel is closed afterwards; *errp then holds the reason.
func receive[Out, In any](ctx context.Context, c conn[Out, In], errp *error) <-chan In {
	ch := make(chan In)
	go func() {
		defer close(ch)
		for {
			m, err := c.Recv(ctx)
			if err != nil {
				*errp = err
				return
			}
			select {
			case ch <- m:
			case <-ctx.Done():
				*errp = context.Cause(ctx)
				return
			}
		}
	}()
	return ch
}
