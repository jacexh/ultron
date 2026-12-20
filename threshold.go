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
	// ThresholdQuantile: a quantile of the Response Time of the successful
	// Attacks is at most a limit. Under the Closed Model the Response Time
	// is the Service Time.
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
	Attacker string
	Kind     ThresholdKind
	// Quantile is the quantile checked by ThresholdQuantile, in (0, 1].
	Quantile float64
	// Duration is the limit of ThresholdQuantile.
	Duration time.Duration
	// Value is the limit of ThresholdFailureRatio and ThresholdDroppedRatio
	// (a ratio in [0, 1]) and of ThresholdThroughput (Attacks per second).
	Value float64
	// Name names a ThresholdCustom.
	Name string
	// AbortOnFail aborts the Run as soon as the Threshold is not met; see
	// Threshold.AbortOnFail.
	AbortOnFail bool
}

// ThresholdTarget is what a Threshold checks: one Attacker or all of them.
type ThresholdTarget struct {
	attacker string
}

// For targets the row of the Attacker with the given name.
func For(attacker string) ThresholdTarget { return ThresholdTarget{attacker: attacker} }

// ForAll targets all Attackers together.
func ForAll() ThresholdTarget { return ThresholdTarget{} }

// DurationCondition is a quantile of the Response Time of the successful
// Attacks, waiting for its limit.
type DurationCondition struct {
	spec ThresholdSpec
}

// Quantile checks quantile q, in (0, 1], of the Response Time of the
// successful Attacks; under the Closed Model it is the Service Time.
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

// String words the Threshold as the Web interface does, for example "login
// p99 at most 200 ms" or "failure ratio at most 1%".
func (t Threshold) String() string {
	s := t.spec
	who := ""
	if s.Attacker != "" {
		who = s.Attacker + " "
	}
	switch s.Kind {
	case ThresholdQuantile:
		return who + quantileLabel(s.Quantile) + " at most " + responseTimeWords(s.Duration)
	case ThresholdFailureRatio:
		return who + "failure ratio at most " + percentWords(s.Value)
	case ThresholdThroughput:
		return who + "throughput at least " + rateWords(s.Value)
	case ThresholdDroppedRatio:
		return "dropped ratio at most " + percentWords(s.Value)
	case ThresholdNoWarnings:
		return "no warnings"
	case ThresholdCustom:
		return s.Name
	}
	return string(s.Kind)
}

// The words of the figures of a Threshold. They are those of the Web
// interface (web/src/lib/format.ts and run.ts): keep them in step.

// quantileLabel is "p99" for 0.99, "p99.9" for 0.999.
func quantileLabel(q float64) string {
	return "p" + strconv.FormatFloat(math.Round(q*1e6)/1e4, 'f', -1, 64)
}

// responseTimeWords is 0.42 ms, 3.4 ms, 132 ms, 1 s or 1.29 s.
func responseTimeWords(d time.Duration) string {
	if d >= time.Second {
		return strconv.FormatFloat(math.Round(d.Seconds()*100)/100, 'f', -1, 64) + " s"
	}
	ms := float64(d) / float64(time.Millisecond)
	switch {
	case ms == 0:
		return "0 ms"
	case ms < 1:
		return strconv.FormatFloat(ms, 'f', 2, 64) + " ms"
	case ms < 10:
		return strconv.FormatFloat(ms, 'f', 1, 64) + " ms"
	}
	return strconv.FormatFloat(math.Round(ms), 'f', 0, 64) + " ms"
}

// percentWords is a ratio as a percentage to three decimals at most: 1.25%.
func percentWords(r float64) string {
	return strconv.FormatFloat(math.Round(r*1e5)/1e3, 'f', -1, 64) + "%"
}

// rateWords is a rate per second: 0.5/s, 137/s, 1,500/s.
func rateWords(r float64) string {
	if r < 10 {
		return strconv.FormatFloat(math.Round(r*10)/10, 'f', -1, 64) + "/s"
	}
	digits := strconv.FormatFloat(math.Round(r), 'f', 0, 64)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits + "/s"
}

// observedWords is the value a Threshold was checked against, in the words
// of its limit; empty when there is none.
func observedWords(r ThresholdResult) string {
	if r.Observed == nil {
		return ""
	}
	v := *r.Observed
	switch r.Spec.Kind {
	case ThresholdQuantile:
		return responseTimeWords(time.Duration(v))
	case ThresholdFailureRatio, ThresholdDroppedRatio:
		return percentWords(v)
	case ThresholdThroughput:
		return rateWords(v)
	case ThresholdNoWarnings:
		if v == 1 {
			return "1 warning"
		}
		return strconv.FormatFloat(v, 'f', 0, 64) + " warnings"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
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
