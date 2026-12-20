package ultron_test

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// startTimes returns an Attacker that records when each of its Attacks
// starts, relative to start, and takes d.
func startTimes(name string, start *time.Time, d time.Duration) (ultron.Attacker, func() []time.Duration) {
	var mu sync.Mutex
	var times []time.Duration
	a := newAttacker(name, func(context.Context) error {
		mu.Lock()
		times = append(times, time.Since(*start))
		mu.Unlock()
		time.Sleep(d)
		return nil
	})
	return a, func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Duration(nil), times...)
	}
}

func assertTimes(t *testing.T, got, want []time.Duration) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Attacks started at %v, want %v", got, want)
	}
	for i := range got {
		if d := got[i] - want[i]; d < -time.Microsecond || d > time.Microsecond {
			t.Fatalf("Attacks started at %v, want %v", got, want)
		}
	}
}

func TestOpenModelStartsAttacksAtAFractionalRateBelowOnePerSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 0.4 Attacks per second: one every 2.5s, from the Stage's start.
		// (Stage ends never coincide with a planned moment in these tests:
		// in virtual time the order of two simultaneous events is
		// arbitrary.)
		var start time.Time
		a, times := startTimes("a", &start, 100*time.Millisecond)
		plan := planOf(ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 0.4}, Exit: ultron.ExitAfter(9 * time.Second)})
		start = time.Now()
		report := runLocal(t, plan, mixOf(a))

		assertTimes(t, times(), []time.Duration{0, 2500 * time.Millisecond, 5 * time.Second, 7500 * time.Millisecond})
		if got := report.Stages[0].Steady.Total.Attacks; got != 4 {
			t.Errorf("Steady Attacks = %d, want 4", got)
		}
	})
}

func TestOpenModelPlansEachAttackFromTheRateCurveIncludingTheRamp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The rate ramps 0 → 4/s over 4s, so t²/2 Attacks are planned by t:
		// Attack n starts at √(2n) for n = 0..7. From 4s on, 4 per second.
		// The Stage ends at 5.9s.
		var start time.Time
		a, times := startTimes("a", &start, 100*time.Millisecond)
		plan := planOf(ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 4, Ramp: 4 * time.Second},
			Exit: ultron.ExitAfter(5900 * time.Millisecond),
		})
		start = time.Now()
		report := runLocal(t, plan, mixOf(a))

		var want []time.Duration
		for n := range 8 {
			want = append(want, time.Duration(math.Sqrt(2*float64(n))*float64(time.Second)))
		}
		for k := range 8 {
			want = append(want, 4*time.Second+time.Duration(k)*250*time.Millisecond)
		}
		assertTimes(t, times(), want)
		st := report.Stages[0]
		if st.Ramp == nil || st.Steady == nil || st.Ramp.Total.Attacks != 8 || st.Steady.Total.Attacks != 8 {
			t.Errorf("Ramp, Steady = %+v, %+v; want 8 Attacks each", st.Ramp, st.Steady)
		}
		if !st.Ramp.Final || !st.Steady.Final {
			t.Errorf("segments final = %v, %v; want both", st.Ramp.Final, st.Steady.Final)
		}
	})
}

func TestOpenModelDropsAttacksWhenTheMaximumOfVirtualUsersIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1 Attack per second, each taking 29.5s, so the default maximum of
		// 10 Virtual Users (10 × the rate) is busy from 9s on. Attacks
		// planned at 0..9s start; 10..29s are Dropped; from 30s the
		// Virtual Users freed at 29.5s, 30.5s, ... start 30..39s. The Stage
		// ends at 39.9s: 40 planned, 20 started, 20 Dropped.
		var mu sync.Mutex
		vus := map[int]bool{}
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			i, _ := ultron.VirtualUserIndex(ctx)
			mu.Lock()
			vus[i] = true
			mu.Unlock()
			time.Sleep(29500 * time.Millisecond)
			return nil
		}))
		plan := planOf(ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 1}, Exit: ultron.ExitAfter(39900 * time.Millisecond)})
		report := runLocal(t, plan, mix)

		seg := report.Stages[0].Steady
		if seg.Total.Attacks != 20 || seg.Total.Failures != 0 || seg.Total.FailureRatio != 0 {
			t.Errorf("Attacks, Failures, FailureRatio = %d, %d, %v; want 20, 0, 0", seg.Total.Attacks, seg.Total.Failures, seg.Total.FailureRatio)
		}
		want := ultron.Dropped{Planned: 40, Total: 20, Ratio: 0.5, NoVirtualUser: 20}
		if seg.Dropped == nil || *seg.Dropped != want {
			t.Errorf("Dropped = %+v, want %+v", seg.Dropped, want)
		}
		// Throughput counts the completed Attacks only, over the segment.
		assertNear(t, "Throughput", seg.Total.Throughput, 20/39.9, 1e-9)
		if len(vus) != 10 {
			t.Errorf("%d Virtual Users ran Attacks, want 10 (created on demand, then reused)", len(vus))
		}
		if report.Stages[0].Ramp != nil {
			t.Errorf("Ramp = %+v, want none", report.Stages[0].Ramp)
		}
	})
}

func TestOpenModelMaxVirtualUsersCanBeSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 2 per second, 1.2s each, at most 2 busy: 0s and 0.5s start, 1s
		// is Dropped, 1.5s starts on the Virtual User freed at 1.2s, ...
		mix := mixOf(newAttacker("a", sleeping(1200*time.Millisecond)))
		plan := planOf(ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 2, MaxVirtualUsers: 2}, Exit: ultron.ExitAfter(2900 * time.Millisecond)})
		report := runLocal(t, plan, mix)
		// Planned 0, .5, 1, 1.5, 2, 2.5: started 0, .5, 1.5, 2 (freed at
		// 1.2 and 1.7); 1 and 2.5 Dropped (busy until 2.7 and 3.2).
		seg := report.Stages[0].Steady
		if seg.Total.Attacks != 4 || seg.Dropped.NoVirtualUser != 2 || seg.Dropped.Planned != 6 {
			t.Errorf("Attacks = %d, Dropped = %+v; want 4 and 2 of 6", seg.Total.Attacks, seg.Dropped)
		}
	})
}

func TestOpenModelStartsSlightlyLateAttacksAtOnceAndDropsVeryLateOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1 Attack per second, 200ms each. The Worker stalls for 1.5s when
		// it wakes up for the Attack planned at 5s: at 6.5s that one is
		// 1.5s late, over the 1s tolerance, and is Dropped; the one planned
		// at 6s is 0.5s late and starts at once. Its Service Time is 200ms,
		// its Response Time, from the planned moment, 700ms.
		start := time.Now()
		stalled := false
		stall := ultron.WithSchedulerStall(func() {
			if !stalled && time.Since(start) >= 5*time.Second {
				stalled = true
				time.Sleep(1500 * time.Millisecond)
			}
		})
		mix := mixOf(newAttacker("a", sleeping(200*time.Millisecond)))
		plan := planOf(ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 1}, Exit: ultron.ExitAfter(9900 * time.Millisecond)})
		report := runLocal(t, plan, mix, stall)

		seg := report.Stages[0].Steady
		want := ultron.Dropped{Planned: 10, Total: 1, Ratio: 0.1, Late: 1}
		if seg.Dropped == nil || *seg.Dropped != want {
			t.Errorf("Dropped = %+v, want %+v", seg.Dropped, want)
		}
		row := segmentRow(t, seg, "a")
		if row.Attacks != 9 || row.ServiceTime.Max() != 200*time.Millisecond {
			t.Errorf("Attacks, max Service Time = %d, %v; want 9, 200ms", row.Attacks, row.ServiceTime.Max())
		}
		if rt := row.ResponseTime; rt == nil || rt.Count() != 9 || rt.Min() != 200*time.Millisecond || rt.Max() != 700*time.Millisecond {
			t.Errorf("Response Time = %+v, want 9 values from 200ms to 700ms", rt)
		}

		// The time series shows the Start Lag of the period the late
		// Attack falls in, and the time point's figures are Response Times.
		var lagged []ultron.TimePoint
		for _, p := range report.TimeSeries {
			if p.StartLag != (ultron.StartLag{}) {
				lagged = append(lagged, p)
			}
		}
		if len(lagged) != 1 || lagged[0].StartLag != (ultron.StartLag{Max: 500 * time.Millisecond, Mean: 500 * time.Millisecond}) {
			t.Fatalf("points with a Start Lag: %+v; want one, with max and mean 500ms", lagged)
		}
		if lagged[0].Attackers[0].Max != 700*time.Millisecond {
			t.Errorf("point Max = %v, want the 700ms Response Time", lagged[0].Attackers[0].Max)
		}

		// A Start Lag over 100ms raises a warning naming the Worker.
		var warnings []string
		for _, e := range report.Events {
			if e.Kind == ultron.EventWarning {
				warnings = append(warnings, e.Message)
			}
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "worker 0") || !strings.Contains(warnings[0], "Start Lag") {
			t.Errorf("warnings = %q, want one about the Start Lag of worker 0", warnings)
		}
	})
}
