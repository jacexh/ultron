package ultron

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrTooFewWorkers means fewer Workers were online than the minimum (see
// WithMinWorkers): when a Run was to start, which is then refused, or while
// it ran, which aborts it with EndTooFewWorkers.
var ErrTooFewWorkers = errors.New("ultron: fewer Workers online than the minimum")

// ErrWorkerWaitTimeout means the expected number of Workers (see
// WithExpectedWorkers) did not connect in time; the Run did not start.
var ErrWorkerWaitTimeout = errors.New("ultron: timed out waiting for the expected Workers")

// errRunInProgress refuses a Run while another one is going on.
var errRunInProgress = errors.New("ultron: a Run is already in progress")

// errOutputsBusy refuses a Run while the Outputs still handle the previous
// one.
var errOutputsBusy = errors.New("ultron: the Outputs are still handling the previous Run")

// errControllerStopped is what a Run gets when its Controller stops.
var errControllerStopped = errors.New("ultron: the Controller stopped")

// errStopped is the cause of a Run a user stopped (see controller.stop).
var errStopped = errors.New("ultron: the Run was stopped")

// runPhase is where the Controller is with its latest Run.
type runPhase string

const (
	phaseIdle     runPhase = "idle"     // no Run yet
	phaseRunning  runPhase = "running"  // a Run is in progress
	phaseFinished runPhase = "finished" // the latest Run is over
)

// controller accepts Workers and carries out Plans over them, one Run at a
// time, adding up their statistics into the Report. Its state belongs to
// the goroutine of serve; snapshot reads the Run under mu.
type controller struct {
	cfg *config

	// mu guards state and phase, which the loop changes and snapshot
	// reads, and orders what is handed to the outputs and pushed to the
	// subscribers of hub.
	mu      sync.Mutex
	state   *runState
	phase   runPhase
	outputs *outputSet
	hub     pushHub

	incoming chan registered
	inbox    chan inbound
	requests chan *runRequest
	calls    chan func() // run on the loop goroutine
	loopDone chan struct{}

	// Used by the loop goroutine only.
	sessions  map[int]*session // Workers online, by index
	nextIndex int
	runs      uint64 // Runs started so far
	run       *activeRun
	waiting   *runRequest // a Run waiting for its Workers
	// outputsDone is closed once the Outputs finished the latest Run; no
	// Run starts before.
	outputsDone chan struct{}
}

func newController(cfg *config) *controller {
	return &controller{
		cfg:      cfg,
		incoming: make(chan registered),
		inbox:    make(chan inbound),
		requests: make(chan *runRequest),
		calls:    make(chan func()),
		loopDone: make(chan struct{}),
		phase:    phaseIdle,
		sessions: map[int]*session{},
	}
}

// runRequest asks the loop to carry out a Plan.
type runRequest struct {
	ctx    context.Context // aborts the Run when it ends
	plan   *Plan
	result chan runResult
	wait   *time.Timer // while waiting for the expected Workers
	// expected, when positive, replaces the expected number of Workers
	// of the configuration for this Run.
	expected int
	// oneShot marks the Run of Run, whose Workers connect only once it is
	// requested.
	oneShot bool
	// started, if not nil, is closed when the Run starts.
	started chan struct{}
}

type runResult struct {
	report *Report
	err    error
}

func (req *runRequest) respond(r *Report, err error) {
	req.result <- runResult{report: r, err: err}
}

// activeRun is the Run in progress.
type activeRun struct {
	req         *runRequest
	id          uint64
	fingerprint string      // the Mix fingerprint every Worker must have
	share       *stageShare // the whole load of the running Stage
	ticker      *time.Ticker
	exit        *time.Timer
	abortWait   *time.Timer
	finalize    *time.Timer
	cancelled   <-chan struct{} // the request's ctx until the Run is aborted
	aborted     bool            // the Run was aborted
	stopping    bool            // every Stage ended or the Run was aborted
	checked     time.Time       // when the Thresholds that abort were last checked
	err         error           // what Run returns
}

func (r *activeRun) stopTimers() {
	r.ticker.Stop()
	for _, t := range []*time.Timer{r.exit, r.abortWait, r.finalize} {
		if t != nil {
			t.Stop()
		}
	}
}

// session is the Controller's end of the connection to one Worker.
type session struct {
	index    int
	reg      *registration
	conn     controllerConn
	out      chan controllerMessage
	ctx      context.Context // ends the conversation abruptly
	cancel   context.CancelFunc
	written  chan struct{} // closed when the writer returned
	joined   time.Time     // when it registered
	lastSeen time.Time
	lastSeq  uint64
	closed   bool
}

// sessionBuffer is how many messages may wait for a slow Worker before the
// Controller gives up on it.
const sessionBuffer = 256

// push queues m for the Worker. It returns false when the Worker does not
// keep up.
func (s *session) push(m controllerMessage) bool {
	if s.closed {
		return false
	}
	select {
	case s.out <- m:
		return true
	default:
		return false
	}
}

type registered struct {
	conn controllerConn
	reg  *registration
}

// inbound is a message from a Worker, or the error that ended its stream.
type inbound struct {
	s   *session
	m   workerMessage
	err error
}

// runPlan carries out plan over the Workers of the Controller and returns
// its Report. When ctx ends, the Run is aborted.
func (c *controller) runPlan(ctx context.Context, plan *Plan) (*Report, error) {
	return c.submit(&runRequest{ctx: ctx, plan: plan, oneShot: true})
}

// submit hands req to the loop and waits for the outcome of its Run.
func (c *controller) submit(req *runRequest) (*Report, error) {
	req.result = make(chan runResult, 1)
	select {
	case c.requests <- req:
	case <-c.loopDone:
		return nil, errControllerStopped
	}
	select {
	case res := <-req.result:
		return res.report, res.err
	case <-c.loopDone:
		return nil, errControllerStopped
	}
}

// call runs f on the loop goroutine and waits for it. It returns false,
// without running f, once the loop has ended.
func (c *controller) call(f func()) bool {
	done := make(chan struct{})
	select {
	case c.calls <- func() { f(); close(done) }:
		<-done
		return true
	case <-c.loopDone:
		return false
	}
}

// stop aborts the Run in progress, or refuses the one waiting for its
// Workers. It returns false if there is neither. Loop goroutine only.
func (c *controller) stop() bool {
	if req := c.waiting; req != nil {
		c.waiting = nil
		req.wait.Stop()
		req.respond(nil, errStopped)
		return true
	}
	r := c.run
	if r == nil {
		return false
	}
	if !r.aborted {
		r.err = errStopped
		c.abort(time.Now())
	}
	return true
}

// serve accepts Workers through l and serves Runs until ctx ends.
func (c *controller) serve(ctx context.Context, l listener) {
	defer close(c.loopDone)
	defer c.closeHub()
	go func() {
		for {
			conn, err := l.Accept(ctx)
			if err != nil {
				return
			}
			go c.handshake(ctx, conn)
		}
	}()
	hub := time.NewTicker(c.cfg.reportInterval)
	defer hub.Stop()
	defer c.shutdown()

	for {
		var (
			runTick, waitC, exitC, abortWaitC, finalizeC <-chan time.Time
			cancelled, waitDone                          <-chan struct{}
		)
		if r := c.run; r != nil {
			runTick, exitC, abortWaitC, finalizeC, cancelled = r.ticker.C, timerC(r.exit), timerC(r.abortWait), timerC(r.finalize), r.cancelled
		}
		if req := c.waiting; req != nil {
			waitC, waitDone = req.wait.C, req.ctx.Done()
		}
		select {
		case <-ctx.Done():
			return
		case reg := <-c.incoming:
			c.admit(reg)
		case in := <-c.inbox:
			c.receive(in)
		case req := <-c.requests:
			c.request(req)
		case f := <-c.calls:
			f()
		case now := <-hub.C:
			c.tick(now)

		case <-waitC:
			req := c.waiting
			c.waiting = nil
			req.respond(nil, fmt.Errorf("%w: %d of %d Workers connected within %v", ErrWorkerWaitTimeout, len(c.sessions), c.wantWorkers(req), c.cfg.workerWait))
		case <-waitDone:
			req := c.waiting
			c.waiting = nil
			req.wait.Stop()
			req.respond(nil, context.Cause(req.ctx))

		case now := <-runTick:
			c.mu.Lock()
			c.state.cutTimePoint(now)
			c.mu.Unlock()
		case <-exitC:
			c.run.exit = nil
			c.startStage(c.state.current+1, time.Now())
		case <-cancelled:
			c.run.err = context.Cause(c.run.req.ctx)
			c.abort(time.Now())
		case now := <-abortWaitC:
			c.end(now)
		case now := <-finalizeC:
			c.run.finalize = nil
			c.mu.Lock()
			c.state.forceFinalize(now, c.finalizeWait())
			c.mu.Unlock()
			c.afterSegmentsChanged(now)
		}
	}
}

// timerC is the channel of t, or nil, which never delivers, when there is
// no timer.
func timerC(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

// stopTimer stops the timer *t, if any, and clears it.
func stopTimer(t **time.Timer) {
	if *t != nil {
		(*t).Stop()
		*t = nil
	}
}

// shutdown ends the Run in progress, if any, and lets every Worker go.
func (c *controller) shutdown() {
	if r := c.run; r != nil {
		now := time.Now()
		r.err = errControllerStopped
		r.aborted, r.cancelled = true, nil
		c.mu.Lock()
		c.state.abort(now)
		c.mu.Unlock()
		c.end(now)
	}
	if req := c.waiting; req != nil {
		req.wait.Stop()
		req.respond(nil, errControllerStopped)
	}
	if c.outputsDone != nil {
		<-c.outputsDone
	}
	// Hand over what is queued, for a while.
	deadline := time.NewTimer(c.cfg.reportInterval)
	defer deadline.Stop()
	for _, s := range c.sessions {
		s.closed = true
		close(s.out)
	}
	for _, s := range c.sessions {
		select {
		case <-s.written:
		case <-deadline.C:
		}
		s.cancel()
		s.conn.Close()
	}
}

// handshake waits for a Worker's registration and hands it to the loop.
func (c *controller) handshake(ctx context.Context, conn controllerConn) {
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	m, err := conn.Recv(hctx)
	cancel()
	if err != nil || m.register == nil {
		conn.Close()
		return
	}
	select {
	case c.incoming <- registered{conn: conn, reg: m.register}:
	case <-c.loopDone:
		conn.Close()
	}
}

// referenceFingerprint is the Mix fingerprint a Worker must have: the
// Controller's own Mix, else the Run's, else that of the Workers online.
func (c *controller) referenceFingerprint() string {
	switch {
	case c.cfg.mix != nil:
		return c.cfg.mix.fingerprint()
	case c.run != nil:
		return c.run.fingerprint
	}
	for _, i := range c.onlineIndexes() {
		return c.sessions[i].reg.fingerprint
	}
	return ""
}

// rejectReason says why a Worker cannot join, or returns "".
func (c *controller) rejectReason(reg *registration) string {
	if reg.protocolVersion != protocolVersion {
		return fmt.Sprintf("protocol version %d is not supported: the Controller speaks version %d", reg.protocolVersion, protocolVersion)
	}
	if ref := c.referenceFingerprint(); ref != "" && reg.fingerprint != ref {
		return fmt.Sprintf("the Mix of the Worker (fingerprint %s: %s) differs from the Mix of the Run (fingerprint %s)",
			reg.fingerprint, attackerList(reg.attackers), ref)
	}
	return ""
}

func attackerList(as []attackerWeight) string {
	parts := make([]string, 0, len(as))
	for _, a := range as {
		parts = append(parts, fmt.Sprintf("%s×%d", a.name, a.weight))
	}
	return strings.Join(parts, ", ")
}

// admit welcomes or rejects a Worker that registered.
func (c *controller) admit(in registered) {
	if reason := c.rejectReason(in.reg); reason != "" {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
			defer cancel()
			// Closing ends a send that blocks past the timeout.
			defer context.AfterFunc(ctx, func() { in.conn.Close() })()
			_ = in.conn.Send(ctx, controllerMessage{reject: &rejection{reason: reason}})
			in.conn.Close()
		}()
		return
	}
	now := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{
		index: c.nextIndex, reg: in.reg, conn: in.conn, out: make(chan controllerMessage, sessionBuffer),
		ctx: ctx, cancel: cancel, written: make(chan struct{}), joined: now, lastSeen: now,
	}
	c.nextIndex++
	c.sessions[s.index] = s
	go func() {
		defer close(s.written)
		defer s.conn.Close()
		for m := range s.out {
			if err := s.conn.Send(s.ctx, m); err != nil {
				return
			}
		}
	}()
	go func() {
		for {
			m, err := s.conn.Recv(s.ctx)
			select {
			case c.inbox <- inbound{s: s, m: m, err: err}:
			case <-c.loopDone:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	s.push(controllerMessage{welcome: &welcome{
		index:           s.index,
		reportInterval:  c.cfg.reportInterval,
		stepLimit:       c.cfg.stepLimit,
		categoryLimit:   c.cfg.categoryLimit,
		metricLimit:     c.cfg.metricLimit,
		cleanupTimeout:  c.cfg.cleanupTimeout,
		lateTolerance:   c.cfg.lateTolerance,
		abortTimeout:    c.cfg.abortTimeout,
		finalizeTimeout: c.cfg.finalize,
		lossTimeout:     c.cfg.lossTimeout,
	}})

	if r := c.run; r != nil && !r.stopping {
		// A Worker joining mid-Run takes its share at once.
		c.mu.Lock()
		c.state.join(s.status(now), now, true)
		c.mu.Unlock()
		c.rebalance(now)
	}
	if req := c.waiting; req != nil && len(c.sessions) >= c.wantWorkers(req) {
		c.waiting = nil
		req.wait.Stop()
		c.startRun(req)
	}
	c.pushWorkers()
}

func (s *session) status(now time.Time) WorkerStatus {
	return WorkerStatus{Index: s.index, Name: s.reg.name, Version: s.reg.version, JoinTime: now}
}

// drop lets go of a Worker that left; reason says how.
func (c *controller) drop(s *session, reason string) {
	if s.closed {
		return
	}
	s.closed = true
	s.cancel()
	close(s.out)
	// Closing ends a send the writer is blocked in, which the ctx alone does
	// not on every transport.
	s.conn.Close()
	delete(c.sessions, s.index)
	defer c.pushWorkers()
	r := c.run
	if r == nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	left := c.state.leave(s.index, now, reason)
	online := len(c.state.workers)
	c.mu.Unlock()
	if !left {
		return
	}
	if !r.stopping {
		if online < c.cfg.minWorkers {
			c.mu.Lock()
			c.state.endReason = EndTooFewWorkers
			c.state.endDetail = fmt.Sprintf("%d Workers online, fewer than the minimum of %d", online, c.cfg.minWorkers)
			c.mu.Unlock()
			r.err = fmt.Errorf("%w: %d online, the minimum is %d", ErrTooFewWorkers, online, c.cfg.minWorkers)
			c.abort(now)
			return
		}
		c.rebalance(now)
	}
	c.afterSegmentsChanged(now)
}

// receive handles a message from a Worker.
func (c *controller) receive(in inbound) {
	s := in.s
	if s.closed {
		return
	}
	if in.err != nil {
		c.drop(s, "disconnected")
		return
	}
	s.lastSeen = time.Now()
	switch {
	case in.m.heartbeat:
	case in.m.stats != nil:
		c.ingest(s, in.m.stats)
	default:
		c.drop(s, fmt.Sprintf("sent an unexpected message: %+v", in.m))
	}
}

// tick sends the heartbeats and lets go of the Workers that went silent.
// A Worker gives up on a silent Controller after the loss timeout; the
// Controller waits one report period longer, so that a lost Worker has
// stopped before the others take over its load.
func (c *controller) tick(now time.Time) {
	var silent []*session
	for _, i := range c.onlineIndexes() {
		if s := c.sessions[i]; now.Sub(s.lastSeen) > c.cfg.lossTimeout+c.cfg.reportInterval {
			silent = append(silent, s)
		}
	}
	// Dropping a Worker may rebalance, which sends to the others: only once
	// the sessions have been gone through.
	for _, s := range silent {
		c.drop(s, fmt.Sprintf("lost: no message for %v", now.Sub(s.lastSeen).Truncate(time.Millisecond)))
	}
	c.send(c.onlineIndexes(), func(int) controllerMessage { return controllerMessage{heartbeat: true} })
}

// send queues for each of the Workers given its message, then lets go of
// those that do not keep up. Dropping a Worker may rebalance or abort the
// Run, which sends again: that happens only after every message of this
// round is queued, so that what it sends is the last word.
func (c *controller) send(workers []int, message func(position int) controllerMessage) {
	var behind []*session
	for i, w := range workers {
		if s := c.sessions[w]; s != nil && !s.push(message(i)) {
			behind = append(behind, s)
		}
	}
	for _, s := range behind {
		c.drop(s, "lost: it does not keep up with the Controller")
	}
}

// onlineIndexes returns the indexes of the Workers online, in order.
func (c *controller) onlineIndexes() []int {
	out := make([]int, 0, len(c.sessions))
	for i := range c.sessions {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

// wantWorkers is how many Workers the Run req waits for before it starts: the
// expected number of the request or of the configuration, else the minimum
// for a one-shot Run, which opened its listener itself, and for a Local one,
// whose Worker connects in-process. 0 means the Run does not wait: it
// starts at once, or is refused with fewer Workers online than the minimum.
func (c *controller) wantWorkers(req *runRequest) int {
	switch {
	case req.expected > 0:
		return req.expected
	case c.cfg.expectedWorkers > 0:
		return c.cfg.expectedWorkers
	case req.oneShot || c.cfg.local():
		return c.cfg.minWorkers
	}
	return 0
}

// request starts a Run, or makes it wait for the expected Workers.
func (c *controller) request(req *runRequest) {
	if c.run != nil || c.waiting != nil {
		req.respond(nil, errRunInProgress)
		return
	}
	if !c.outputsFinished() {
		req.respond(nil, errOutputsBusy)
		return
	}
	if len(c.sessions) >= c.wantWorkers(req) {
		c.startRun(req)
		return
	}
	req.wait = time.NewTimer(c.cfg.workerWait)
	c.waiting = req
}

// startRun starts the Run req asks for over the Workers online.
func (c *controller) startRun(req *runRequest) {
	online := c.onlineIndexes()
	if len(online) < c.cfg.minWorkers {
		req.respond(nil, fmt.Errorf("%w: %d online, the minimum is %d", ErrTooFewWorkers, len(online), c.cfg.minWorkers))
		return
	}
	var mix []string
	fingerprint := c.referenceFingerprint()
	if c.cfg.mix != nil {
		mix = c.cfg.mix.names()
	} else {
		for _, a := range c.sessions[online[0]].reg.attackers {
			mix = append(mix, a.name)
		}
	}
	if err := req.plan.validateTargets(mix); err != nil {
		req.respond(nil, err)
		return
	}

	now := time.Now()
	c.runs++
	r := &activeRun{req: req, id: c.runs, fingerprint: fingerprint, cancelled: req.ctx.Done(), ticker: time.NewTicker(c.cfg.reportInterval)}
	c.run = r
	c.mu.Lock()
	c.outputs = newOutputSet(req.ctx, c.cfg.outputs, c.warn)
	c.state = newRunState(req.plan, mix, c.cfg, now)
	c.state.onPoint = c.timePointLocked
	c.state.onEvent = c.eventLocked
	for _, i := range online {
		c.state.join(c.sessions[i].status(now), now, false)
	}
	c.phase = phaseRunning
	c.outputs.runStart(RunInfo{Plan: req.plan.name, Stages: req.plan.Stages(), StartTime: now, Labels: c.state.labels()})
	c.mu.Unlock()
	c.startStage(0, now)
	c.pushWorkers()
	if req.started != nil {
		close(req.started)
	}
}

// startStage starts Stage i, or stops the Workers when no Stage is left.
func (c *controller) startStage(i int, now time.Time) {
	r := c.run
	stopTimer(&r.exit)
	c.mu.Lock()
	share := c.state.startStage(i, now)
	if share != nil {
		c.pushStateLocked(now) // a Stage started
	}
	c.mu.Unlock()
	r.share = share
	if share == nil {
		r.stopping = true
		c.broadcast(controllerMessage{stop: &stopOrder{}})
		c.afterSegmentsChanged(now)
		return
	}
	share.run = r.id
	if d := c.state.plan.stages[i].Exit.duration; d > 0 {
		r.exit = time.NewTimer(d)
	}
	c.distribute(now)
	c.afterSegmentsChanged(now)
}

// distribute sends every Worker of the Run its share of the running Stage.
func (c *controller) distribute(now time.Time) {
	r := c.run
	c.mu.Lock()
	workers := slices.Clone(c.state.workers)
	st := c.state.runningStage()
	for _, w := range workers {
		st.participants[w] = true
	}
	c.mu.Unlock()
	share, elapsed := r.share, now.Sub(st.start)
	c.send(workers, func(i int) controllerMessage {
		sh := share.split(i, len(workers))
		sh.elapsed = elapsed
		return controllerMessage{share: sh}
	})
}

// rebalance redistributes the running Stage over the Workers of the Run.
func (c *controller) rebalance(now time.Time) {
	r := c.run
	if r == nil || r.stopping || r.share == nil {
		return
	}
	c.mu.Lock()
	c.state.onEvent(Event{Kind: EventRebalanced, Time: now, Message: fmt.Sprintf("stage %d rebalanced over %d Workers", r.share.stage, len(c.state.workers))}, false)
	c.mu.Unlock()
	c.distribute(now)
}

// broadcast sends m to every Worker of the Run.
func (c *controller) broadcast(m controllerMessage) {
	c.mu.Lock()
	workers := slices.Clone(c.state.workers)
	c.mu.Unlock()
	c.send(workers, func(int) controllerMessage { return m })
}

// ingest adds a statistics report of a Worker.
func (c *controller) ingest(s *session, rep *statsReport) {
	now := time.Now()
	if rep.seq <= s.lastSeq {
		return // a duplicate
	}
	gap := rep.seq > s.lastSeq+1
	from := s.lastSeq + 1
	s.lastSeq = rep.seq
	r := c.run
	if r == nil || rep.run != r.id {
		return // left over from an earlier Run
	}
	c.mu.Lock()
	if gap {
		c.state.onEvent(Event{Kind: EventWarning, Time: now, Message: fmt.Sprintf(
			"worker %d (%s): reports %d to %d never arrived", s.index, s.reg.name, from, rep.seq-1)}, false)
	}
	c.state.ingest(s.index, rep, now)
	exitMet := !r.stopping && c.state.attacksExitMet()
	// The Thresholds that abort are checked once per report period, not
	// once per Worker: on the first report of the period.
	failed := false
	if !r.stopping && !c.state.done() && now.Sub(r.checked) >= c.cfg.reportInterval/2 {
		r.checked = now
		failed = c.state.abortOnFail(now, c.cfg.thresholdGrace)
	}
	c.mu.Unlock()
	switch {
	case failed:
		c.abort(now)
	case exitMet:
		c.startStage(c.state.current+1, now)
	default:
		c.afterSegmentsChanged(now)
	}
}

// abort cancels the Attacks in progress and waits for the Workers to report
// them, for as long as they may wait for them themselves plus two report
// periods. The end reason must be set before, unless it is a user's abort.
func (c *controller) abort(now time.Time) {
	r := c.run
	r.aborted, r.cancelled = true, nil
	r.stopping = true
	stopTimer(&r.exit)
	c.mu.Lock()
	c.state.abort(now)
	c.mu.Unlock()
	c.broadcast(controllerMessage{stop: &stopOrder{abort: true}})
	r.abortWait = time.NewTimer(c.cfg.abortTimeout + 2*c.cfg.reportInterval)
	c.afterSegmentsChanged(now)
}

// finalizeWait is how long after a segment closed the Controller finalizes
// it without the Workers that have not finished it: the finalization wait,
// plus one report period for their last report to arrive.
func (c *controller) finalizeWait() time.Duration {
	return c.cfg.finalize + c.cfg.reportInterval
}

// afterSegmentsChanged ends the Run once every segment is final, or arms the
// timer of the next forced finalization.
func (c *controller) afterSegmentsChanged(now time.Time) {
	r := c.run
	if r == nil {
		return
	}
	c.mu.Lock()
	c.state.finalizeClosed(now)
	done := c.state.done()
	next, ok := c.state.nextForcedFinalization(c.finalizeWait())
	c.mu.Unlock()
	if done {
		c.end(now)
		return
	}
	stopTimer(&r.finalize)
	if ok {
		r.finalize = time.NewTimer(max(next.Sub(now), 0))
	}
}

// end finishes the Run, tells the Workers and returns the final Report to
// the request.
func (c *controller) end(now time.Time) {
	r := c.run
	c.run = nil
	r.stopTimers()
	reason := EndCompleted
	if r.aborted {
		reason = EndAborted
	}
	c.mu.Lock()
	c.state.finish(now, reason)
	c.phase = phaseFinished
	rep := c.state.report(now)
	c.pushLocked(pushState, c.stateDocLocked(rep, now))
	c.pushWorkersLocked()
	c.mu.Unlock()
	for _, i := range c.onlineIndexes() {
		c.sessions[i].push(controllerMessage{runEnd: &runEnd{run: r.id}})
	}
	// The Outputs may take up to the output timeout: the loop goes on
	// meanwhile, so that the Workers keep hearing from the Controller.
	outputs, done := c.outputs, make(chan struct{})
	c.outputsDone = done
	go func() {
		defer close(done)
		outputs.runEnd(rep, c.cfg.outputTimeout)
		r.req.respond(rep, r.err)
	}()
}

// outputsFinished reports whether the Outputs are done with the latest Run.
func (c *controller) outputsFinished() bool {
	if c.outputsDone == nil {
		return true
	}
	select {
	case <-c.outputsDone:
		return true
	default:
		return false
	}
}

// timePointLocked hands a time point to the outputs. c.mu is held.
func (c *controller) timePointLocked(p TimePoint) {
	c.pushLocked(pushTimePoint, p)
	for _, msg := range c.outputs.timePoint(p) {
		c.eventLocked(Event{Kind: EventWarning, Time: p.Time, Message: msg}, true)
	}
	c.pushWorkersLocked()
}

// eventLocked records an event and hands it to the outputs. c.mu is held.
// fromOutput marks a warning about an output.
func (c *controller) eventLocked(e Event, fromOutput bool) {
	if e.Kind != EventSegmentFinalized {
		c.state.events = append(c.state.events, e)
		c.pushLocked(pushEvent, e)
	} else {
		c.pushLocked(pushSegment, segmentDoc{Segment: e.Segment, Thresholds: c.state.stageVerdicts(e.Segment.Stage)})
	}
	c.outputs.event(e, fromOutput)
}

// warn records a warning about an output.
func (c *controller) warn(msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.eventLocked(Event{Kind: EventWarning, Time: time.Now(), Message: msg}, true)
}

// snapshot returns the Report of the Run as it stands, or nil before the Run
// started.
func (c *controller) snapshot() *Report {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == nil {
		return nil
	}
	return c.state.report(time.Now())
}
