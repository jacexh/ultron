package ultron_test

import (
	"context"
	"math"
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
