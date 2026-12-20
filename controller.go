package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// controller orchestrates a Plan over the Workers it accepts and adds up
// their statistics into the Report.
type controller struct {
	plan *Plan
	cfg  *config

	// mu guards state, which the run loop changes and snapshot reads, and
	// orders what is handed to the outputs.
	mu      sync.Mutex
	state   *runState
	outputs *outputSet
}

// localWorker is the index of the single Worker of a Local Run.
const localWorker = 0

// run carries out the Plan with the single Worker that connects through l.
// When ctx ends, the Run is aborted; nodes bounds the conversation with the
// Worker, which goes on until the Worker reported its aborted Attacks.
func (c *controller) run(ctx, nodes context.Context, l listener) (*Report, error) {
	conn, err := l.Accept(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	first, err := conn.Recv(ctx)
	if err != nil {
		return nil, err
	}
	if first.register == nil {
		return nil, errors.New("ultron: the Worker did not register")
	}
	params := &welcome{
		index:           localWorker,
		reportInterval:  c.cfg.reportInterval,
		lateTolerance:   c.cfg.lateTolerance,
		abortTimeout:    c.cfg.abortTimeout,
		finalizeTimeout: c.cfg.finalize,
	}
	if err := conn.Send(ctx, controllerMessage{welcome: params}); err != nil {
		return nil, err
	}

	var mix []string
	for _, a := range first.register.attackers {
		mix = append(mix, a.name)
	}
	now := time.Now()
	c.mu.Lock()
	c.outputs = newOutputSet(ctx, c.cfg.outputs, c.warn)
	defer c.outputs.cancel()
	c.state = newRunState(c.plan, mix, c.cfg.quantiles, []int{localWorker}, now)
	c.state.startLagLimit = c.cfg.startLagLimit
	c.state.onPoint = c.timePointLocked
	c.state.onEvent = c.eventLocked
	c.outputs.runStart(RunInfo{Plan: c.plan.name, Stages: c.plan.Stages(), StartTime: now})
	c.mu.Unlock()

	nodes, stop := context.WithCancel(nodes)
	defer stop()

	ticker := time.NewTicker(c.cfg.reportInterval)
	defer ticker.Stop()
	var exit, abortWait *time.Timer
	defer func() {
		for _, t := range []*time.Timer{exit, abortWait} {
			if t != nil {
				t.Stop()
			}
		}
	}()
	timerC := func(t *time.Timer) <-chan time.Time {
		if t == nil {
			return nil
		}
		return t.C
	}

	// startStage starts Stage i, or stops the Worker when no Stage is left.
	startStage := func(i int, now time.Time) error {
		if exit != nil {
			exit.Stop()
			exit = nil
		}
		c.mu.Lock()
		share := c.state.startStage(i, now)
		c.mu.Unlock()
		if share == nil {
			return conn.Send(nodes, controllerMessage{stop: &stopOrder{}})
		}
		if d := c.plan.stages[i].Exit.duration; d > 0 {
			exit = time.NewTimer(d)
		}
		return conn.Send(nodes, controllerMessage{share: share})
	}

	if err := startStage(0, now); err != nil {
		return nil, err
	}

	// end returns the final Report once the Run is over.
	aborted := ctx.Done()
	end := func(now time.Time) (*Report, error) {
		if aborted == nil {
			return c.finish(now, EndAborted), context.Cause(ctx)
		}
		return c.finish(now, EndCompleted), nil
	}

	var recvErr error
	msgs := receive(nodes, conn, &recvErr)
	for {
		select {
		case <-aborted:
			// Cancel the Attacks in progress and wait for the Worker to
			// report them, for as long as it may wait for them itself plus
			// two report periods.
			aborted = nil
			now := time.Now()
			if exit != nil {
				exit.Stop()
				exit = nil
			}
			c.mu.Lock()
			c.state.abort(now)
			c.mu.Unlock()
			if err := conn.Send(nodes, controllerMessage{stop: &stopOrder{abort: true}}); err != nil {
				return c.finish(now, EndAborted), context.Cause(ctx)
			}
			abortWait = time.NewTimer(c.cfg.abortTimeout + 2*c.cfg.reportInterval)

		case now := <-timerC(abortWait):
			return c.finish(now, EndAborted), context.Cause(ctx)

		case now := <-ticker.C:
			c.mu.Lock()
			c.state.cutTimePoint(now)
			c.mu.Unlock()

		case <-timerC(exit):
			exit = nil
			if err := startStage(c.state.current+1, time.Now()); err != nil {
				return nil, err
			}

		case m, ok := <-msgs:
			if !ok {
				if aborted == nil {
					return c.finish(time.Now(), EndAborted), context.Cause(ctx)
				}
				if errors.Is(recvErr, io.EOF) {
					recvErr = errors.New("ultron: the Worker disconnected")
				}
				return nil, recvErr
			}
			if m.stats == nil {
				return nil, fmt.Errorf("ultron: unexpected message from the Worker: %+v", m)
			}
			now := time.Now()
			c.mu.Lock()
			c.state.ingest(localWorker, m.stats, now)
			exitMet := aborted != nil && c.state.attacksExitMet()
			done := c.state.done()
			c.mu.Unlock()
			switch {
			case done:
				return end(now)
			case exitMet:
				if err := startStage(c.state.current+1, now); err != nil {
					return nil, err
				}
			}
		}
	}
}

// finish ends the Run, hands the final Report to the outputs and returns it.
func (c *controller) finish(now time.Time, reason EndReason) *Report {
	c.mu.Lock()
	c.state.finish(now, reason)
	r := c.state.report(now)
	c.mu.Unlock()
	c.outputs.runEnd(r, c.cfg.outputTimeout)
	return r
}

// timePointLocked hands a time point to the outputs. c.mu is held.
func (c *controller) timePointLocked(p TimePoint) {
	for _, msg := range c.outputs.timePoint(p) {
		c.eventLocked(Event{Kind: EventWarning, Time: p.Time, Message: msg}, true)
	}
}

// eventLocked records an event and hands it to the outputs. c.mu is held.
// fromOutput marks a warning about an output.
func (c *controller) eventLocked(e Event, fromOutput bool) {
	if e.Kind != EventSegmentFinalized {
		c.state.events = append(c.state.events, e)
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

// runState is what the Controller knows about the Run in progress.
type runState struct {
	plan      *Plan
	mix       []string // Attacker names in Mix order
	quantiles []float64
	workers   []int // online Workers

	start, end time.Time
	endReason  EndReason
	current    int // index of the running Stage; len(stages) once all ended
	stages     []*stageState
	events     []Event

	series    []TimePoint
	lastCut   time.Time
	period    statsSet // Results completed since lastCut
	periodLag lagStats // Start Lag of the Attacks started since lastCut

	// startLagLimit is the Start Lag above which a Worker is warned about,
	// once per Stage; lagWarned records the warnings given.
	startLagLimit time.Duration
	lagWarned     map[[2]int]bool // {worker, stage}

	// onPoint and onEvent are told about every time point cut and every
	// event that happens.
	onPoint func(TimePoint)
	onEvent func(e Event, fromOutput bool)
}

type stageState struct {
	stage      Stage
	start, end time.Time
	// from is the level the Stage starts its Ramp from: a Concurrency
	// under the Closed Model, fromRate an Arrival Rate under the Open one.
	from     int
	fromRate float64
	attacks  uint64 // completed Attacks started in the Stage
	segments map[Phase]*segmentState
}

type segmentState struct {
	key      segmentKey
	stats    statsSet   // keyed by Attacker only
	open     openCounts // Open Model only
	seen     bool       // some data arrived
	finished map[int]bool
	final    bool
}

func newRunState(plan *Plan, mix []string, quantiles []float64, workers []int, now time.Time) *runState {
	r := &runState{plan: plan, mix: mix, quantiles: quantiles, workers: workers, start: now, lastCut: now, current: -1, period: statsSet{}, lagWarned: map[[2]int]bool{}}
	for i, s := range plan.stages {
		st := &stageState{stage: s, segments: map[Phase]*segmentState{}}
		for _, p := range []Phase{PhaseRamp, PhaseSteady} {
			st.segments[p] = &segmentState{key: segmentKey{stage: i, phase: p}, stats: statsSet{}, finished: map[int]bool{}}
		}
		r.stages = append(r.stages, st)
	}
	return r
}

// startStage ends the running Stage and starts Stage i, returning the share
// to send to the Worker; it returns nil when i is past the last Stage.
// A Stage whose Load Model differs from the previous one's starts its Ramp
// from 0.
func (r *runState) startStage(i int, now time.Time) *stageShare {
	from, fromRate := 0, 0.0
	prev := r.runningStage()
	if prev != nil {
		prev.end = now
	}
	r.current = i
	if i >= len(r.stages) {
		r.end = now
		return nil
	}
	st := r.stages[i]
	if prev != nil {
		t := now.Sub(prev.start)
		switch p := prev.stage.Load.(type) {
		case ClosedModel:
			if _, same := st.stage.Load.(ClosedModel); same {
				from = closedLevel(prev.from, p.Concurrency, p.Ramp, t)
			}
		case OpenModel:
			if _, same := st.stage.Load.(OpenModel); same {
				fromRate = openRate(prev.fromRate, p.ArrivalRate, p.Ramp, t)
			}
		}
	}
	st.start, st.from, st.fromRate = now, from, fromRate
	switch m := st.stage.Load.(type) {
	case OpenModel:
		return &stageShare{stage: i, open: true, fromRate: fromRate, toRate: m.ArrivalRate, maxVUs: m.maxVirtualUsers(), ramp: m.Ramp}
	case ClosedModel:
		return &stageShare{stage: i, from: from, to: m.Concurrency, ramp: m.Ramp, thinkTime: m.ThinkTime}
	}
	panic("ultron: unknown Load Model")
}

// abort ends the running Stage and the Run now; no other Stage starts.
func (r *runState) abort(now time.Time) {
	if st := r.runningStage(); st != nil {
		st.end = now
	}
	r.current = len(r.stages)
	r.end = now
	r.endReason = EndAborted
}

func (r *runState) runningStage() *stageState {
	if r.current < 0 || r.current >= len(r.stages) {
		return nil
	}
	return r.stages[r.current]
}

// ingest adds a statistics report of a Worker.
func (r *runState) ingest(worker int, rep *statsReport, now time.Time) {
	for k, st := range rep.stats {
		if k.segment.stage < 0 || k.segment.stage >= len(r.stages) {
			continue
		}
		stage := r.stages[k.segment.stage]
		seg, ok := stage.segments[k.segment.phase]
		if !ok {
			continue
		}
		seg.seen = true
		seg.stats.get(statKey{attacker: k.attacker}).merge(st)
		stage.attacks += st.attacks
		r.period.get(k).merge(st)
	}
	for k, c := range rep.open {
		if k.stage < 0 || k.stage >= len(r.stages) {
			continue
		}
		if seg, ok := r.stages[k.stage].segments[k.phase]; ok {
			seg.seen = true
			seg.open.merge(c)
		}
	}
	r.periodLag.merge(rep.startLag)
	if rep.startLag.max > r.startLagLimit && r.current < len(r.stages) && !r.lagWarned[[2]int{worker, r.current}] {
		r.lagWarned[[2]int{worker, r.current}] = true
		r.onEvent(Event{Kind: EventWarning, Time: now, Message: fmt.Sprintf(
			"worker %d: Start Lag reached %v, over %v: the load generator may have become the bottleneck",
			worker, rep.startLag.max, r.startLagLimit)}, false)
	}
	for _, msg := range rep.warnings {
		r.onEvent(Event{Kind: EventWarning, Time: now, Message: fmt.Sprintf("worker %d: %s", worker, msg)}, false)
	}
	for _, k := range rep.finished {
		if k.stage < 0 || k.stage >= len(r.stages) {
			continue
		}
		if seg, ok := r.stages[k.stage].segments[k.phase]; ok {
			seg.finished[worker] = true
			r.maybeFinalize(seg, now)
		}
	}
}

// maybeFinalize makes seg final once every online Worker has finished it.
func (r *runState) maybeFinalize(seg *segmentState, now time.Time) {
	if seg.final {
		return
	}
	for _, w := range r.workers {
		if !seg.finished[w] {
			return
		}
	}
	seg.final = true
	if rep := r.segmentReport(seg.key.stage, seg.key.phase, now); rep != nil {
		r.onEvent(Event{Kind: EventSegmentFinalized, Time: now, Segment: rep}, false)
	}
}

// attacksExitMet reports whether the running Stage has completed the number
// of Attacks its Exit Condition asks for.
func (r *runState) attacksExitMet() bool {
	st := r.runningStage()
	return st != nil && st.stage.Exit.attacks > 0 && st.attacks >= st.stage.Exit.attacks
}

// done reports whether every Stage ended and all the segments of those that
// ran are final.
func (r *runState) done() bool {
	if r.current < len(r.stages) {
		return false
	}
	for _, st := range r.stages {
		if st.start.IsZero() {
			continue // never started: the Run was aborted
		}
		if rampOf(st.stage.Load) > 0 && !st.segments[PhaseRamp].final {
			return false
		}
		if !st.segments[PhaseSteady].final {
			return false
		}
	}
	return true
}

// cutTimePoint closes the current report period.
func (r *runState) cutTimePoint(now time.Time) {
	interval := now.Sub(r.lastCut)
	p := TimePoint{Time: now, Interval: interval, StartLag: StartLag{Max: r.periodLag.max, Mean: r.periodLag.mean()}}
	for _, name := range r.mix {
		// Under the Open Model the figures come from the Response Time.
		var attacks, failures uint64
		dist := newDistribution()
		for k, st := range r.period {
			if k.attacker == name {
				attacks += st.attacks
				failures += st.failures
				dist.merge(st.primary())
			}
		}
		ap := AttackerPoint{Name: name, Attacks: attacks, Failures: failures, Max: dist.Max()}
		if interval > 0 {
			ap.Throughput = float64(attacks) / interval.Seconds()
		}
		for _, q := range r.quantiles {
			ap.Quantiles = append(ap.Quantiles, QuantileValue{Quantile: q, Value: dist.Quantile(q)})
		}
		p.Attackers = append(p.Attackers, ap)
	}
	r.series = append(r.series, p)
	r.lastCut = now
	r.period = statsSet{}
	r.periodLag = lagStats{}
	r.onPoint(p)
}

// finish records the end of the Run.
func (r *runState) finish(now time.Time, reason EndReason) {
	if st := r.runningStage(); st != nil {
		st.end = now
	}
	if r.end.IsZero() {
		r.end = now
	}
	if r.endReason == "" {
		r.endReason = reason
	}
	if now.After(r.lastCut) || len(r.period) > 0 {
		r.cutTimePoint(now)
	}
}

// report builds the Report as of now.
func (r *runState) report(now time.Time) *Report {
	rep := &Report{
		Plan:       r.plan.name,
		StartTime:  r.start,
		EndTime:    r.end,
		EndReason:  r.endReason,
		Events:     append([]Event(nil), r.events...),
		TimeSeries: append([]TimePoint(nil), r.series...),
	}
	total := statsSet{}
	anyOpen := false
	for _, st := range r.stages {
		if _, ok := st.stage.Load.(OpenModel); ok && !st.start.IsZero() {
			anyOpen = true
		}
	}
	for i, st := range r.stages {
		sr := StageReport{Load: st.stage.Load, Exit: st.stage.Exit, StartTime: st.start, EndTime: st.end, Attacks: st.attacks}
		if !st.start.IsZero() {
			sr.Ramp = r.segmentReport(i, PhaseRamp, now)
			sr.Steady = r.segmentReport(i, PhaseSteady, now)
		}
		_, open := st.stage.Load.(OpenModel)
		for _, seg := range st.segments {
			for k, s := range seg.stats {
				if anyOpen && !open {
					// Under the Closed Model the Response Time is the
					// Service Time.
					s = s.withResponse(s.service)
				}
				total.get(k).merge(s)
			}
		}
		rep.Stages = append(rep.Stages, sr)
	}
	runEnd := r.end
	if runEnd.IsZero() {
		runEnd = now
	}
	rep.Attackers = r.rows(total, runEnd.Sub(r.start).Seconds())
	rep.Total = totalOf(rep.Attackers, runEnd.Sub(r.start).Seconds())
	return rep
}

// segmentReport builds the report of a segment as of now, or returns nil if
// the segment does not exist (yet).
func (r *runState) segmentReport(stage int, phase Phase, now time.Time) *SegmentReport {
	st := r.stages[stage]
	ramp := rampOf(st.stage.Load)
	seg := st.segments[phase]
	rampEnd := st.start.Add(ramp)
	if !st.end.IsZero() && st.end.Before(rampEnd) {
		rampEnd = st.end
	}
	out := &SegmentReport{Stage: stage, Phase: phase, Final: seg.final}
	switch phase {
	case PhaseRamp:
		if ramp == 0 {
			return nil
		}
		out.StartTime = st.start
		if !rampEnd.After(now) {
			out.EndTime = rampEnd
		}
	case PhaseSteady:
		// The Steady segment exists once the Ramp ended while the Stage was
		// running, or once a Worker reported Attacks started in it.
		if rampEnd.After(now) || (!st.end.IsZero() && st.end.Before(st.start.Add(ramp))) {
			if !seg.seen {
				return nil
			}
		}
		out.StartTime = st.start.Add(ramp)
		out.EndTime = st.end
	}
	end := out.EndTime
	if end.IsZero() {
		end = now
	}
	seconds := end.Sub(out.StartTime).Seconds()
	out.Attackers = r.rows(seg.stats, seconds)
	out.Total = totalOf(out.Attackers, seconds)
	if _, ok := st.stage.Load.(OpenModel); ok {
		out.Dropped = droppedOf(seg.open)
	}
	return out
}

// rows builds one row per Attacker of the Mix from statistics keyed by
// Attacker.
func (r *runState) rows(set statsSet, seconds float64) []AttackerReport {
	rows := make([]AttackerReport, 0, len(r.mix))
	for _, name := range r.mix {
		rows = append(rows, rowOf(name, set.get(statKey{attacker: name}), seconds))
	}
	return rows
}
