package ultron

import "time"

// Report is the aggregated result of a Run. A Report taken while the Run is
// in progress has the same structure as the final one; its open segments
// are not Final yet.
type Report struct {
	// Plan is the name of the Plan that ran.
	Plan string
	// StartTime is when the load started.
	StartTime time.Time
	// EndTime is when the last Stage's Exit Condition was met, or when the
	// Run was aborted; zero while the Run is in progress. Attacks in
	// progress at that moment are still completed and counted, unless the
	// Run was aborted: then they are cancelled and only counted as such.
	EndTime time.Time
	// EndReason says why the Run ended; empty while it is in progress.
	EndReason EndReason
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
)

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
	// segment: its figures will not change.
	Final bool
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
	// ServiceTime is the distribution of the Service Time of the
	// successful Attacks.
	ServiceTime *Distribution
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
}

// TimePoint holds the figures of one report period: the Results that
// completed during it, whatever segment they belong to. It keeps computed
// numbers only, no distributions.
type TimePoint struct {
	// Time is when the Controller cut the point: the end of the period.
	Time time.Time
	// Interval is the length of the period.
	Interval time.Duration
	// Attackers has one row per Attacker of the Mix, in Mix order.
	Attackers []AttackerPoint
	// StartLag is the Start Lag of the Open Model Attacks that started
	// during the period; zero when none did.
	StartLag StartLag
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

// rowOf turns aggregated statistics into an Attacker row over a span of
// seconds.
func rowOf(name string, st *attackStats, seconds float64) AttackerReport {
	row := AttackerReport{
		Name:        name,
		Attacks:     st.attacks,
		Failures:    st.failures,
		Cancelled:   st.cancelled,
		ServiceTime: st.service.clone(),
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
	return row
}

// totalOf adds up Attacker rows.
func totalOf(rows []AttackerReport, seconds float64) TotalReport {
	var t TotalReport
	for _, r := range rows {
		t.Attacks += r.Attacks
		t.Failures += r.Failures
		t.Cancelled += r.Cancelled
	}
	if t.Attacks > 0 {
		t.FailureRatio = float64(t.Failures) / float64(t.Attacks)
	}
	if seconds > 0 {
		t.Throughput = float64(t.Attacks) / seconds
	}
	return t
}
