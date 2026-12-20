package ultron

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Plan is a complete load test made of ordered Stages.
type Plan struct {
	name          string
	stages        []Stage
	attackTimeout time.Duration
	thresholds    []Threshold
}

// Stage is one part of a Plan, defined by a Load Model and an Exit Condition.
type Stage struct {
	Load LoadModel
	Exit ExitCondition
	// Thresholds are judged on this Stage's Steady segment only, besides
	// those of the Plan (see Plan.Threshold).
	Thresholds []Threshold
}

// LoadModel describes how load is applied. The set is closed: it is either a
// ClosedModel or an OpenModel.
type LoadModel interface {
	isLoadModel()
}

// ClosedModel applies load with a number of concurrent Virtual Users; each
// Virtual User starts its next Attack only after the previous one completed.
type ClosedModel struct {
	// Concurrency is the number of active Virtual Users across the whole Mix
	// once the Ramp is over.
	Concurrency int
	// Ramp is how long the load takes to move linearly from the level the
	// previous Stage ended at (0 for the first Stage) to Concurrency. Virtual
	// Users are added or removed one at a time, evenly spread over the Ramp.
	// Zero means the Stage starts at Concurrency.
	Ramp time.Duration
	// ThinkTime is how long a Virtual User waits between two Attacks.
	ThinkTime time.Duration
}

func (ClosedModel) isLoadModel() {}

// OpenModel applies load at an Arrival Rate: Attacks start on a schedule,
// whether or not the earlier ones have completed, so how fast the system
// under test responds does not change how much load it gets.
//
// Attack n of a Stage (n = 0, 1, 2, ...) is planned for the moment the rate
// curve, Ramp included, has accumulated n Attacks: the first one starts with
// the Stage. When no Virtual User is free at that moment and MaxVirtualUsers
// are busy, or when the Worker is so late that the moment passed by more than
// the late tolerance (see WithLateTolerance), the Attack is Dropped.
type OpenModel struct {
	// ArrivalRate is how many Attacks start per second across the whole Mix
	// once the Ramp is over. It may be fractional and below 1.
	ArrivalRate float64
	// Ramp is how long the rate takes to move linearly from the rate the
	// previous Stage ended at (0 for the first Stage, or after a Closed
	// Model Stage) to ArrivalRate. Zero means the Stage starts at
	// ArrivalRate.
	Ramp time.Duration
	// MaxVirtualUsers caps how many Virtual Users can be running Attacks
	// of the Stage at once. Zero means 10 times ArrivalRate (at least 1),
	// enough for an average Service Time of 10 seconds; it does not follow
	// the Ramp. Journeys with long waits hold their Virtual User long and
	// may need more.
	MaxVirtualUsers int
}

func (OpenModel) isLoadModel() {}

// maxVirtualUsers is the cap on busy Virtual Users, the default applied.
func (m OpenModel) maxVirtualUsers() int {
	if m.MaxVirtualUsers > 0 {
		return m.MaxVirtualUsers
	}
	return max(int(math.Ceil(10*m.ArrivalRate)), 1)
}

// rampOf returns the Ramp of a Load Model.
func rampOf(m LoadModel) time.Duration {
	switch m := m.(type) {
	case ClosedModel:
		return m.Ramp
	case OpenModel:
		return m.Ramp
	}
	return 0
}

// ExitCondition ends a Stage: after a duration, after a number of completed
// Attacks, or whichever comes first when both are set. The zero value never
// ends the Stage, which runs until the user stops it.
type ExitCondition struct {
	duration time.Duration
	attacks  uint64
}

// ExitAfter ends the Stage once d has passed since the Stage started, Ramp
// included.
func ExitAfter(d time.Duration) ExitCondition {
	return ExitCondition{duration: max(d, 0)}
}

// ExitAfterAttacks ends the Stage once n Attacks started in it have
// completed, successful or not. The check is not exact: the actual number
// may exceed n by about the Attacks completed in one report period plus
// those in progress at that moment. The Report gives the actual number.
func ExitAfterAttacks(n uint64) ExitCondition {
	return ExitCondition{attacks: n}
}

// Or returns an Exit Condition that is met as soon as either e or o is. Where
// both set the same kind of condition, the one met first applies.
func (e ExitCondition) Or(o ExitCondition) ExitCondition {
	if o.duration > 0 && (e.duration == 0 || o.duration < e.duration) {
		e.duration = o.duration
	}
	if o.attacks > 0 && (e.attacks == 0 || o.attacks < e.attacks) {
		e.attacks = o.attacks
	}
	return e
}

// Duration returns the duration after which the Stage ends, or 0 if there is
// none.
func (e ExitCondition) Duration() time.Duration { return e.duration }

// Attacks returns the number of completed Attacks after which the Stage ends,
// or 0 if there is none.
func (e ExitCondition) Attacks() uint64 { return e.attacks }

// endless reports whether the condition never ends the Stage.
func (e ExitCondition) endless() bool { return e.duration == 0 && e.attacks == 0 }

// NewPlan returns an empty Plan with the given name.
func NewPlan(name string) *Plan {
	return &Plan{name: name}
}

// Name returns the name of the Plan.
func (p *Plan) Name() string {
	return p.name
}

// AddStages appends Stages to the Plan.
func (p *Plan) AddStages(stages ...Stage) {
	p.stages = append(p.stages, stages...)
}

// SetAttackTimeout bounds every Attack of the Plan to d: the ctx handed to
// Fire carries the deadline, and an Attack that fails after the deadline
// passed is a Failure of category "timeout". Fire that ignores ctx is not
// stopped. Zero, the default, means no timeout.
func (p *Plan) SetAttackTimeout(d time.Duration) {
	p.attackTimeout = d
}

// AttackTimeout returns the timeout of every Attack, or 0 if there is none.
func (p *Plan) AttackTimeout() time.Duration {
	return p.attackTimeout
}

// Threshold adds Thresholds that the Steady segment of every Stage must meet.
func (p *Plan) Threshold(ts ...Threshold) {
	p.thresholds = append(p.thresholds, ts...)
}

// Thresholds returns the Thresholds added with Threshold.
func (p *Plan) Thresholds() []Threshold {
	return append([]Threshold(nil), p.thresholds...)
}

// Stages returns the Stages of the Plan in order.
func (p *Plan) Stages() []Stage {
	return append([]Stage(nil), p.stages...)
}

// validate rejects a Plan that cannot be carried out by any kind of Run.
func (p *Plan) validate() error {
	if p == nil {
		return errors.New("ultron: the Plan is nil")
	}
	if len(p.stages) == 0 {
		return fmt.Errorf("ultron: plan %q has no Stage", p.name)
	}
	if p.attackTimeout < 0 {
		return fmt.Errorf("ultron: plan %q: the Attack timeout must not be negative, got %v", p.name, p.attackTimeout)
	}
	for _, t := range p.thresholds {
		if err := t.validate(); err != nil {
			return fmt.Errorf("%w (plan %q)", err, p.name)
		}
	}
	for i, s := range p.stages {
		fail := func(format string, args ...any) error {
			return fmt.Errorf("ultron: stage %d of plan %q: %s", i, p.name, fmt.Sprintf(format, args...))
		}
		switch m := s.Load.(type) {
		case ClosedModel:
			switch {
			case m.Concurrency < 0:
				return fail("Concurrency must not be negative, got %d", m.Concurrency)
			case m.Concurrency == 0 && s.Exit.duration == 0:
				return fail("Concurrency 0 can only end after a duration")
			case m.ThinkTime < 0:
				return fail("Think Time must not be negative, got %v", m.ThinkTime)
			}
		case OpenModel:
			switch {
			case m.ArrivalRate < 0 || math.IsNaN(m.ArrivalRate) || math.IsInf(m.ArrivalRate, 0):
				return fail("Arrival Rate must be a finite, non-negative number, got %v", m.ArrivalRate)
			case m.ArrivalRate == 0 && s.Exit.duration == 0:
				return fail("Arrival Rate 0 can only end after a duration")
			case m.MaxVirtualUsers < 0:
				return fail("MaxVirtualUsers must not be negative, got %d", m.MaxVirtualUsers)
			}
		default:
			return fail("no Load Model")
		}
		ramp := rampOf(s.Load)
		switch {
		case ramp < 0:
			return fail("Ramp must not be negative, got %v", ramp)
		case s.Exit.duration > 0 && ramp >= s.Exit.duration:
			return fail("Ramp %v is not shorter than the Stage's duration %v, so the Stage would have no Steady segment", ramp, s.Exit.duration)
		case s.Exit.endless() && i != len(p.stages)-1:
			return fail("no Exit Condition; only the last Stage may run until stopped")
		}
		for _, t := range s.Thresholds {
			if err := t.validate(); err != nil {
				return fail("%v", err)
			}
		}
	}
	return nil
}

// validateForRun rejects a Plan that a one-shot Run cannot carry out.
func (p *Plan) validateForRun() error {
	if err := p.validate(); err != nil {
		return err
	}
	if last := len(p.stages) - 1; p.stages[last].Exit.endless() {
		return fmt.Errorf("ultron: stage %d of plan %q has no Exit Condition, so a one-shot Run would never end", last, p.name)
	}
	return nil
}

// closedLevel is the Concurrency of a Closed Model Ramp from `from` to `to`
// over ramp, at t since the Stage started. The level changes by one at each
// of the instants k·ramp/|to-from|, k = 1..|to-from|.
func closedLevel(from, to int, ramp, t time.Duration) int {
	if t >= ramp || from == to {
		return to
	}
	steps := rampSteps(abs(to-from), ramp, t)
	if to > from {
		return from + steps
	}
	return from - steps
}

// nextLevelChange returns when, after t, a Closed Model Ramp changes its level
// next. It returns ramp when no change is left before the Ramp ends.
func nextLevelChange(from, to int, ramp, t time.Duration) time.Duration {
	if t >= ramp || from == to {
		return ramp
	}
	n := abs(to - from)
	return min(rampStepTime(n, ramp, rampSteps(n, ramp, t)+1), ramp)
}

// rampSteps is how many of the n evenly spread steps of a ramp have happened
// at t.
func rampSteps(n int, ramp, t time.Duration) int {
	k := int(float64(n) * float64(t) / float64(ramp))
	for k > 0 && rampStepTime(n, ramp, k) > t {
		k--
	}
	for k < n && rampStepTime(n, ramp, k+1) <= t {
		k++
	}
	return k
}

// rampStepTime is when the k-th of the n steps of a ramp happens: k·ramp/n.
func rampStepTime(n int, ramp time.Duration, k int) time.Duration {
	return time.Duration(float64(ramp) * (float64(k) / float64(n)))
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// openPlanned is how many Attacks an Open Model curve from rate `from` to
// rate `to` (per second) over ramp has planned by t since the Stage started:
// the area under the curve.
func openPlanned(from, to float64, ramp, t time.Duration) float64 {
	if t <= 0 {
		return 0
	}
	if t < ramp {
		s := t.Seconds()
		return from*s + (to-from)*s*s/(2*ramp.Seconds())
	}
	return (from+to)/2*ramp.Seconds() + to*(t-ramp).Seconds()
}

// openTime is the moment openPlanned reaches x on an Open Model curve:
// Attack n (n = 0, 1, 2, ...) of a Worker of phase p is planned at x = n + p.
// ok is false if the curve never gets there.
func openTime(from, to float64, ramp time.Duration, x float64) (at time.Duration, ok bool) {
	if from <= 0 && to <= 0 {
		return 0, false
	}
	if x <= 0 {
		return 0, true
	}
	if inRamp := openPlanned(from, to, ramp, ramp); ramp > 0 && x < inRamp {
		// Solve a·s² + from·s = x with a = (to-from)/(2·ramp), in the form
		// that stays accurate whatever the sign of a.
		a := (to - from) / (2 * ramp.Seconds())
		disc := from*from + 4*a*x
		s := 2 * x / (from + math.Sqrt(max(disc, 0)))
		return min(time.Duration(s*float64(time.Second)), ramp), true
	} else if ramp > 0 {
		x -= inRamp
	}
	if to <= 0 {
		return 0, false
	}
	s := x / to
	if s*float64(time.Second) > math.MaxInt64/2 {
		return 0, false
	}
	return ramp + time.Duration(math.Round(s*float64(time.Second))), true
}

// openRate is the rate of an Open Model curve at t since the Stage started.
func openRate(from, to float64, ramp, t time.Duration) float64 {
	if t >= ramp {
		return to
	}
	return from + (to-from)*t.Seconds()/ramp.Seconds()
}
