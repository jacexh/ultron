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
func (c *controller) run(ctx context.Context, l listener) (*Report, error) {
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
	wel := &welcome{
		index:          localWorker,
		reportInterval: c.cfg.reportInterval,
		stepLimit:      c.cfg.stepLimit,
		categoryLimit:  c.cfg.categoryLimit,
		metricLimit:    c.cfg.metricLimit,
		cleanupTimeout: c.cfg.cleanupTimeout,
	}
	if err := conn.Send(ctx, controllerMessage{welcome: wel}); err != nil {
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
	c.state = newRunState(c.plan, mix, c.cfg, []int{localWorker}, now)
	c.state.onPoint = c.timePointLocked
	c.state.onEvent = c.eventLocked
	c.outputs.runStart(RunInfo{Plan: c.plan.name, Stages: c.plan.Stages(), StartTime: now, Labels: c.state.labels()})
	c.mu.Unlock()

	ticker := time.NewTicker(c.cfg.reportInterval)
	defer ticker.Stop()
	var exit *time.Timer
	defer func() {
		if exit != nil {
			exit.Stop()
		}
	}()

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
			return conn.Send(ctx, controllerMessage{stop: &stopOrder{}})
		}
		if d := c.plan.stages[i].Exit.duration; d > 0 {
			exit = time.NewTimer(d)
		}
		return conn.Send(ctx, controllerMessage{share: share})
	}
	exitC := func() <-chan time.Time {
		if exit == nil {
			return nil
		}
		return exit.C
	}

	if err := startStage(0, now); err != nil {
		return nil, err
	}

	var recvErr error
	msgs := receive(ctx, conn, &recvErr)
	for {
		select {
		case <-ctx.Done():
			return c.finish(time.Now(), EndAborted), context.Cause(ctx)

		case now := <-ticker.C:
			c.mu.Lock()
			c.state.cutTimePoint(now)
			c.mu.Unlock()

		case <-exitC():
			if err := startStage(c.state.current+1, time.Now()); err != nil {
				return nil, err
			}

		case m, ok := <-msgs:
			if !ok {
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
			exitMet := c.state.attacksExitMet()
			done := c.state.done()
			c.mu.Unlock()
			switch {
			case done:
				return c.finish(now, EndCompleted), nil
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
	runLabels map[string]string

	// limits caps the names across Workers, each of which caps its own.
	limits *limits
	warned map[string]bool // warnings that are raised once per Run

	start, end time.Time
	endReason  EndReason
	current    int // index of the running Stage; len(stages) once all ended
	stages     []*stageState
	events     []Event

	series  []TimePoint
	lastCut time.Time
	period  statsSet // Results completed since lastCut, keyed by Attacker and Step

	// onPoint and onEvent are told about every time point cut and every
	// event that happens.
	onPoint func(TimePoint)
	onEvent func(e Event, fromOutput bool)
}

type stageState struct {
	stage      Stage
	start, end time.Time
	from       int    // the level the Stage starts its Ramp from
	attacks    uint64 // completed Attacks started in the Stage
	segments   map[Phase]*segmentState
}

type segmentState struct {
	key      segmentKey
	stats    statsSet // keyed by Attacker and Step
	seen     bool     // some data arrived
	finished map[int]bool
	final    bool
}

func newRunState(plan *Plan, mix []string, cfg *config, workers []int, now time.Time) *runState {
	r := &runState{
		plan: plan, mix: mix, quantiles: cfg.quantiles, workers: workers, runLabels: cfg.labels,
		warned: map[string]bool{}, start: now, lastCut: now, current: -1, period: statsSet{},
	}
	r.limits = newLimits(cfg.stepLimit, cfg.categoryLimit, cfg.metricLimit, r.warnOnce)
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
func (r *runState) startStage(i int, now time.Time) *stageShare {
	from := 0
	if prev := r.runningStage(); prev != nil {
		prev.end = now
		closed := prev.stage.Load.(ClosedModel)
		from = closedLevel(prev.from, closed.Concurrency, closed.Ramp, now.Sub(prev.start))
	}
	r.current = i
	if i >= len(r.stages) {
		r.end = now
		return nil
	}
	st := r.stages[i]
	st.start, st.from = now, from
	closed := st.stage.Load.(ClosedModel)
	return &stageShare{stage: i, from: from, to: closed.Concurrency, ramp: closed.Ramp, thinkTime: closed.ThinkTime, attackTimeout: r.plan.attackTimeout}
}

// labels returns a copy of the labels of the Run.
func (r *runState) labels() map[string]string {
	if r.runLabels == nil {
		return nil
	}
	out := make(map[string]string, len(r.runLabels))
	for k, v := range r.runLabels {
		out[k] = v
	}
	return out
}

// warnOnce records a warning unless the same one was recorded before.
func (r *runState) warnOnce(msg string) {
	if r.warned[msg] {
		return
	}
	r.warned[msg] = true
	r.onEvent(Event{Kind: EventWarning, Time: time.Now(), Message: msg}, false)
}

// limitNames applies the Run's limits to the Failure categories and custom
// metrics of an Attacker's statistics.
func (r *runState) limitNames(attacker string, st *attackStats) {
	for cat, n := range st.categories {
		if !r.limits.categories.admit(attacker, cat) {
			delete(st.categories, cat)
			st.categories[OtherName] += n
		}
	}
	for name := range st.counters {
		if !r.limits.metrics.admit(attacker, name) {
			delete(st.counters, name)
		}
	}
	for name := range st.observed {
		if !r.limits.metrics.admit(attacker, name) {
			delete(st.observed, name)
		}
	}
}

func (r *runState) runningStage() *stageState {
	if r.current < 0 || r.current >= len(r.stages) {
		return nil
	}
	return r.stages[r.current]
}

// ingest adds a statistics report of a Worker.
func (r *runState) ingest(worker int, rep *statsReport, now time.Time) {
	for _, msg := range rep.warnings {
		r.warnOnce(msg)
	}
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
		key := statKey{attacker: k.attacker, step: k.step}
		if key.step != "" && !r.limits.steps.admit(key.attacker, key.step) {
			key.step = OtherName
		}
		r.limitNames(key.attacker, st)
		seg.stats.get(key).merge(st)
		if key.step == "" {
			stage.attacks += st.attacks
		}
		r.period.get(key).merge(st)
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

// done reports whether every Stage ended and all their segments are final.
func (r *runState) done() bool {
	if r.current < len(r.stages) {
		return false
	}
	for _, st := range r.stages {
		if st.stage.Load.(ClosedModel).Ramp > 0 && !st.segments[PhaseRamp].final {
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
	p := TimePoint{Time: now, Interval: interval}
	p.Stage, p.Workers = min(max(r.current, 0), len(r.stages)-1), len(r.workers)
	steps := stepsByAttacker(r.period)
	for _, name := range r.mix {
		st := r.period.get(statKey{attacker: name})
		ap := AttackerPoint{Name: name, Attacks: st.attacks, Failures: st.failures, Skipped: st.skipped, Max: st.service.Max()}
		if interval > 0 {
			ap.Throughput = float64(st.attacks) / interval.Seconds()
		}
		ap.Quantiles = r.durationQuantiles(st.service)
		for _, step := range sortedNames(steps[name]) {
			s := steps[name][step]
			ap.Steps = append(ap.Steps, StepPoint{Name: step, Count: s.attacks, Failures: s.failures, Quantiles: r.durationQuantiles(s.service), Max: s.service.Max()})
		}
		for _, metric := range sortedNames(st.counters) {
			mp := MetricPoint{Name: metric, Kind: MetricCount, Total: st.counters[metric]}
			if interval > 0 {
				mp.Rate = float64(mp.Total) / interval.Seconds()
			}
			ap.Metrics = append(ap.Metrics, mp)
		}
		for _, metric := range sortedNames(st.observed) {
			d := st.observed[metric]
			mp := MetricPoint{Name: metric, Kind: MetricObserve, Count: d.Count(), Max: d.Max()}
			for _, q := range r.quantiles {
				mp.Quantiles = append(mp.Quantiles, ValueQuantile{Quantile: q, Value: d.Quantile(q)})
			}
			ap.Metrics = append(ap.Metrics, mp)
		}
		p.Attackers = append(p.Attackers, ap)
	}
	r.series = append(r.series, p)
	r.lastCut = now
	r.period = statsSet{}
	r.onPoint(p)
}

func (r *runState) durationQuantiles(d *Distribution) []QuantileValue {
	out := make([]QuantileValue, 0, len(r.quantiles))
	for _, q := range r.quantiles {
		out = append(out, QuantileValue{Quantile: q, Value: d.Quantile(q)})
	}
	return out
}

// finish records the end of the Run.
func (r *runState) finish(now time.Time, reason EndReason) {
	if st := r.runningStage(); st != nil {
		st.end = now
	}
	if r.end.IsZero() {
		r.end = now
	}
	r.endReason = reason
	if now.After(r.lastCut) || len(r.period) > 0 {
		r.cutTimePoint(now)
	}
}

// report builds the Report as of now.
func (r *runState) report(now time.Time) *Report {
	rep := &Report{
		Plan:       r.plan.name,
		Labels:     r.labels(),
		StartTime:  r.start,
		EndTime:    r.end,
		EndReason:  r.endReason,
		Events:     append([]Event(nil), r.events...),
		TimeSeries: append([]TimePoint(nil), r.series...),
	}
	total := statsSet{}
	for i, st := range r.stages {
		sr := StageReport{Load: st.stage.Load, Exit: st.stage.Exit, StartTime: st.start, EndTime: st.end, Attacks: st.attacks}
		if !st.start.IsZero() {
			sr.Ramp = r.segmentReport(i, PhaseRamp, now)
			sr.Steady = r.segmentReport(i, PhaseSteady, now)
		}
		for _, seg := range st.segments {
			total.merge(seg.stats)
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
	ramp := st.stage.Load.(ClosedModel).Ramp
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
	return out
}

// rows builds one row per Attacker of the Mix from statistics keyed by
// Attacker and Step.
func (r *runState) rows(set statsSet, seconds float64) []AttackerReport {
	steps := stepsByAttacker(set)
	rows := make([]AttackerReport, 0, len(r.mix))
	for _, name := range r.mix {
		row := rowOf(name, set.get(statKey{attacker: name}), steps[name], seconds)
		row.setQuantiles(r.quantiles)
		rows = append(rows, row)
	}
	return rows
}

// stepsByAttacker groups the Step statistics of set by Attacker and Step.
func stepsByAttacker(set statsSet) map[string]map[string]*attackStats {
	out := map[string]map[string]*attackStats{}
	for k, st := range set {
		if k.step == "" {
			continue
		}
		m := out[k.attacker]
		if m == nil {
			m = map[string]*attackStats{}
			out[k.attacker] = m
		}
		m[k.step] = st
	}
	return out
}
