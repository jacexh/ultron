package ultron

import (
	"testing"
	"time"
)

// A time point can be cut at a moment the loop read from its ticker before
// it started the next Stage: the level is then the start of that Stage's
// curve, not an extrapolation backwards (which, without a Ramp, divided by
// zero and gave -Inf, which JSON cannot encode).
func TestLevelJustBeforeTheStageStartedIsWhereTheStageStarts(t *testing.T) {
	plan := NewPlan("p")
	plan.AddStages(
		Stage{Load: OpenModel{ArrivalRate: 100}, Exit: ExitAfter(time.Second)},
		Stage{Load: OpenModel{ArrivalRate: 50, Ramp: time.Second}, Exit: ExitAfter(2 * time.Second)},
	)
	cfg := newConfig(nil)
	start := time.Now()
	r := newRunState(plan, []string{"a"}, &cfg, start)
	r.startStage(0, start)
	if got := r.level(0, start.Add(-time.Microsecond)); got != 100 {
		t.Errorf("level of an Open Model Stage without Ramp just before it started = %v, want 100", got)
	}
	r.startStage(1, start.Add(time.Second))
	if got := r.level(1, start.Add(time.Second-time.Microsecond)); got != 100 {
		t.Errorf("level of a Ramp just before it started = %v, want the rate it starts from, 100", got)
	}
}
