package ultron

import (
	"fmt"
	"time"
)

// Judging the Thresholds: the verdict of each on each Stage, the verdict of
// the Run and its exit code.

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
	// segment is not final (yet), the Stage ended before its Ramp did and
	// has no Steady segment, the Run was aborted during the Stage, or the
	// segment has nothing to judge it on (see Threshold). For a Run, that
	// it is in progress.
	VerdictUndecided Verdict = "undecided"
)

// ThresholdResult is the verdict of one Threshold on one Stage.
type ThresholdResult struct {
	// Threshold names the Threshold (see Threshold.String).
	Threshold string
	Spec      ThresholdSpec
	Verdict   Verdict
	// Observed is the value checked, in the unit of the limit: nanoseconds
	// for ThresholdQuantile, a ratio for ThresholdFailureRatio and
	// ThresholdDroppedRatio, Attacks per second for ThresholdThroughput, a
	// number of warnings for ThresholdNoWarnings. Nil when undecided and for
	// custom Thresholds.
	Observed *float64
}

// thresholdsOf returns the Thresholds that apply to Stage i: the Plan's,
// then the Stage's own.
func (p *Plan) thresholdsOf(i int) []Threshold {
	return append(append([]Threshold(nil), p.thresholds...), p.stages[i].Thresholds...)
}

// judge checks t against a segment of a Stage under Load Model m; warnings
// is the number of warnings raised so far.
//
// A Threshold on a value that nothing was observed of is undecided, not
// passed: a quantile without a successful Attack, a Failure ratio without a
// completed Attack, a Dropped ratio without a planned one. Otherwise a target
// that is down, or a load generator that Drops everything, would meet every
// limit on Response Time.
func (t Threshold) judge(seg *SegmentReport, m LoadModel, warnings int) ThresholdResult {
	res := ThresholdResult{Threshold: t.String(), Spec: t.spec, Verdict: VerdictFailed}
	var observed float64
	passed := false
	s := t.spec
	switch s.Kind {
	case ThresholdQuantile:
		times := responseTimesOf(seg, s.Attacker, m)
		if times.Count() == 0 {
			res.Verdict = VerdictUndecided
			return res
		}
		d := times.Quantile(s.Quantile)
		observed, passed = float64(d), d <= s.Duration
	case ThresholdFailureRatio:
		r, attacks := seg.Total.FailureRatio, seg.Total.Attacks
		if s.Attacker != "" {
			row := rowNamed(seg, s.Attacker)
			r, attacks = row.FailureRatio, row.Attacks
		}
		if attacks == 0 {
			res.Verdict = VerdictUndecided
			return res
		}
		observed, passed = r, r <= s.Value
	case ThresholdThroughput:
		r := seg.Total.Throughput
		if s.Attacker != "" {
			r = rowNamed(seg, s.Attacker).Throughput
		}
		observed, passed = r, r >= s.Value
	case ThresholdDroppedRatio:
		r := 0.0
		if seg.Dropped != nil {
			if seg.Dropped.Planned == 0 {
				res.Verdict = VerdictUndecided
				return res
			}
			r = seg.Dropped.Ratio
		}
		observed, passed = r, r <= s.Value
	case ThresholdNoWarnings:
		observed, passed = float64(warnings), warnings == 0
	case ThresholdCustom:
		passed = t.custom(seg)
	}
	if s.Kind != ThresholdCustom {
		res.Observed = &observed
	}
	if passed {
		res.Verdict = VerdictPassed
	}
	return res
}

// responseTimesOf returns the distribution of the Response Times of the
// successful Attacks of attacker (all when empty) in seg; under the Closed
// Model they are the Service Times.
func responseTimesOf(seg *SegmentReport, attacker string, m LoadModel) *Distribution {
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
// They stay undecided when the Stage ended during its Ramp, which leaves it
// without a Steady segment, or was interrupted by an abort.
func (r *runState) judgeStage(i int, now time.Time) {
	st := r.stages[i]
	ts := r.plan.thresholdsOf(i)
	seg := r.segmentReport(i, PhaseSteady, now)
	if seg == nil || st.interrupted || (!st.end.IsZero() && st.end.Before(st.start.Add(rampOf(st.stage.Load)))) {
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
			if o := observedWords(res); o != "" {
				r.endDetail += ": observed " + o
			}
			return true
		}
	}
	return false
}
