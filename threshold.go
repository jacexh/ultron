package ultron

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"
)

// Threshold is a pass or fail condition on the Steady segment of a Stage.
// Attached to a Plan (see Plan.Threshold), it must be met by the Steady
// segment of every Stage; attached to a Stage (see Stage.Thresholds), by that
// Stage's only. Ramp segments are never judged.
//
// Build one with For or ForAll, NoWarnings or Custom.
type Threshold struct {
	spec   ThresholdSpec
	custom func(*SegmentReport) bool
}

// ThresholdKind tells the conditions a Threshold can check apart.
type ThresholdKind string

const (
	// ThresholdQuantile: a quantile of the duration of the successful
	// Attacks is at most a limit. The duration is the Response Time under
	// the Open Model and the Service Time under the Closed Model.
	ThresholdQuantile ThresholdKind = "quantile"
	// ThresholdFailureRatio: the Failure Ratio is at most a limit.
	ThresholdFailureRatio ThresholdKind = "failure_ratio"
	// ThresholdThroughput: the Throughput is at least a limit.
	ThresholdThroughput ThresholdKind = "throughput"
	// ThresholdDroppedRatio: the share of the planned Open Model Attacks
	// that were Dropped is at most a limit. A Closed Model segment drops
	// nothing and always meets it.
	ThresholdDroppedRatio ThresholdKind = "dropped_ratio"
	// ThresholdNoWarnings: the Run has raised no warning.
	ThresholdNoWarnings ThresholdKind = "no_warnings"
	// ThresholdCustom: a Go function decides; see Custom.
	ThresholdCustom ThresholdKind = "custom"
)

// ThresholdSpec describes a Threshold as plain data, so that a built-in one
// can be told apart, encoded and built back (see ThresholdSpec.Threshold).
type ThresholdSpec struct {
	// Attacker is the Attacker whose row is checked; empty means all of
	// them together.
	Attacker string        `json:"attacker,omitempty"`
	Kind     ThresholdKind `json:"kind"`
	// Quantile is the quantile checked by ThresholdQuantile, in (0, 1].
	Quantile float64 `json:"quantile,omitempty"`
	// Duration is the limit of ThresholdQuantile.
	Duration time.Duration `json:"duration,omitempty"`
	// Value is the limit of ThresholdFailureRatio and ThresholdDroppedRatio
	// (a ratio in [0, 1]) and of ThresholdThroughput (Attacks per second).
	Value float64 `json:"value,omitempty"`
	// Name names a ThresholdCustom.
	Name string `json:"name,omitempty"`
	// AbortOnFail aborts the Run as soon as the Threshold is not met; see
	// Threshold.AbortOnFail.
	AbortOnFail bool `json:"abort_on_fail,omitempty"`
}

// ThresholdTarget is what a Threshold checks: one Attacker or all of them.
type ThresholdTarget struct {
	attacker string
}

// For targets the row of the Attacker with the given name.
func For(attacker string) ThresholdTarget { return ThresholdTarget{attacker: attacker} }

// ForAll targets all Attackers together.
func ForAll() ThresholdTarget { return ThresholdTarget{} }

// DurationCondition is a quantile of the duration of the successful Attacks,
// waiting for its limit.
type DurationCondition struct {
	spec ThresholdSpec
}

// Quantile checks quantile q, in (0, 1], of the duration of the successful
// Attacks: the Response Time under the Open Model, the Service Time under
// the Closed one.
func (t ThresholdTarget) Quantile(q float64) DurationCondition {
	return DurationCondition{ThresholdSpec{Attacker: t.attacker, Kind: ThresholdQuantile, Quantile: q}}
}

// P50 is Quantile(0.5).
func (t ThresholdTarget) P50() DurationCondition { return t.Quantile(0.5) }

// P90 is Quantile(0.9).
func (t ThresholdTarget) P90() DurationCondition { return t.Quantile(0.9) }

// P95 is Quantile(0.95).
func (t ThresholdTarget) P95() DurationCondition { return t.Quantile(0.95) }

// P99 is Quantile(0.99).
func (t ThresholdTarget) P99() DurationCondition { return t.Quantile(0.99) }

// P999 is Quantile(0.999).
func (t ThresholdTarget) P999() DurationCondition { return t.Quantile(0.999) }

// AtMost is met when the quantile is not above d.
func (c DurationCondition) AtMost(d time.Duration) Threshold {
	c.spec.Duration = d
	return Threshold{spec: c.spec}
}

// RatioCondition is a ratio waiting for its limit.
type RatioCondition struct {
	spec ThresholdSpec
}

// FailureRatio checks the Failure Ratio.
func (t ThresholdTarget) FailureRatio() RatioCondition {
	return RatioCondition{ThresholdSpec{Attacker: t.attacker, Kind: ThresholdFailureRatio}}
}

// DroppedRatio checks the share of the planned Open Model Attacks that were
// Dropped. Attacks are Dropped before an Attacker is picked, so it only
// applies to ForAll.
func (t ThresholdTarget) DroppedRatio() RatioCondition {
	return RatioCondition{ThresholdSpec{Attacker: t.attacker, Kind: ThresholdDroppedRatio}}
}

// AtMost is met when the ratio is not above r.
func (c RatioCondition) AtMost(r float64) Threshold {
	c.spec.Value = r
	return Threshold{spec: c.spec}
}

// RateCondition is a rate waiting for its limit.
type RateCondition struct {
	spec ThresholdSpec
}

// Throughput checks the completed Attacks per second over the segment.
func (t ThresholdTarget) Throughput() RateCondition {
	return RateCondition{ThresholdSpec{Attacker: t.attacker, Kind: ThresholdThroughput}}
}

// AtLeast is met when the rate is not below r per second.
func (c RateCondition) AtLeast(r float64) Threshold {
	c.spec.Value = r
	return Threshold{spec: c.spec}
}

// NoWarnings is met while the Run has raised no warning (see EventWarning):
// a Stage meets it if no warning was raised by the time its Steady segment
// was final.
func NoWarnings() Threshold {
	return Threshold{spec: ThresholdSpec{Kind: ThresholdNoWarnings}}
}

// Custom is met when pass returns true for the statistics of the segment. It
// exists in Go code only: a Plan submitted over REST or the Web interface
// can use the built-in conditions only.
func Custom(name string, pass func(segment *SegmentReport) bool) Threshold {
	return Threshold{spec: ThresholdSpec{Kind: ThresholdCustom, Name: name}, custom: pass}
}

// AbortOnFail returns the Threshold set to abort the Run as soon as it is not
// met. The Controller then checks it once per report period, on the data of
// the running Stage's Steady segment so far, except during the first ten
// seconds of the segment (see WithThresholdGracePeriod). The Report's
// EndReason is then EndThresholdFailed, and EndDetail names the Threshold.
func (t Threshold) AbortOnFail() Threshold {
	t.spec.AbortOnFail = true
	return t
}

// Spec describes the Threshold.
func (t Threshold) Spec() ThresholdSpec { return t.spec }

// Threshold builds the built-in Threshold s describes. It rejects a custom
// one, which only Go code can build, and an invalid one.
func (s ThresholdSpec) Threshold() (Threshold, error) {
	if s.Kind == ThresholdCustom {
		return Threshold{}, fmt.Errorf("ultron: threshold %q: a custom Threshold can only be built in Go code", s.Name)
	}
	t := Threshold{spec: s}
	return t, t.validate()
}

// String names the Threshold, for example "login p99 <= 200ms".
func (t Threshold) String() string {
	s := t.spec
	target := s.Attacker
	if target == "" {
		target = "all"
	}
	switch s.Kind {
	case ThresholdQuantile:
		return fmt.Sprintf("%s %s <= %v", target, quantileName(s.Quantile), s.Duration)
	case ThresholdFailureRatio:
		return fmt.Sprintf("%s failure ratio <= %v", target, s.Value)
	case ThresholdThroughput:
		return fmt.Sprintf("%s throughput >= %v/s", target, s.Value)
	case ThresholdDroppedRatio:
		return fmt.Sprintf("dropped ratio <= %v", s.Value)
	case ThresholdNoWarnings:
		return "no warnings"
	case ThresholdCustom:
		return s.Name
	}
	return string(s.Kind)
}

// quantileName is "p99" for 0.99, "p99.9" for 0.999.
func quantileName(q float64) string {
	return "p" + strconv.FormatFloat(math.Round(q*1e6)/1e4, 'f', -1, 64)
}

func (t Threshold) validate() error {
	s := t.spec
	fail := func(format string, args ...any) error {
		return fmt.Errorf("ultron: threshold %q: %s", t.String(), fmt.Sprintf(format, args...))
	}
	badValue := math.IsNaN(s.Value) || math.IsInf(s.Value, 0) || s.Value < 0
	switch s.Kind {
	case ThresholdQuantile:
		if !(s.Quantile > 0 && s.Quantile <= 1) {
			return fail("the quantile must be in (0, 1], got %v", s.Quantile)
		}
		if s.Duration < 0 {
			return fail("the limit must not be negative, got %v", s.Duration)
		}
	case ThresholdFailureRatio, ThresholdDroppedRatio:
		if badValue || s.Value > 1 {
			return fail("the limit must be a ratio in [0, 1], got %v", s.Value)
		}
		if s.Kind == ThresholdDroppedRatio && s.Attacker != "" {
			return fail("Attacks are Dropped before an Attacker is picked; use ForAll")
		}
	case ThresholdThroughput:
		if badValue {
			return fail("the limit must be a finite, non-negative rate, got %v", s.Value)
		}
	case ThresholdNoWarnings:
	case ThresholdCustom:
		if t.custom == nil {
			return fail("no function")
		}
	default:
		return errors.New("ultron: a Threshold must be built with For, ForAll, NoWarnings or Custom")
	}
	return nil
}

// Verdict is the outcome of a Threshold, or of a whole Run.
type Verdict string

const (
	// VerdictPassed means the Threshold was met, or for a Run that it
	// completed and every Threshold was met.
	VerdictPassed Verdict = "passed"
	// VerdictFailed means the Threshold was not met, or for a Run that it
	// did not pass.
	VerdictFailed Verdict = "failed"
	// VerdictUndecided means the Threshold could not be judged: the
	// segment is not final (yet), or the Stage ended before its Ramp did and
	// has no Steady segment. For a Run, that it is in progress.
	VerdictUndecided Verdict = "undecided"
)

// ThresholdResult is the verdict of one Threshold on one Stage.
type ThresholdResult struct {
	// Threshold names the Threshold (see Threshold.String).
	Threshold string
	Spec      ThresholdSpec
	Verdict   Verdict
	// Observed is the value checked, for example "212ms"; empty when
	// undecided and for custom Thresholds.
	Observed string
}

// thresholdsOf returns the Thresholds that apply to Stage i: the Plan's,
// then the Stage's own.
func (p *Plan) thresholdsOf(i int) []Threshold {
	return append(append([]Threshold(nil), p.thresholds...), p.stages[i].Thresholds...)
}

// judge checks t against a segment of a Stage under Load Model m; warnings
// is the number of warnings raised so far.
func (t Threshold) judge(seg *SegmentReport, m LoadModel, warnings int) ThresholdResult {
	res := ThresholdResult{Threshold: t.String(), Spec: t.spec, Verdict: VerdictFailed}
	passed := false
	s := t.spec
	switch s.Kind {
	case ThresholdQuantile:
		d := durationsOf(seg, s.Attacker, m).Quantile(s.Quantile)
		res.Observed, passed = d.String(), d <= s.Duration
	case ThresholdFailureRatio:
		r := seg.Total.FailureRatio
		if s.Attacker != "" {
			r = rowNamed(seg, s.Attacker).FailureRatio
		}
		res.Observed, passed = strconv.FormatFloat(r, 'g', 6, 64), r <= s.Value
	case ThresholdThroughput:
		r := seg.Total.Throughput
		if s.Attacker != "" {
			r = rowNamed(seg, s.Attacker).Throughput
		}
		res.Observed, passed = strconv.FormatFloat(r, 'g', 6, 64)+"/s", r >= s.Value
	case ThresholdDroppedRatio:
		r := 0.0
		if seg.Dropped != nil {
			r = seg.Dropped.Ratio
		}
		res.Observed, passed = strconv.FormatFloat(r, 'g', 6, 64), r <= s.Value
	case ThresholdNoWarnings:
		res.Observed, passed = strconv.Itoa(warnings)+" warnings", warnings == 0
	case ThresholdCustom:
		passed = t.custom(seg)
	}
	if passed {
		res.Verdict = VerdictPassed
	}
	return res
}

// durationsOf returns the distribution of the durations of the successful
// Attacks of attacker (all when empty) in seg: the Response Time under the
// Open Model, the Service Time under the Closed one.
func durationsOf(seg *SegmentReport, attacker string, m LoadModel) *Distribution {
	_, open := m.(OpenModel)
	out := newDistribution()
	for _, row := range seg.Attackers {
		if attacker != "" && row.Name != attacker {
			continue
		}
		if open && row.ResponseTime != nil {
			out.merge(row.ResponseTime)
		} else if !open {
			out.merge(row.ServiceTime)
		}
	}
	return out
}

func rowNamed(seg *SegmentReport, name string) AttackerReport {
	for _, row := range seg.Attackers {
		if row.Name == name {
			return row
		}
	}
	return AttackerReport{Name: name}
}

// undecided returns the undecided verdicts of ts.
func undecided(ts []Threshold) []ThresholdResult {
	out := make([]ThresholdResult, 0, len(ts))
	for _, t := range ts {
		out = append(out, ThresholdResult{Threshold: t.String(), Spec: t.spec, Verdict: VerdictUndecided})
	}
	return out
}

// ExitCode turns the outcome of Run into a process exit code for CI:
//
//   - 0: the Run completed and every Threshold was met;
//   - 1: a Threshold was not met or could not be judged, including when a
//     Threshold aborted the Run;
//   - 2: the Run was stopped by the user, or could not run or complete for
//     any other reason.
func ExitCode(report *Report, err error) int {
	switch {
	case report != nil && report.EndReason == EndThresholdFailed:
		return 1
	case err != nil || report == nil:
		return 2
	case report.EndReason != EndCompleted:
		return 2
	case report.Verdict != VerdictPassed:
		return 1
	}
	return 0
}

// judgeStage judges the Thresholds of Stage i on its final Steady segment.
func (r *runState) judgeStage(i int, now time.Time) {
	st := r.stages[i]
	ts := r.plan.thresholdsOf(i)
	seg := r.segmentReport(i, PhaseSteady, now)
	if seg == nil || (!st.end.IsZero() && st.end.Before(st.start.Add(rampOf(st.stage.Load)))) {
		// The Stage ended during its Ramp: there is no Steady segment.
		st.verdicts = undecided(ts)
		return
	}
	st.verdicts = make([]ThresholdResult, 0, len(ts))
	for _, t := range ts {
		st.verdicts = append(st.verdicts, t.judge(seg, st.stage.Load, r.warnings()))
	}
}

// stageVerdicts returns the verdicts of the Thresholds of Stage i.
func (r *runState) stageVerdicts(i int) []ThresholdResult {
	if v := r.stages[i].verdicts; v != nil {
		return append([]ThresholdResult(nil), v...)
	}
	return undecided(r.plan.thresholdsOf(i))
}

// warnings counts the warnings raised so far.
func (r *runState) warnings() int {
	n := 0
	for _, e := range r.events {
		if e.Kind == EventWarning {
			n++
		}
	}
	return n
}

// runVerdict is the conclusion of the Run of rep.
func runVerdict(rep *Report) Verdict {
	switch rep.EndReason {
	case "":
		return VerdictUndecided
	case EndCompleted:
	default:
		return VerdictFailed
	}
	for _, st := range rep.Stages {
		for _, v := range st.Thresholds {
			if v.Verdict != VerdictPassed {
				return VerdictFailed
			}
		}
	}
	return VerdictPassed
}

// abortOnFail checks the Thresholds of the running Stage set to AbortOnFail
// on its Steady segment so far, unless the segment started less than grace
// ago. When one is not met, it records it as the reason the Run ends and
// returns true.
func (r *runState) abortOnFail(now time.Time, grace time.Duration) bool {
	st := r.runningStage()
	if st == nil || now.Sub(st.start.Add(rampOf(st.stage.Load))) < grace {
		return false
	}
	var seg *SegmentReport
	for _, t := range r.plan.thresholdsOf(r.current) {
		if !t.spec.AbortOnFail {
			continue
		}
		if seg == nil {
			if seg = r.segmentReport(r.current, PhaseSteady, now); seg == nil {
				return false
			}
		}
		if res := t.judge(seg, st.stage.Load, r.warnings()); res.Verdict == VerdictFailed {
			r.endReason = EndThresholdFailed
			r.endDetail = fmt.Sprintf("threshold %q was not met on stage %d", res.Threshold, r.current)
			if res.Observed != "" {
				r.endDetail += ": observed " + res.Observed
			}
			return true
		}
	}
	return false
}

// validateTargets rejects a Threshold aimed at an Attacker that is not one of
// names, the Attackers of the Mix.
func (p *Plan) validateTargets(names []string) error {
	check := func(ts []Threshold) error {
		for _, t := range ts {
			if a := t.spec.Attacker; a != "" && !slices.Contains(names, a) {
				return fmt.Errorf("ultron: threshold %q: the Mix has no Attacker named %q", t.String(), a)
			}
		}
		return nil
	}
	if err := check(p.thresholds); err != nil {
		return fmt.Errorf("%w (plan %q)", err, p.name)
	}
	for i, s := range p.stages {
		if err := check(s.Thresholds); err != nil {
			return fmt.Errorf("ultron: stage %d of plan %q: %w", i, p.name, err)
		}
	}
	return nil
}
