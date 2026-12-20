package ultron

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// runState is what the Controller knows about the Run in progress.
type runState struct {
	plan      *Plan
	mix       []string // Attacker names in Mix order
	quantiles []float64
	runLabels map[string]string

	// workers are the indexes of the Workers of the Run that are online, in
	// order; workerInfo describes every Worker that took part, in the order
	// they joined.
	workers    []int
	workerInfo []*WorkerStatus
	leftReason map[int]string // how each Worker that left did

	// limits caps the names across Workers, each of which caps its own.
	limits *limits
	warned map[string]bool // warnings that are raised once per Run

	start, end time.Time
	endReason  EndReason
	endDetail  string
	current    int // index of the running Stage; len(stages) once all ended
	stages     []*stageState
	events     []Event

	series    []TimePoint
	lastCut   time.Time
	period    statsSet // Results completed since lastCut, keyed by Attacker and Step
	periodLag lagStats // Start Lag of the Attacks completed since lastCut
	// periodDropped counts the Open Model Attacks reported Dropped since
	// lastCut.
	periodDropped uint64
	// periodPrimary is, per Attacker, the distribution of the figures of
	// the time point: Response Times of Open Model Attacks and Service
	// Times of Closed Model ones.
	periodPrimary map[string]*Distribution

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
	verdicts []ThresholdResult // nil until the Steady segment is final
	// interrupted marks the Stage that was running when the Run was
	// aborted: its Thresholds are not judged on its partial data.
	interrupted bool
	// participants are the Workers online that were given a share of the
	// Stage: the ones its segments wait for.
	participants map[int]bool
}

type segmentState struct {
	key      segmentKey
	stats    statsSet   // keyed by Attacker and Step
	open     openCounts // Open Model only
	seen     bool       // some data arrived
	finished map[int]bool
	final    bool
	missing  []int // Workers that had not finished it when it was finalized
}

func newRunState(plan *Plan, mix []string, cfg *config, now time.Time) *runState {
	r := &runState{
		plan: plan, mix: mix, quantiles: cfg.quantiles, runLabels: cfg.labels,
		warned: map[string]bool{}, start: now, lastCut: now, current: -1, period: statsSet{},
		periodPrimary: map[string]*Distribution{}, startLagLimit: cfg.startLagLimit, lagWarned: map[[2]int]bool{},
	}
	r.limits = newLimits(cfg.stepLimit, cfg.categoryLimit, cfg.metricLimit, r.warnOnce)
	for i, s := range plan.stages {
		st := &stageState{stage: s, segments: map[Phase]*segmentState{}, participants: map[int]bool{}}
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
		return &stageShare{stage: i, open: true, fromRate: fromRate, toRate: m.ArrivalRate, maxVUs: m.maxVirtualUsers(), ramp: m.Ramp, attackTimeout: r.plan.attackTimeout}
	case ClosedModel:
		return &stageShare{stage: i, from: from, to: m.Concurrency, ramp: m.Ramp, thinkTime: m.ThinkTime, attackTimeout: r.plan.attackTimeout}
	}
	panic("ultron: unknown Load Model")
}

// abort ends the running Stage and the Run now; no other Stage starts.
func (r *runState) abort(now time.Time) {
	if st := r.runningStage(); st != nil {
		st.end, st.interrupted = now, true
	}
	r.current = len(r.stages)
	r.end = now
	if r.endReason == "" {
		r.endReason = EndAborted
	}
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
	if w := r.worker(worker); w != nil {
		w.VirtualUsers, w.StartLag = rep.virtualUsers, rep.startLag.max
	}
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
		if seg.final {
			r.warnLate(seg)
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
		if key.step == "" {
			pd := r.periodPrimary[key.attacker]
			if pd == nil {
				pd = newDistribution()
				r.periodPrimary[key.attacker] = pd
			}
			pd.merge(st.primary())
		}
	}
	for k, c := range rep.open {
		if k.stage < 0 || k.stage >= len(r.stages) {
			continue
		}
		if seg, ok := r.stages[k.stage].segments[k.phase]; ok {
			if seg.final {
				if c.planned > 0 {
					r.warnLate(seg)
				}
				continue
			}
			seg.seen = true
			seg.open.merge(c)
			r.periodDropped += c.noVirtualUser + c.late
		}
	}
	r.periodLag.merge(rep.startLag)
	if rep.startLag.max > r.startLagLimit && r.current < len(r.stages) && !r.lagWarned[[2]int{worker, r.current}] {
		r.lagWarned[[2]int{worker, r.current}] = true
		e := Event{Kind: EventWarning, Time: now, Message: fmt.Sprintf(
			"worker %s: Start Lag reached %v, over %v: the load generator may have become the bottleneck",
			r.workerName(worker), rep.startLag.max, r.startLagLimit)}
		if w := r.worker(worker); w != nil {
			lagging := *w
			e.Worker = &lagging // the Worker the warning is about
		}
		r.onEvent(e, false)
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

// warnLate warns, once per segment, that data arrived for seg after it was
// made final. A final segment does not change: its Thresholds were judged on
// what it held, so the data is left out of the Report and the time series.
func (r *runState) warnLate(seg *segmentState) {
	r.warnOnce(fmt.Sprintf("stage %d %s segment: results reported after it was finalized are not counted", seg.key.stage, seg.key.phase))
}

// maybeFinalize makes seg final once every Worker online that took part in
// its Stage has finished it.
func (r *runState) maybeFinalize(seg *segmentState, now time.Time) {
	if seg.final {
		return
	}
	for w := range r.stages[seg.key.stage].participants {
		if !seg.finished[w] {
			return
		}
	}
	r.finalize(seg, now)
}

func (r *runState) finalize(seg *segmentState, now time.Time) {
	seg.final = true
	if seg.key.phase == PhaseSteady {
		r.judgeStage(seg.key.stage, now)
	}
	if rep := r.segmentReport(seg.key.stage, seg.key.phase, now); rep != nil {
		r.onEvent(Event{Kind: EventSegmentFinalized, Time: now, Segment: rep}, false)
	}
}

// closedAt returns when no new Attack could start in seg any more: the end
// of the Ramp or of the Stage. It returns false while that is unknown, or
// for a segment of a Stage that never started.
func (r *runState) closedAt(seg *segmentState) (time.Time, bool) {
	st := r.stages[seg.key.stage]
	if st.start.IsZero() {
		return time.Time{}, false
	}
	if seg.key.phase == PhaseRamp {
		ramp := rampOf(st.stage.Load)
		if ramp == 0 {
			return time.Time{}, false
		}
		end := st.start.Add(ramp)
		if !st.end.IsZero() && st.end.Before(end) {
			end = st.end
		}
		return end, true
	}
	return st.end, !st.end.IsZero()
}

// openSegments calls f for every segment that is not final and has closed
// or will close at a known time.
func (r *runState) openSegments(f func(seg *segmentState, closed time.Time)) {
	for _, st := range r.stages {
		for _, p := range []Phase{PhaseRamp, PhaseSteady} {
			seg := st.segments[p]
			if seg.final {
				continue
			}
			if at, ok := r.closedAt(seg); ok {
				f(seg, at)
			}
		}
	}
}

// finalizeClosed finalizes the closed segments that no Worker online is
// still due to finish: needed after Workers left.
func (r *runState) finalizeClosed(now time.Time) {
	r.openSegments(func(seg *segmentState, closed time.Time) {
		if !closed.After(now) {
			r.maybeFinalize(seg, now)
		}
	})
}

// nextForcedFinalization returns when the next segment is due to be
// finalized without the Workers that have not finished it: wait after it
// closed.
func (r *runState) nextForcedFinalization(wait time.Duration) (time.Time, bool) {
	var next time.Time
	r.openSegments(func(_ *segmentState, closed time.Time) {
		if at := closed.Add(wait); next.IsZero() || at.Before(next) {
			next = at
		}
	})
	return next, !next.IsZero()
}

// forceFinalize finalizes the segments that closed at least wait ago, and
// records which Workers had not finished them.
func (r *runState) forceFinalize(now time.Time, wait time.Duration) {
	r.openSegments(func(seg *segmentState, closed time.Time) {
		if closed.Add(wait).After(now) {
			return
		}
		for w := range r.stages[seg.key.stage].participants {
			if !seg.finished[w] {
				seg.missing = append(seg.missing, w)
			}
		}
		slices.Sort(seg.missing)
		names := make([]string, 0, len(seg.missing))
		for _, w := range seg.missing {
			names = append(names, r.workerName(w))
		}
		r.onEvent(Event{Kind: EventWarning, Time: now, Message: fmt.Sprintf(
			"stage %d %s segment finalized after waiting %v without Workers %s",
			seg.key.stage, seg.key.phase, wait, strings.Join(names, ", "))}, false)
		r.finalize(seg, now)
	})
}

// join adds a Worker to the Run; midRun records the event of its joining.
func (r *runState) join(w WorkerStatus, now time.Time, midRun bool) {
	info := w
	r.workerInfo = append(r.workerInfo, &info)
	r.workers = append(r.workers, w.Index)
	slices.Sort(r.workers)
	if midRun {
		e := info
		r.onEvent(Event{Kind: EventWorkerJoined, Time: now, Worker: &e,
			Message: fmt.Sprintf("worker %s joined", r.workerName(w.Index))}, false)
	}
}

// leave removes a Worker of the Run; reason says how it left. It returns
// false if the Worker was not part of the Run.
func (r *runState) leave(index int, now time.Time, reason string) bool {
	i := slices.Index(r.workers, index)
	if i < 0 {
		return false
	}
	r.workers = slices.Delete(r.workers, i, i+1)
	for _, st := range r.stages {
		delete(st.participants, index)
	}
	info := r.worker(index)
	info.LeaveTime = now
	if r.leftReason == nil {
		r.leftReason = map[int]string{}
	}
	r.leftReason[index] = reason
	e := *info
	r.onEvent(Event{Kind: EventWorkerLeft, Time: now, Worker: &e,
		Message: fmt.Sprintf("worker %s left: %s", r.workerName(index), reason)}, false)
	return true
}

func (r *runState) worker(index int) *WorkerStatus {
	for _, w := range r.workerInfo {
		if w.Index == index {
			return w
		}
	}
	return nil
}

// workerName names a Worker in messages: its index and display name.
func (r *runState) workerName(index int) string {
	if w := r.worker(index); w != nil && w.Name != "" {
		return fmt.Sprintf("%d (%s)", index, w.Name)
	}
	return fmt.Sprint(index)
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
	p := TimePoint{Time: now, Interval: interval, StartLag: StartLag{Max: r.periodLag.max, Mean: r.periodLag.mean()}, Dropped: r.periodDropped}
	p.Stage, p.Workers = min(max(r.current, 0), len(r.stages)-1), len(r.workers)
	p.Level = r.level(p.Stage, now)
	steps := stepsByAttacker(r.period)
	for _, name := range r.mix {
		st := r.period.get(statKey{attacker: name})
		// Under the Open Model the figures come from the Response Time.
		primary := r.periodPrimary[name]
		if primary == nil {
			primary = newDistribution()
		}
		ap := AttackerPoint{Name: name, Attacks: st.attacks, Failures: st.failures, Skipped: st.skipped, Max: primary.Max()}
		if interval > 0 {
			ap.Throughput = float64(st.attacks) / interval.Seconds()
		}
		ap.Quantiles = r.durationQuantiles(primary)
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
	r.periodLag = lagStats{}
	r.periodDropped = 0
	r.periodPrimary = map[string]*Distribution{}
	r.onPoint(p)
}

// level is the target level of the load of Stage i at now along its curve
// (a Concurrency under the Closed Model, an Arrival Rate under the Open
// one), held at the level it ended with once it ended; 0 before it started.
func (r *runState) level(i int, now time.Time) float64 {
	st := r.stages[i]
	if st.start.IsZero() {
		return 0
	}
	if !st.end.IsZero() && st.end.Before(now) {
		now = st.end
	}
	// A time point may be cut at a moment the loop read before it started
	// the Stage: the curve starts at the Stage's start.
	t := max(now.Sub(st.start), 0)
	switch m := st.stage.Load.(type) {
	case ClosedModel:
		return float64(closedLevel(st.from, m.Concurrency, m.Ramp, t))
	case OpenModel:
		return openRate(st.fromRate, m.ArrivalRate, m.Ramp, t)
	}
	return 0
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
	if r.endReason == "" {
		r.endReason = reason
	}
	if now.After(r.lastCut) || len(r.period) > 0 || r.periodDropped > 0 {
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
		EndDetail:  r.endDetail,
		Events:     append([]Event(nil), r.events...),
		TimeSeries: append([]TimePoint(nil), r.series...),
	}
	for _, w := range r.workerInfo {
		rep.Workers = append(rep.Workers, *w)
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
		sr.Thresholds = r.stageVerdicts(i)
		_, open := st.stage.Load.(OpenModel)
		for _, seg := range st.segments {
			for k, s := range seg.stats {
				if anyOpen && !open && k.step == "" {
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
	rep.Verdict = runVerdict(rep)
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
	out := &SegmentReport{Stage: stage, Phase: phase, Final: seg.final, MissingWorkers: slices.Clone(seg.missing)}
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
