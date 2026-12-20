package ultron_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// abortAfter runs plan in Local mode and aborts it d after it started, as a
// user stopping the Run does.
func abortAfter(t *testing.T, d time.Duration, plan *ultron.Plan, mix *ultron.Mix, opts ...ultron.Option) *ultron.Report {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	report, err := ultron.Run(ctx, plan, append([]ultron.Option{ultron.WithMix(mix)}, opts...)...)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run error = %v, want context.DeadlineExceeded", err)
	}
	if report == nil {
		t.Fatal("Run returned no Report")
	}
	if report.EndReason != ultron.EndAborted {
		t.Errorf("EndReason = %q, want %q", report.EndReason, ultron.EndAborted)
	}
	return report
}

// sleepingThenRecording returns an Attacker whose Attack waits d with
// ultron.Sleep and sends what Sleep returned to errs.
func sleepingThenRecording(d time.Duration, errs chan<- error) ultron.Attacker {
	return newAttacker("a", func(ctx context.Context) error {
		err := ultron.Sleep(ctx, d)
		errs <- err
		return err
	})
}

// hanging returns an Attacker that ignores its ctx and returns only when the
// test ends. Call it inside the synctest bubble.
func hanging(t *testing.T) ultron.Attacker {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return newAttacker("a", func(context.Context) error {
		<-release
		return nil
	})
}

func TestFinishingStopLetsSleepRunItsCourseAndCountsTheAttack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The Stage ends at 1s while the Attack sleeps until 2s: the Sleep
		// is not cut short and the Attack counts.
		errs := make(chan error, 10)
		start := time.Now()
		report := runLocal(t, closedPlan(1, time.Second), mixOf(sleepingThenRecording(2*time.Second, errs)))
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("Run took %v, want 2s", elapsed)
		}
		if err := <-errs; err != nil {
			t.Errorf("Sleep = %v, want nil", err)
		}
		if report.Total.Attacks != 1 || report.Total.Failures != 0 || report.Total.Cancelled != 0 {
			t.Errorf("Total = %+v, want 1 successful Attack", report.Total)
		}
	})
}

func TestAbortStopsThinkTimeAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		plan := planOf(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1, ThinkTime: 10 * time.Second}, Exit: ultron.ExitAfter(time.Minute)})
		start := time.Now()
		report := abortAfter(t, time.Second, plan, mix)
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Errorf("Run took %v, want 1s", elapsed)
		}
		if report.Total.Attacks != 1 || report.Total.Cancelled != 0 {
			t.Errorf("Total = %+v, want 1 Attack, none cancelled", report.Total)
		}
		if report.EndTime.Sub(start) != time.Second || report.Stages[0].EndTime.Sub(start) != time.Second {
			t.Errorf("Run, Stage end after %v, %v; want 1s", report.EndTime.Sub(start), report.Stages[0].EndTime.Sub(start))
		}
	})
}

func TestAbortCutsSleepShortAndDoesNotCountTheCancelledAttack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		errs := make(chan error, 10)
		start := time.Now()
		report := abortAfter(t, time.Second, closedPlan(1, time.Minute), mixOf(sleepingThenRecording(time.Minute, errs)))
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Errorf("Run took %v, want 1s", elapsed)
		}
		if err := <-errs; !errors.Is(err, context.Canceled) {
			t.Errorf("Sleep = %v, want an error matching context.Canceled", err)
		}
		row := attackerRow(t, report, "a")
		if row.Attacks != 0 || row.Failures != 0 || row.Cancelled != 1 || report.Total.Cancelled != 1 {
			t.Errorf("row = %+v, Total = %+v; want no Attack, 1 cancelled", row, report.Total)
		}
		if seg := report.Stages[0].Steady; !seg.Final || seg.Total.Cancelled != 1 {
			t.Errorf("Steady = %+v, want final with 1 cancelled", seg)
		}
		for _, e := range report.Events {
			if e.Kind == ultron.EventWarning {
				t.Errorf("unexpected warning %q", e.Message)
			}
		}
	})
}

func TestAbortWaitsForFireAtMostTheAbortTimeoutThenWarns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The Attacks ignore ctx and only return once the test is over.
		// Open Model, 1 per second: at the abort (2.5s) three are in
		// progress.
		mix := mixOf(hanging(t))
		plan := planOf(ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 1}, Exit: ultron.ExitAfter(time.Hour)})
		start := time.Now()
		report := abortAfter(t, 2500*time.Millisecond, plan, mix)
		if elapsed := time.Since(start); elapsed != 12500*time.Millisecond {
			t.Errorf("Run took %v, want 2.5s + the 10s abort timeout", elapsed)
		}
		if report.Total.Attacks != 0 || report.Total.Cancelled != 3 {
			t.Errorf("Total = %+v, want 3 cancelled Attacks", report.Total)
		}
		var warned bool
		for _, e := range report.Events {
			warned = warned || e.Kind == ultron.EventWarning && strings.Contains(e.Message, "did not return")
		}
		if !warned {
			t.Errorf("events = %+v, want a warning about the Attacks that did not return", report.Events)
		}
	})
}

func TestAbortTimeoutCanBeSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(hanging(t))
		start := time.Now()
		abortAfter(t, time.Second, closedPlan(1, time.Hour), mix, ultron.WithAbortTimeout(3*time.Second))
		if elapsed := time.Since(start); elapsed != 4*time.Second {
			t.Errorf("Run took %v, want 1s + the 3s abort timeout", elapsed)
		}
	})
}

func TestAttacksStillRunningWhenTheFinalizationWaitEndsAreCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The Stage ends at 1s; its only Attack would take an hour. 30s
		// later it is cancelled, the segment becomes final and the Run
		// ends.
		cancelled := make(chan error, 1)
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			select {
			case <-time.After(time.Hour):
				return nil
			case <-ctx.Done():
				cancelled <- ctx.Err()
				return ctx.Err()
			}
		}))
		start := time.Now()
		report := runLocal(t, closedPlan(1, time.Second), mix)
		if elapsed := time.Since(start); elapsed != 31*time.Second {
			t.Errorf("Run took %v, want 31s", elapsed)
		}
		if err := <-cancelled; !errors.Is(err, context.Canceled) {
			t.Errorf("ctx.Err() = %v, want context.Canceled", err)
		}
		seg := report.Stages[0].Steady
		if !seg.Final || seg.Total.Attacks != 0 || seg.Total.Cancelled != 1 {
			t.Errorf("Steady = %+v, want final, 1 cancelled Attack", seg)
		}
		if report.EndReason != ultron.EndCompleted {
			t.Errorf("EndReason = %q, want %q", report.EndReason, ultron.EndCompleted)
		}
	})
}

func TestFinalizationWaitCanBeSetAndOnlyCancelsTheClosedSegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Stage 0's only Attack (from 0s) waits for its ctx; it is still
		// running when Stage 1 starts at 1s, and is cancelled 5s later,
		// while the Attacks of Stage 1 go on.
		var calls atomic.Int64
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			time.Sleep(time.Second)
			return nil
		}))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Second)},
			ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 1}, Exit: ultron.ExitAfter(9500 * time.Millisecond)},
		)
		report := runLocal(t, plan, mix, ultron.WithFinalizeTimeout(5*time.Second))
		s0, s1 := report.Stages[0].Steady, report.Stages[1].Steady
		if s0.Total.Attacks != 0 || s0.Total.Cancelled != 1 || !s0.Final {
			t.Errorf("stage 0 Steady = %+v, want 1 cancelled", s0)
		}
		if s1.Total.Attacks != 10 || s1.Total.Cancelled != 0 {
			t.Errorf("stage 1 Steady = %+v, want 10 Attacks, none cancelled", s1)
		}
	})
}
