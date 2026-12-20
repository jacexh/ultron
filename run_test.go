package ultron_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

func TestRunClosedStageReportsEveryCompletedAttack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Two Virtual Users, each Attack takes 300ms, Stage lasts 10s.
		// Each Virtual User completes 33 Attacks before 10s and is in the
		// middle of its 34th when the Stage ends; that one is finished and
		// counted.
		mix := mixOf(newAttacker("login", sleeping(300*time.Millisecond)))
		report := runLocal(t, closedPlan(2, 10*time.Second), mix)

		row := attackerRow(t, report, "login")
		if row.Attacks != 68 {
			t.Errorf("Attacks = %d, want 68", row.Attacks)
		}
		if row.Failures != 0 || row.FailureRatio != 0 {
			t.Errorf("Failures = %d, FailureRatio = %v, want 0, 0", row.Failures, row.FailureRatio)
		}
		assertNear(t, "Throughput", row.Throughput, 6.8, 1e-9)

		st := row.ServiceTime
		for _, got := range []time.Duration{st.Min(), st.Max(), st.Mean()} {
			if got != 300*time.Millisecond {
				t.Errorf("min/max/mean = %v, %v, %v, want all 300ms", st.Min(), st.Max(), st.Mean())
				break
			}
		}
		assertNear(t, "p50", st.Quantile(0.5), 300*time.Millisecond, 0.01)
	})
}

func TestARunWithAContextThatNeverEndsCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		report, err := ultron.Run(context.Background(), closedPlan(1, time.Second), ultron.WithMix(mix))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if report.EndReason != ultron.EndCompleted || report.Verdict != ultron.VerdictPassed {
			t.Errorf("EndReason = %q, Verdict = %q; want completed and passed", report.EndReason, report.Verdict)
		}
		if code := ultron.ExitCode(report, err); code != 0 {
			t.Errorf("ExitCode = %d, want 0", code)
		}
	})
}

func TestFailedAttacksCountTowardsThroughputAndFailureRatio(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Every other Attack fails; each takes 100ms. One Virtual User over
		// 10.05s completes 101 Attacks (the 101st is in flight at the end):
		// odd calls 1, 3, ..., 101 succeed, even calls fail.
		var calls int
		mix := mixOf(newAttacker("flaky", func(context.Context) error {
			calls++
			time.Sleep(100 * time.Millisecond)
			if calls%2 == 0 {
				return errors.New("boom")
			}
			return nil
		}))
		report := runLocal(t, closedPlan(1, 10*time.Second+50*time.Millisecond), mix)

		row := attackerRow(t, report, "flaky")
		if row.Attacks != 101 || row.Failures != 50 {
			t.Errorf("Attacks, Failures = %d, %d, want 101, 50", row.Attacks, row.Failures)
		}
		assertNear(t, "FailureRatio", row.FailureRatio, 50.0/101, 1e-9)
		assertNear(t, "Throughput", row.Throughput, 101/10.05, 1e-9)
		if got := row.ServiceTime.Count(); got != 51 {
			t.Errorf("ServiceTime.Count() = %d, want 51 (successful Attacks only)", got)
		}
	})
}

func TestServiceTimeDistributionQuantiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// One Virtual User; the n-th Attack takes n ms. The Stage ends while
		// the 100th Attack is in flight (it ends at 5050ms), so exactly the
		// durations 1ms..100ms are recorded.
		var calls time.Duration
		mix := mixOf(newAttacker("ramp", func(context.Context) error {
			calls++
			time.Sleep(calls * time.Millisecond)
			return nil
		}))
		report := runLocal(t, closedPlan(1, 5049*time.Millisecond), mix)

		st := attackerRow(t, report, "ramp").ServiceTime
		if st.Count() != 100 || st.Min() != time.Millisecond || st.Max() != 100*time.Millisecond {
			t.Fatalf("Count, Min, Max = %d, %v, %v, want 100, 1ms, 100ms", st.Count(), st.Min(), st.Max())
		}
		if st.Mean() != 50500*time.Microsecond {
			t.Errorf("Mean = %v, want 50.5ms", st.Mean())
		}
		// Quantile q of 1..100ms is the value at rank q·(n-1) of the sorted
		// values, within 1% relative error.
		for q, want := range map[float64]time.Duration{
			0:     1 * time.Millisecond,
			0.5:   50 * time.Millisecond,
			0.9:   90 * time.Millisecond,
			0.95:  95 * time.Millisecond,
			0.99:  99 * time.Millisecond,
			0.999: 99 * time.Millisecond,
			1:     100 * time.Millisecond,
		} {
			assertNear(t, fmt.Sprintf("Quantile(%v)", q), st.Quantile(q), want, 0.01)
		}
	})
}

func TestSubMicrosecondServiceTimeCountsAsZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("fast", sleeping(500*time.Nanosecond)))
		report := runLocal(t, closedPlan(1, time.Millisecond), mix)

		st := attackerRow(t, report, "fast").ServiceTime
		if got := st.Quantile(0.5); got != 0 {
			t.Errorf("p50 = %v, want 0", got)
		}
		if st.Min() != 500*time.Nanosecond {
			t.Errorf("Min = %v, want the exact 500ns", st.Min())
		}
	})
}

func TestMixPicksAttackersByWeight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := ultron.NewMix()
		mix.Add(newAttacker("browse", sleeping(100*time.Millisecond)), 3)
		mix.Add(newAttacker("buy", sleeping(100*time.Millisecond)), 1)
		report := runLocal(t, closedPlan(4, 10*time.Second+50*time.Millisecond), mix)

		browse := attackerRow(t, report, "browse").Attacks
		buy := attackerRow(t, report, "buy").Attacks
		if browse+buy != 404 {
			t.Fatalf("total Attacks = %d, want 404", browse+buy)
		}
		assertNear(t, "share of buy", float64(buy)/float64(browse+buy), 0.25, 0.02)
		if names := []string{report.Attackers[0].Name, report.Attackers[1].Name}; names[0] != "browse" || names[1] != "buy" {
			t.Errorf("rows = %v, want Mix order [browse buy]", names)
		}
	})
}

func TestRunStopsWhenContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
		defer cancel()
		mix := mixOf(newAttacker("slow", func(ctx context.Context) error {
			select {
			case <-time.After(time.Hour):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}))

		start := time.Now()
		_, err := ultron.Run(ctx, closedPlan(3, time.Minute), ultron.WithMix(mix))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed != 2500*time.Millisecond {
			t.Errorf("Run returned after %v, want 2.5s", elapsed)
		}
	})
}

func openPlan(m ultron.OpenModel, exit ultron.ExitCondition) *ultron.Plan {
	return planOf(ultron.Stage{Load: m, Exit: exit})
}

func TestRunRejectsPlansItCannotCarryOut(t *testing.T) {
	attacker := newAttacker("a", sleeping(time.Millisecond))
	closed := func(c int, ramp time.Duration) ultron.ClosedModel {
		return ultron.ClosedModel{Concurrency: c, Ramp: ramp}
	}
	endlessFirst := planOf(
		ultron.Stage{Load: closed(1, 0)},
		ultron.Stage{Load: closed(1, 0), Exit: ultron.ExitAfter(time.Second)},
	)
	duplicate := ultron.NewMix()
	duplicate.Add(attacker, 1)
	duplicate.Add(attacker, 1)
	zeroWeight := ultron.NewMix()
	zeroWeight.Add(attacker, 0)

	for name, tc := range map[string]struct {
		plan *ultron.Plan
		mix  *ultron.Mix
	}{
		"nil plan":                       {nil, mixOf(attacker)},
		"no stage":                       {ultron.NewPlan("empty"), mixOf(attacker)},
		"no load model":                  {planOf(ultron.Stage{Exit: ultron.ExitAfter(time.Second)}), mixOf(attacker)},
		"negative concurrency":           {closedPlan(-1, time.Second), mixOf(attacker)},
		"zero concurrency until a count": {planOf(ultron.Stage{Load: closed(0, 0), Exit: ultron.ExitAfterAttacks(10)}), mixOf(attacker)},
		"negative ramp":                  {planOf(ultron.Stage{Load: closed(1, -time.Second), Exit: ultron.ExitAfter(time.Second)}), mixOf(attacker)},
		"negative think time":            {planOf(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1, ThinkTime: -time.Second}, Exit: ultron.ExitAfter(time.Second)}), mixOf(attacker)},
		"no exit condition, last stage":  {planOf(ultron.Stage{Load: closed(1, 0)}), mixOf(attacker)},
		"no exit condition, not last":    {endlessFirst, mixOf(attacker)},
		"no mix":                         {closedPlan(1, time.Second), nil},
		"empty mix":                      {closedPlan(1, time.Second), ultron.NewMix()},
		"duplicate attacker":             {closedPlan(1, time.Second), duplicate},
		"zero weight":                    {closedPlan(1, time.Second), zeroWeight},
		"negative arrival rate":          {openPlan(ultron.OpenModel{ArrivalRate: -1}, ultron.ExitAfter(time.Second)), mixOf(attacker)},
		"NaN arrival rate":               {openPlan(ultron.OpenModel{ArrivalRate: math.NaN()}, ultron.ExitAfter(time.Second)), mixOf(attacker)},
		"infinite arrival rate":          {openPlan(ultron.OpenModel{ArrivalRate: math.Inf(1)}, ultron.ExitAfter(time.Second)), mixOf(attacker)},
		"zero arrival rate until count":  {openPlan(ultron.OpenModel{}, ultron.ExitAfterAttacks(10)), mixOf(attacker)},
		"negative max virtual users":     {openPlan(ultron.OpenModel{ArrivalRate: 1, MaxVirtualUsers: -1}, ultron.ExitAfter(time.Second)), mixOf(attacker)},
		"negative open ramp":             {openPlan(ultron.OpenModel{ArrivalRate: 1, Ramp: -time.Second}, ultron.ExitAfter(time.Second)), mixOf(attacker)},
		"open ramp as long as the stage": {openPlan(ultron.OpenModel{ArrivalRate: 1, Ramp: time.Second}, ultron.ExitAfter(time.Second)), mixOf(attacker)},
	} {
		t.Run(name, func(t *testing.T) {
			var opts []ultron.Option
			if tc.mix != nil {
				opts = append(opts, ultron.WithMix(tc.mix))
			}
			report, err := ultron.Run(t.Context(), tc.plan, opts...)
			if err == nil || report != nil {
				t.Errorf("Run = %v, %v; want a nil Report and an error", report, err)
			}
		})
	}
}

func TestRunRejectsARampNotShorterThanItsStageAndNamesTheStage(t *testing.T) {
	plan := planOf(
		ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1, Ramp: time.Second}, Exit: ultron.ExitAfter(2 * time.Second)},
		ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, Ramp: 3 * time.Second}, Exit: ultron.ExitAfter(3 * time.Second).Or(ultron.ExitAfterAttacks(100))},
	)
	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mixOf(newAttacker("a", sleeping(time.Millisecond)))))
	if err == nil || report != nil {
		t.Fatalf("Run = %v, %v; want a nil Report and an error", report, err)
	}
	if !strings.Contains(err.Error(), "stage 1") {
		t.Errorf("error %q does not name stage 1", err)
	}
}
