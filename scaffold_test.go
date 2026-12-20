package ultron_test

// Test scaffolding shared by the tests that drive ultron through its public
// entry point. Every test runs inside a testing/synctest bubble, so the
// time.Sleep, timers and tickers used by ultron and by the attackers below
// run on virtual time: a ten-second Stage finishes instantly and
// deterministically.
//
// Caveat: inside a bubble virtual time only advances while every goroutine
// is blocked. An attacker whose Fire never blocks (a busy no-op) would keep
// the bubble running forever, so test attackers must sleep or otherwise
// block.

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jacexh/ultron/v3"
)

// fakeAttacker is an Attacker whose behaviour is a plain function.
type fakeAttacker struct {
	name string
	fire func(ctx context.Context) error
}

func (a *fakeAttacker) Name() string                   { return a.name }
func (a *fakeAttacker) Fire(ctx context.Context) error { return a.fire(ctx) }

func newAttacker(name string, fire func(ctx context.Context) error) ultron.Attacker {
	return &fakeAttacker{name: name, fire: fire}
}

// sleeping returns a Fire function that takes d of (virtual) time and succeeds.
func sleeping(d time.Duration) func(context.Context) error {
	return func(context.Context) error {
		time.Sleep(d)
		return nil
	}
}

// mixOf builds a Mix where every attacker has weight 1.
func mixOf(attackers ...ultron.Attacker) *ultron.Mix {
	mix := ultron.NewMix()
	for _, a := range attackers {
		mix.Add(a, 1)
	}
	return mix
}

// closedPlan is a Plan with one Closed Model Stage that exits after d.
func closedPlan(concurrency int, d time.Duration) *ultron.Plan {
	return planOf(ultron.Stage{
		Load: ultron.ClosedModel{Concurrency: concurrency},
		Exit: ultron.ExitAfter(d),
	})
}

// planOf is a Plan made of the given Stages.
func planOf(stages ...ultron.Stage) *ultron.Plan {
	plan := ultron.NewPlan("test")
	plan.AddStages(stages...)
	return plan
}

// runLocal runs plan with mix in Local mode and fails the test on error.
// Call it inside synctest.Test.
func runLocal(t *testing.T, plan *ultron.Plan, mix *ultron.Mix, opts ...ultron.Option) *ultron.Report {
	t.Helper()
	report, err := ultron.Run(t.Context(), plan, append([]ultron.Option{ultron.WithMix(mix)}, opts...)...)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report == nil {
		t.Fatal("Run returned a nil Report")
	}
	return report
}

// attackerRow finds the row of the named Attacker in report.
func attackerRow(t *testing.T, report *ultron.Report, name string) ultron.AttackerReport {
	t.Helper()
	for _, row := range report.Attackers {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("report has no row for attacker %q", name)
	return ultron.AttackerReport{}
}

// segmentRow finds the row of the named Attacker in a segment.
func segmentRow(t *testing.T, seg *ultron.SegmentReport, name string) ultron.AttackerReport {
	t.Helper()
	for _, row := range seg.Attackers {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("segment has no row for attacker %q", name)
	return ultron.AttackerReport{}
}

// assertNear fails unless got is within relative error rel of want.
func assertNear[T ~int64 | ~float64](t *testing.T, what string, got, want T, rel float64) {
	t.Helper()
	if math.Abs(float64(got)-float64(want)) > rel*math.Abs(float64(want)) {
		t.Errorf("%s = %v, want %v (±%.2f%%)", what, got, want, rel*100)
	}
}
