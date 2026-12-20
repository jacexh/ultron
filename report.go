package ultron

import (
	"cmp"
	"slices"
	"time"
)

// Report is the aggregated result of a Run. A Report taken while the Run is
// in progress has the same structure as the final one; its open segments
// are not Final yet.
type Report struct {
	// Plan is the name of the Plan that ran.
	Plan string
	// Labels are the labels of the Run (see WithLabels).
	Labels map[string]string
	// StartTime is when the load started.
	StartTime time.Time
	// EndTime is when the last Stage's Exit Condition was met, or when the
	// Run was aborted; zero while the Run is in progress. Attacks in
	// progress at that moment are still completed and counted, unless the
	// Run was aborted: then they are cancelled and only counted as such.
	EndTime time.Time
	// EndReason says why the Run ended; empty while it is in progress.
	EndReason EndReason
	// EndDetail tells more about EndReason, for example which Threshold
	// aborted the Run; often empty.
	EndDetail string
	// Verdict is the conclusion of the Run: passed when it completed and
	// every Threshold of every Stage was met, failed otherwise, undecided
	// while it is in progress.
	Verdict Verdict
	// Workers are the Workers that took part in the Run, in the order they
	// joined, including those that left. The figures are not split by
	// Worker.
	Workers []WorkerStatus
	// Events are the events of the Run in the order they happened. The
	// "segment finalized" events go to outputs only: their content is in
	// Stages.
	Events []Event
	// Total adds up every Attack of the Run.
	Total TotalReport
	// Attackers has one row per Attacker of the Mix, in Mix order, adding
	// up every Stage.
	Attackers []AttackerReport
	// Stages has one entry per Stage of the Plan, in order, including the
	// ones that have not started.
	Stages []StageReport
	// TimeSeries has one point per report period, cut by the Controller's
	// clock, plus a last, shorter one when the Run ends.
	TimeSeries []TimePoint
}

// Current returns the most recent complete time point: the "current" values
// of the Run. It returns false if no time point has been cut yet.
func (r *Report) Current() (TimePoint, bool) {
	if len(r.TimeSeries) == 0 {
		return TimePoint{}, false
	}
	return r.TimeSeries[len(r.TimeSeries)-1], true
}

// EndReason says why a Run ended.
type EndReason string

const (
	// EndCompleted means every Stage ran until its Exit Condition was met.
	EndCompleted EndReason = "completed"
	// EndAborted means the Run was stopped before it completed.
	EndAborted EndReason = "aborted"
	// EndTooFewWorkers means fewer Workers were online than the minimum
	// (see WithMinWorkers), so the Run was aborted; EndDetail gives the
	// numbers.
	EndTooFewWorkers EndReason = "too few workers"
	// EndThresholdFailed means a Threshold set to AbortOnFail was not met
	// and aborted the Run; EndDetail says which.
	EndThresholdFailed EndReason = "threshold failed"
)

// WorkerStatus describes a Worker that took part in a Run.
type WorkerStatus struct {
	// Index identifies the Worker: the Controller numbers Workers from 0
	// in the order they register and never reuses a number. A Worker that
	// reconnects is a new Worker with a new index. See WorkerIndex.
	Index int
	// Name is the display name of the Worker (see WithWorkerName).
	Name string
	// Version is the ultron version the Worker runs.
	Version string
	// JoinTime is when the Worker joined the Run: its start for the
	// Workers online then.
	JoinTime time.Time
	// LeaveTime is when the Worker left the Run; zero while it is online.
	// What it reported before is kept.
	LeaveTime time.Time
	// VirtualUsers is the number of Virtual Users the Worker had busy with
	// the load, as of its latest report.
	VirtualUsers int
	// StartLag is the longest Start Lag of the Worker's latest report.
	StartLag time.Duration
}

// StageReport is the part of a Report about one Stage.
type StageReport struct {
	// Load is the Stage's Load Model with its target level.
	Load LoadModel
	// Exit is the Stage's Exit Condition.
	Exit ExitCondition
	// StartTime is when the Stage started; zero if it has not.
	StartTime time.Time
	// EndTime is when its Exit Condition was met; zero while it runs.
	EndTime time.Time
	// Attacks is the number of completed Attacks started in the Stage, Ramp
	// and Steady together: the number an Exit Condition on Attacks counts.
	Attacks uint64
	// Ramp is the Ramp segment; nil if the Stage has no Ramp or has not
	// started.
	Ramp *SegmentReport
	// Steady is the Steady segment, where the main figures of a Stage come
	// from; nil until the Steady part starts, and for good if the Stage
	// ended during its Ramp.
	Steady *SegmentReport
	// Thresholds has the verdict of every Threshold that applies to the
	// Stage, those of the Plan first. They are judged once the Steady
	// segment is final, and undecided until then.
	Thresholds []ThresholdResult
}

// Phase tells the Ramp and the Steady segment of a Stage apart.
type Phase int

const (
	// PhaseRamp is the segment where the load moves to the Stage's target.
	PhaseRamp Phase = iota + 1
	// PhaseSteady is the segment where the load holds at the target.
	PhaseSteady
)

func (p Phase) String() string {
	switch p {
	case PhaseRamp:
		return "ramp"
	case PhaseSteady:
		return "steady"
	}
	return "unknown"
}

// SegmentReport aggregates the Attacks started in one segment of a Stage.
// Results belong to the segment their Attack started in, even when they
// complete after it ended.
type SegmentReport struct {
	// Stage is the index of the Stage in the Plan.
	Stage int
	Phase Phase
	// StartTime and EndTime bound the segment; EndTime is zero while it is
	// open.
	StartTime time.Time
	EndTime   time.Time
	// Final means every Worker reported that no more data follows for the
	// segment, or the Controller stopped waiting for them: its figures will
	// not change.
	Final bool
	// MissingWorkers are the indexes of the Workers that had not finished
	// the segment when the Controller stopped waiting for them (see
	// WithFinalizeTimeout); their later data is not counted.
	MissingWorkers []int
	// Total adds up the Attackers.
	Total TotalReport
	// Attackers has one row per Attacker of the Mix, in Mix order.
	Attackers []AttackerReport
	// Dropped counts the Attacks planned but not started; nil under the
	// Closed Model.
	Dropped *Dropped
}

// Dropped counts the Open Model Attacks of a segment that were planned but
// not started, by reason. They are not Failures and count neither towards
// Throughput nor towards Failure Ratio. Dropping happens before an Attacker
// is picked from the Mix, so there is no split by Attacker.
type Dropped struct {
	// Planned is how many Attacks were planned in the segment: started
	// or Dropped.
	Planned uint64
	// Total is NoVirtualUser + Late.
	Total uint64
	// Ratio is Total / Planned, or 0 when nothing was planned.
	Ratio float64
	// NoVirtualUser counts the Attacks Dropped because no Virtual User was
	// free and the maximum were busy: the system under test is slow.
	NoVirtualUser uint64
	// Late counts the Attacks Dropped because the Worker reached their
	// planned moment too late: the load generator is slow.
	Late uint64
}

func droppedOf(c openCounts) *Dropped {
	d := &Dropped{Planned: c.planned, NoVirtualUser: c.noVirtualUser, Late: c.late, Total: c.noVirtualUser + c.late}
	if d.Planned > 0 {
		d.Ratio = float64(d.Total) / float64(d.Planned)
	}
	return d
}

// TotalReport is the row that adds up all Attackers.
type TotalReport struct {
	// Attacks is the number of completed Attacks, successful or not.
	Attacks uint64
	// Failures is the number of Attacks that returned an error.
	Failures uint64
	// FailureRatio is Failures / Attacks, or 0 when there was no Attack.
	FailureRatio float64
	// Throughput is completed Attacks per second over the time span of the
	// row's scope, successful or not.
	Throughput float64
	// Skipped is the number of Attacks that returned ErrSkip; they count
	// nowhere else.
	Skipped uint64
	// Cancelled is the number of Attacks cancelled before they completed,
	// because the Run was aborted or their segment's finalization wait ran
	// out. They count nowhere else.
	Cancelled uint64
}

// AttackerReport is the row of one Attacker.
type AttackerReport struct {
	Name string
	// Attacks is the number of completed Attacks, successful or not.
	Attacks uint64
	// Failures is the number of Attacks that returned an error.
	Failures uint64
	// FailureRatio is Failures / Attacks, or 0 when there was no Attack.
	FailureRatio float64
	// Throughput is completed Attacks per second over the time span of the
	// row's scope, successful or not.
	Throughput float64
	// Skipped is the number of Attacks that returned ErrSkip; they count
	// nowhere else.
	Skipped uint64
	// ServiceTime is the distribution of the Service Time of the
	// successful Attacks: the main figures of the row.
	ServiceTime *Distribution
	// FailureServiceTime is the distribution of the Service Time of the
	// Failures; nil if there was none. Merge it with ServiceTime for the
	// distribution of all Attacks.
	FailureServiceTime *Distribution
	// ResponseTime is the distribution of the Response Time of the
	// successful Attacks, measured from their planned moment; the main
	// figure under the Open Model. It is nil under the Closed Model, where
	// it equals ServiceTime; in a row adding up Stages of both models, the
	// Closed Model Attacks contribute their Service Time.
	ResponseTime *Distribution
	// Cancelled is the number of Attacks cancelled before they completed,
	// because the Run was aborted or their segment's finalization wait ran
	// out. They count nowhere else.
	Cancelled uint64
	// FailureCategories counts the Failures by category, most frequent
	// first.
	FailureCategories []FailureCategory
	// Steps has one row per Step name of the Attacker, by name, with
	// "(other)" last.
	Steps []StepReport
	// Metrics has one entry per custom metric of the Attacker, by name.
	Metrics []MetricReport
}

// StepReport is the row of one Step under its Attacker. Steps have no
// Throughput or Failure Ratio: those are about Attacks only.
type StepReport struct {
	Name string
	// Count is how many times the Step completed.
	Count uint64
	// Failures is how many times its function returned an error.
	Failures uint64
	// ServiceTime is the distribution of the successful executions.
	ServiceTime *Distribution
	// FailureServiceTime is the distribution of the failed executions; nil
	// if there was none.
	FailureServiceTime *Distribution
}

// FailureCategory is the number of Failures in one category.
type FailureCategory struct {
	Name  string
	Count uint64
}

// MetricKind tells the two kinds of custom metrics apart.
type MetricKind int

const (
	// MetricCount is a counter fed by Count.
	MetricCount MetricKind = iota + 1
	// MetricObserve is a distribution fed by Observe.
	MetricObserve
)

func (k MetricKind) String() string {
	switch k {
	case MetricCount:
		return "count"
	case MetricObserve:
		return "observe"
	}
	return "unknown"
}

// MetricReport is one custom metric of an Attacker.
type MetricReport struct {
	Name string
	Kind MetricKind
	// Total is the sum of a counter.
	Total int64
	// Rate is Total per second over the time span of the row's scope.
	Rate float64
	// Values is the distribution of an observed metric; nil for a counter.
	Values *ValueDistribution
}

// TimePoint holds the figures of one report period: the Results that
// completed during it, whatever segment they belong to. It keeps computed
// numbers only, no distributions.
type TimePoint struct {
	// Time is when the Controller cut the point: the end of the period.
	Time time.Time
	// Interval is the length of the period.
	Interval time.Duration
	// Stage is the index of the Stage that was running when the point was
	// cut; the last Stage once the Run ended.
	Stage int
	// Workers is the number of Workers online when the point was cut.
	Workers int
	// Level is the target level of the load of Stage when the point was
	// cut, following its Ramp: a Concurrency under the Closed Model, an
	// Arrival Rate under the Open one. Once the Stage ended, it is the level
	// the Stage ended with.
	Level float64
	// Attackers has one row per Attacker of the Mix, in Mix order.
	Attackers []AttackerPoint
	// StartLag is the Start Lag of the Open Model Attacks that started
	// during the period; zero when none did.
	StartLag StartLag
	// Dropped is the number of Open Model Attacks reported Dropped during
	// the period, for any reason.
	Dropped uint64
}

// StartLag summarizes how much later than planned Open Model Attacks
// started.
type StartLag struct {
	Max  time.Duration
	Mean time.Duration
}

// AttackerPoint is the row of one Attacker in a TimePoint.
type AttackerPoint struct {
	Name     string
	Attacks  uint64
	Failures uint64
	// Throughput is Attacks per second over the period.
	Throughput float64
	// Quantiles of the duration of the successful Attacks, one per
	// configured quantile (see WithQuantiles): the Response Time under the
	// Open Model, the Service Time under the Closed one.
	Quantiles []QuantileValue
	// Max is the longest of those durations.
	Max time.Duration
	// Skipped is the number of Attacks that returned ErrSkip.
	Skipped uint64
	// Steps has one row per Step name that completed during the period.
	Steps []StepPoint
	// Metrics has one entry per custom metric recorded during the period.
	Metrics []MetricPoint
}

// StepPoint is the row of one Step in a TimePoint.
type StepPoint struct {
	Name     string
	Count    uint64
	Failures uint64
	// Quantiles of the Service Time of the successful executions.
	Quantiles []QuantileValue
	// Max is the longest Service Time of the successful executions.
	Max time.Duration
}

// MetricPoint is one custom metric in a TimePoint.
type MetricPoint struct {
	Name string
	Kind MetricKind
	// Total and Rate are the sum of a counter over the period and that sum
	// per second.
	Total int64
	Rate  float64
	// Count, Quantiles and Max describe the values of an observed metric.
	Count     uint64
	Quantiles []ValueQuantile
	Max       float64
}

// ValueQuantile is the value of one quantile of a custom metric.
type ValueQuantile struct {
	Quantile float64
	Value    float64
}

// Quantile returns the value of quantile q if the point carries it.
func (p AttackerPoint) Quantile(q float64) (time.Duration, bool) {
	for _, v := range p.Quantiles {
		if v.Quantile == q {
			return v.Value, true
		}
	}
	return 0, false
}

// QuantileValue is the value of one quantile, for example p99 is Quantile
// 0.99.
type QuantileValue struct {
	Quantile float64
	Value    time.Duration
}

// rowOf turns the statistics of an Attacker and of its Steps into its row
// over a span of seconds.
func rowOf(name string, st *attackStats, steps map[string]*attackStats, seconds float64) AttackerReport {
	row := AttackerReport{
		Name:        name,
		Attacks:     st.attacks,
		Failures:    st.failures,
		Skipped:     st.skipped,
		Cancelled:   st.cancelled,
		ServiceTime: st.service.clone(),
	}
	if st.failed != nil {
		row.FailureServiceTime = st.failed.clone()
	}
	if st.response != nil {
		row.ResponseTime = st.response.clone()
	}
	if st.attacks > 0 {
		row.FailureRatio = float64(st.failures) / float64(st.attacks)
	}
	if seconds > 0 {
		row.Throughput = float64(st.attacks) / seconds
	}
	for cat, n := range st.categories {
		row.FailureCategories = append(row.FailureCategories, FailureCategory{Name: cat, Count: n})
	}
	slices.SortFunc(row.FailureCategories, func(a, b FailureCategory) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	for _, step := range sortedNames(steps) {
		s := steps[step]
		sr := StepReport{Name: step, Count: s.attacks, Failures: s.failures, ServiceTime: s.service.clone()}
		if s.failed != nil {
			sr.FailureServiceTime = s.failed.clone()
		}
		row.Steps = append(row.Steps, sr)
	}
	for metric, n := range st.counters {
		m := MetricReport{Name: metric, Kind: MetricCount, Total: n}
		if seconds > 0 {
			m.Rate = float64(n) / seconds
		}
		row.Metrics = append(row.Metrics, m)
	}
	for metric, d := range st.observed {
		row.Metrics = append(row.Metrics, MetricReport{Name: metric, Kind: MetricObserve, Values: d.clone()})
	}
	slices.SortFunc(row.Metrics, func(a, b MetricReport) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	return row
}

// setQuantiles tells every distribution of the row which quantiles the Run
// was configured with.
func (row *AttackerReport) setQuantiles(qs []float64) {
	for _, d := range []*Distribution{row.ServiceTime, row.FailureServiceTime, row.ResponseTime} {
		if d != nil {
			d.quantiles = qs
		}
	}
	for _, s := range row.Steps {
		for _, d := range []*Distribution{s.ServiceTime, s.FailureServiceTime} {
			if d != nil {
				d.quantiles = qs
			}
		}
	}
	for _, m := range row.Metrics {
		if m.Values != nil {
			m.Values.quantiles = qs
		}
	}
}

// sortedNames returns the keys of m by name, with OtherName last.
func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	slices.SortFunc(names, func(a, b string) int {
		if (a == OtherName) != (b == OtherName) {
			if a == OtherName {
				return 1
			}
			return -1
		}
		return cmp.Compare(a, b)
	})
	return names
}

// totalOf adds up Attacker rows.
func totalOf(rows []AttackerReport, seconds float64) TotalReport {
	var t TotalReport
	for _, r := range rows {
		t.Attacks += r.Attacks
		t.Failures += r.Failures
		t.Cancelled += r.Cancelled
		t.Skipped += r.Skipped
	}
	if t.Attacks > 0 {
		t.FailureRatio = float64(t.Failures) / float64(t.Attacks)
	}
	if seconds > 0 {
		t.Throughput = float64(t.Attacks) / seconds
	}
	return t
}
