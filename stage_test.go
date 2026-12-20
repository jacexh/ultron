package ultron_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

func TestReportSplitsResultsByStageOfTheirStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// One Virtual User, each Attack takes 1.4s. Stage 0 lasts 2s: Attacks
		// start at 0 and 1.4s; the second completes at 2.8s, after Stage 1
		// began, and still belongs to Stage 0. Stage 1 lasts 3s (2s..5s):
		// Attacks start at 2.8s and 4.2s; the last completes at 5.6s.
		mix := mixOf(newAttacker("a", sleeping(1400*time.Millisecond)))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(3 * time.Second)},
		)
		start := time.Now()
		report := runLocal(t, plan, mix)

		if len(report.Stages) != 2 {
			t.Fatalf("len(Stages) = %d, want 2", len(report.Stages))
		}
		for i, want := range []struct {
			attacks    uint64
			start, end time.Duration
		}{{2, 0, 2 * time.Second}, {2, 2 * time.Second, 5 * time.Second}} {
			st := report.Stages[i]
			if st.Ramp != nil {
				t.Errorf("stage %d has a Ramp segment, want none", i)
			}
			seg := st.Steady
			if seg == nil {
				t.Fatalf("stage %d has no Steady segment", i)
			}
			if !seg.Final {
				t.Errorf("stage %d Steady is not final", i)
			}
			if got := st.Attacks; got != want.attacks {
				t.Errorf("stage %d Attacks = %d, want %d", i, got, want.attacks)
			}
			if seg.Total.Attacks != want.attacks || segmentRow(t, seg, "a").Attacks != want.attacks {
				t.Errorf("stage %d Steady total, row = %d, %d, want %d", i, seg.Total.Attacks, segmentRow(t, seg, "a").Attacks, want.attacks)
			}
			if seg.StartTime.Sub(start) != want.start || seg.EndTime.Sub(start) != want.end {
				t.Errorf("stage %d Steady spans %v..%v, want %v..%v", i, seg.StartTime.Sub(start), seg.EndTime.Sub(start), want.start, want.end)
			}
			assertNear(t, "segment Throughput", seg.Total.Throughput, float64(want.attacks)/(want.end-want.start).Seconds(), 1e-9)
		}

		// The whole Run adds the Stages up.
		if report.Total.Attacks != 4 || attackerRow(t, report, "a").Attacks != 4 {
			t.Errorf("Run total, row = %d, %d, want 4", report.Total.Attacks, attackerRow(t, report, "a").Attacks)
		}
		if report.EndTime.Sub(start) != 5*time.Second {
			t.Errorf("EndTime = %v after start, want 5s", report.EndTime.Sub(start))
		}
		if report.EndReason != ultron.EndCompleted {
			t.Errorf("EndReason = %q, want %q", report.EndReason, ultron.EndCompleted)
		}
	})
}

func TestRampMovesVirtualUsersOneAtATimeFromThePreviousLevel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Each Attack takes exactly 1s, so a Virtual User is always inside
		// an Attack and the Attacks in flight count the Virtual Users.
		// Stage 0 ramps 0 → 10 over 10s: one Virtual User joins at each of
		// 1s, 2s, ..., 10s. Stage 1 starts at 10.5s and ramps 10 → 2 over
		// 8s: one leaves at each of 11.5s, ..., 18.5s, finishing the Attack
		// it is in (until the next whole second) first.
		var inFlight atomic.Int64
		mix := mixOf(newAttacker("a", func(context.Context) error {
			inFlight.Add(1)
			defer inFlight.Add(-1)
			time.Sleep(time.Second)
			return nil
		}))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 10, Ramp: 10 * time.Second}, Exit: ultron.ExitAfter(10500 * time.Millisecond)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, Ramp: 8 * time.Second}, Exit: ultron.ExitAfter(10 * time.Second)},
		)
		start := time.Now()
		var samples []int64
		sampled := make(chan struct{})
		go func() {
			defer close(sampled)
			for _, at := range []time.Duration{
				250 * time.Millisecond, 1250 * time.Millisecond, 4250 * time.Millisecond, 9250 * time.Millisecond, 10250 * time.Millisecond,
				11250 * time.Millisecond, 11750 * time.Millisecond, 12250 * time.Millisecond, 15250 * time.Millisecond, 19250 * time.Millisecond, 20250 * time.Millisecond,
			} {
				time.Sleep(time.Until(start.Add(at)))
				samples = append(samples, inFlight.Load())
			}
		}()
		report := runLocal(t, plan, mix)
		<-sampled

		// 11.75s: the Virtual User leaving at 11.5s is still finishing.
		want := []int64{0, 1, 4, 9, 10, 10, 10, 9, 6, 2, 2}
		if !slices.Equal(samples, want) {
			t.Errorf("Attacks in flight = %v, want %v", samples, want)
		}
		for i, st := range report.Stages {
			if st.Ramp == nil || st.Steady == nil || st.Ramp.Total.Failures+st.Steady.Total.Failures != 0 {
				t.Errorf("stage %d: Ramp, Steady = %+v, %+v; want both, without Failures", i, st.Ramp, st.Steady)
			}
		}
	})
}

func TestThinkTimeOnlySeparatesTwoAttacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Attack 0.5s, Think Time 1s: Attacks start at 0, 1.5, ..., 9s, the
		// last completes at 9.5s. The Stage ends at 10s while the Virtual
		// User thinks; it stops right away, so the Run ends at 10s.
		mix := mixOf(newAttacker("a", sleeping(500*time.Millisecond)))
		plan := planOf(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 1, ThinkTime: time.Second},
			Exit: ultron.ExitAfter(10 * time.Second),
		})
		start := time.Now()
		report := runLocal(t, plan, mix)
		if got := report.Total.Attacks; got != 7 {
			t.Errorf("Attacks = %d, want 7", got)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Second {
			t.Errorf("Run took %v, want 10s", elapsed)
		}
		if st := attackerRow(t, report, "a").ServiceTime; st.Max() != 500*time.Millisecond {
			t.Errorf("max Service Time = %v, want 500ms (Think Time excluded)", st.Max())
		}
	})
}

func TestExitAfterAttacksCountsSuccessesAndFailuresAndReportsTheActualNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Two Virtual Users, Attacks of 300ms, every other one fails. The
		// report at 1s carries 6 completed Attacks, the one at 2s brings the
		// Stage to 12 ≥ 10, so it ends at 2s; the 2 Attacks in flight (since
		// 1.8s) complete at 2.1s and count.
		var calls atomic.Int64
		mix := mixOf(newAttacker("a", func(context.Context) error {
			n := calls.Add(1)
			time.Sleep(300 * time.Millisecond)
			if n%2 == 0 {
				return errors.New("boom")
			}
			return nil
		}))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfterAttacks(10)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfter(time.Second).Or(ultron.ExitAfterAttacks(1000))},
		)
		start := time.Now()
		report := runLocal(t, plan, mix)

		st := report.Stages[0]
		if st.Attacks != 14 || st.Steady.Total.Attacks != 14 {
			t.Errorf("stage 0 Attacks = %d (Steady %d), want 14", st.Attacks, st.Steady.Total.Attacks)
		}
		if st.Steady.Total.Failures != 7 {
			t.Errorf("stage 0 Failures = %d, want 7", st.Steady.Total.Failures)
		}
		if got := st.EndTime.Sub(start); got != 2*time.Second {
			t.Errorf("stage 0 ended after %v, want 2s", got)
		}
		// Stage 1 ends after its duration, which comes first.
		if got := report.Stages[1].EndTime.Sub(start); got != 3*time.Second {
			t.Errorf("stage 1 ended after %v, want 3s", got)
		}
	})
}

func TestAStageEndingDuringItsRampHasNoSteadySegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		plan := planOf(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 10, Ramp: time.Minute},
			Exit: ultron.ExitAfterAttacks(5),
		})
		report := runLocal(t, plan, mix)
		st := report.Stages[0]
		if st.Ramp == nil || !st.Ramp.Final || st.Ramp.Total.Attacks < 5 {
			t.Errorf("Ramp = %+v, want a final segment with at least 5 Attacks", st.Ramp)
		}
		if st.Steady != nil {
			t.Errorf("Steady = %+v, want none", st.Steady)
		}
	})
}

func TestResultsBelongToTheSegmentTheirAttackStartedIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Ramp 0 → 2 over 2s: VU 0 joins at 1s, VU 1 at 2s. Attacks take
		// 1.5s. VU 0 starts at 1s (ramp) and 2.5s, 4s (steady); VU 1 at 2s
		// and 3.5s (steady). The Stage ends at 4.9s; all complete by 5.5s.
		mix := mixOf(newAttacker("a", sleeping(1500*time.Millisecond)))
		plan := planOf(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 2, Ramp: 2 * time.Second},
			Exit: ultron.ExitAfter(4900 * time.Millisecond),
		})
		start := time.Now()
		report := runLocal(t, plan, mix)
		st := report.Stages[0]
		if st.Ramp.Total.Attacks != 1 || st.Steady.Total.Attacks != 4 {
			t.Errorf("Ramp, Steady Attacks = %d, %d, want 1, 4", st.Ramp.Total.Attacks, st.Steady.Total.Attacks)
		}
		if st.Ramp.StartTime != start || st.Ramp.EndTime.Sub(start) != 2*time.Second || st.Steady.StartTime.Sub(start) != 2*time.Second {
			t.Errorf("Ramp %v..%v, Steady from %v; want 0..2s, 2s", st.Ramp.StartTime.Sub(start), st.Ramp.EndTime.Sub(start), st.Steady.StartTime.Sub(start))
		}
		assertNear(t, "Ramp Throughput", st.Ramp.Total.Throughput, 0.5, 1e-9)
	})
}

func TestIdleVirtualUsersAreReusedFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 3 Virtual Users, then 1, then 3 again: the same three serve.
		var mu sync.Mutex
		seen := map[int]bool{}
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			i, ok := ultron.VirtualUserIndex(ctx)
			if !ok {
				t.Error("no Virtual User index in ctx")
			}
			mu.Lock()
			seen[i] = true
			mu.Unlock()
			time.Sleep(300 * time.Millisecond)
			return nil
		}))
		stage := func(c int) ultron.Stage {
			return ultron.Stage{Load: ultron.ClosedModel{Concurrency: c}, Exit: ultron.ExitAfter(2 * time.Second)}
		}
		runLocal(t, planOf(stage(3), stage(1), stage(3)), mix)
		if len(seen) != 3 || !seen[0] || !seen[1] || !seen[2] {
			t.Errorf("Virtual Users seen = %v, want 0, 1, 2", seen)
		}
	})
}

func TestTimeSeriesHasOnePointPerReportPeriodByCompletionTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// One Virtual User, Attacks of 2.3s. Stage 0 (0..2s) starts one
		// Attack at 0 that completes at 2.3s; Stage 1 (2..4s) starts one at
		// 2.3s that completes at 4.6s, ending the Run. Points are cut at 1s,
		// 2s, 3s, 4s and, at the end, 4.6s.
		mix := mixOf(newAttacker("a", sleeping(2300*time.Millisecond)))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
		)
		start := time.Now()
		report := runLocal(t, plan, mix, ultron.WithQuantiles(0.5, 0.99))

		var times []time.Duration
		var total uint64
		for _, p := range report.TimeSeries {
			times = append(times, p.Time.Sub(start))
			row := p.Attackers[0]
			total += row.Attacks
			if p.Time.Sub(start) <= 2*time.Second && row.Attacks != 0 {
				t.Errorf("point at %v has %d Attacks; an Attack counts when it completes", p.Time.Sub(start), row.Attacks)
			}
			if row.Attacks > 0 {
				if q, ok := row.Quantile(0.99); !ok || math.Abs(float64(q-2300*time.Millisecond)) > 0.01*float64(2300*time.Millisecond) {
					t.Errorf("p99 = %v, %v, want 2.3s", q, ok)
				}
				if len(row.Quantiles) != 2 || row.Max != 2300*time.Millisecond {
					t.Errorf("Quantiles, Max = %v, %v; want 2 quantiles and 2.3s", row.Quantiles, row.Max)
				}
				assertNear(t, "point Throughput", row.Throughput, float64(row.Attacks)/p.Interval.Seconds(), 1e-9)
			}
		}
		want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 4 * time.Second, 4600 * time.Millisecond}
		if !slices.Equal(times, want) {
			t.Errorf("points at %v, want %v", times, want)
		}
		if total != 2 {
			t.Errorf("Attacks over all points = %d, want 2", total)
		}
		if cur, ok := report.Current(); !ok || cur.Time != report.TimeSeries[len(report.TimeSeries)-1].Time {
			t.Errorf("Current() = %v, %v; want the last point", cur.Time, ok)
		}
	})
}

func TestReportQueriedDuringTheRunHasTheFinalStructure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Stage 0 ramps 0 → 2 over 2s and holds until 4s; Attacks take
		// 300ms. At 3.5s the Ramp segment is final (its last Attack ended
		// at 2.2s and the 3s report said so), Steady is still open and
		// Stage 1 has not started.
		mix := mixOf(newAttacker("a", sleeping(300*time.Millisecond)))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, Ramp: 2 * time.Second}, Exit: ultron.ExitAfter(4 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Second)},
		)
		start := time.Now()
		queried := make(chan *ultron.Report, 1)
		snap := ultron.WithSnapshot(func(query func() *ultron.Report) {
			go func() {
				time.Sleep(3500 * time.Millisecond)
				queried <- query()
			}()
		})
		final := runLocal(t, plan, mix, snap)
		live := <-queried

		if live == nil {
			t.Fatal("no live Report")
		}
		if !live.EndTime.IsZero() || live.EndReason != "" {
			t.Errorf("live EndTime, EndReason = %v, %q; want unset", live.EndTime, live.EndReason)
		}
		s0, s1 := live.Stages[0], live.Stages[1]
		if s0.Ramp == nil || !s0.Ramp.Final || s0.Steady == nil || s0.Steady.Final || !s0.Steady.EndTime.IsZero() {
			t.Errorf("live stage 0 = Ramp %+v, Steady %+v; want a final Ramp and an open Steady", s0.Ramp, s0.Steady)
		}
		if !s1.StartTime.IsZero() || s1.Ramp != nil || s1.Steady != nil {
			t.Errorf("live stage 1 = %+v, want not started", s1)
		}
		if s0.Ramp.Total != final.Stages[0].Ramp.Total {
			t.Errorf("live final Ramp = %+v, final Report has %+v", s0.Ramp.Total, final.Stages[0].Ramp.Total)
		}
		if cur, ok := live.Current(); !ok || cur.Time.Sub(start) != 3*time.Second || len(live.TimeSeries) != 3 {
			t.Errorf("live Current() at %v, %d points; want the 3s point of 3", cur.Time.Sub(start), len(live.TimeSeries))
		}
		if live.Total.Attacks == 0 || live.Total.Attacks >= final.Total.Attacks {
			t.Errorf("live Attacks = %d, final %d", live.Total.Attacks, final.Total.Attacks)
		}
	})
}
