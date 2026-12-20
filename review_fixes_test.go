package ultron_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

func TestAThresholdWithNothingToJudgeItOnIsUndecidedAndTheRunFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The target is down: every Attack fails, so there is no Response
		// Time of a successful Attack to hold against the limit.
		down := mixOf(newAttacker("login", func(context.Context) error {
			time.Sleep(100 * time.Millisecond)
			return errors.New("connection refused")
		}))
		plan := closedPlan(1, 3*time.Second)
		plan.Threshold(ultron.For("login").P99().AtMost(time.Second))
		report := runLocal(t, plan, down)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"login p99 at most 1 s": ultron.VerdictUndecided})
		if v := report.Stages[0].Thresholds[0]; v.Observed != nil {
			t.Errorf("Observed = %v, want none", *v.Observed)
		}
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
		if code := ultron.ExitCode(report, nil); code != 1 {
			t.Errorf("ExitCode = %d, want 1", code)
		}

		// Every Attack is skipped: no completed Attack to take a ratio of.
		skipping := mixOf(newAttacker("login", func(context.Context) error {
			time.Sleep(100 * time.Millisecond)
			return ultron.ErrSkip
		}))
		plan = closedPlan(1, 3*time.Second)
		plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0.01))
		report = runLocal(t, plan, skipping)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"failure ratio at most 1%": ultron.VerdictUndecided})
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
	})
}

func TestAThresholdSetToAbortOnFailDoesNotAbortWhileItIsUndecided(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		down := mixOf(newAttacker("login", func(context.Context) error {
			time.Sleep(100 * time.Millisecond)
			return errors.New("connection refused")
		}))
		plan := closedPlan(1, 3*time.Second)
		plan.Threshold(ultron.For("login").P99().AtMost(time.Second).AbortOnFail())
		report := runLocal(t, plan, down, ultron.WithThresholdGracePeriod(time.Second))
		if report.EndReason != ultron.EndCompleted {
			t.Errorf("EndReason = %q, want completed", report.EndReason)
		}
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
	})
}

func TestResultsReportedAfterTheirSegmentWasFinalizedAreNotCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(14 * time.Second)},
		)
		plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0.5))
		result := runAsync(t, plan, cluster.Controller(),
			ultron.WithLossTimeout(time.Minute), ultron.WithFinalizeTimeout(2*time.Second))
		startWorker(t, cluster, mix, "w0")
		synctest.Wait()
		// The Worker's reports are delayed from before its first one until
		// 6s. Stage 0 ends at 1s, and its Steady segment is finalized
		// without the Worker at 4s: the finalization wait of 2s plus a
		// report period. The Attacks of Stage 0 arrive after that.
		time.Sleep(500 * time.Millisecond)
		release := cluster.Hold("w0")
		time.Sleep(5500 * time.Millisecond)
		release()

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		steady := report.Stages[0].Steady
		if steady == nil || !steady.Final || len(steady.MissingWorkers) != 1 {
			t.Fatalf("Steady segment of Stage 0 = %+v, want final without its Worker", steady)
		}
		if steady.Total.Attacks != 0 {
			t.Errorf("Stage 0 counts %d Attacks, want 0: they were reported after it was finalized", steady.Total.Attacks)
		}
		// The verdict was given on the segment as it was finalized, and the
		// Report shows that segment.
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"failure ratio at most 50%": ultron.VerdictUndecided})
		if got := warningsAbout(report, "after it was finalized"); len(got) != 1 {
			t.Errorf("warnings about late results = %+v, want one", got)
		}
		if total, stage1 := report.Total.Attacks, report.Stages[1].Steady.Total.Attacks; stage1 == 0 || total != stage1 {
			t.Errorf("the Run counts %d Attacks, want the %d of Stage 1", total, stage1)
		}
	})
}

func TestASleepInOneGoroutineOfAnAttackIsNotTakenOutOfAStepOfAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// While Step "work" works for 1s, another goroutine of the Attack
		// waits 1s through ultron.Sleep.
		mix := mixOf(newAttacker("journey", func(ctx context.Context) error {
			var wg sync.WaitGroup
			wg.Go(func() { _ = ultron.Sleep(ctx, time.Second) })
			_ = ultron.Step(ctx, "work", func(context.Context) error {
				time.Sleep(time.Second)
				return nil
			})
			wg.Wait()
			return nil
		}))
		report := runLocal(t, closedPlan(1, 3*time.Second), mix)
		row := segmentRow(t, report.Stages[0].Steady, "journey")
		if got := stepRow(t, row, "work").ServiceTime.Min(); got != time.Second {
			t.Errorf("Step Service Time = %v, want 1s", got)
		}
	})
}

func TestWorkersOfAnOpenModelStageTakeTurnsInsteadOfStartingAttacksTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var start time.Time
		a, times := startTimes("a", &start, 10*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		startWorkers(t, cluster, mix, "w0", "w1")
		start = time.Now()
		// 10/s over two Workers: one Attack every 100ms, as one Worker would
		// start them, not two at once every 200ms.
		if _, err := ultron.Run(t.Context(), planOf(ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 10},
			Exit: ultron.ExitAfter(950 * time.Millisecond),
		}), cluster.Controller(), ultron.WithExpectedWorkers(2)); err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := sorted(times())
		var want []time.Duration
		for i := range 10 {
			want = append(want, got[0]+time.Duration(i)*100*time.Millisecond)
		}
		assertTimes(t, got, want)
	})
}

func TestAStartLagWarningNamesItsWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The scheduler stalls once for 500ms, over the 100ms the warning is
		// set to and within the late tolerance.
		start, stalled := time.Now(), false
		stall := ultron.WithSchedulerStall(func() {
			if !stalled && time.Since(start) >= time.Second {
				stalled = true
				time.Sleep(500 * time.Millisecond)
			}
		})
		mix := mixOf(newAttacker("a", sleeping(10*time.Millisecond)))
		report := runLocal(t, planOf(ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 10},
			Exit: ultron.ExitAfter(3 * time.Second),
		}), mix, stall, ultron.WithStartLagWarning(100*time.Millisecond))
		warnings := warningsAbout(report, "Start Lag")
		if len(warnings) != 1 || warnings[0].Worker == nil || warnings[0].Worker.Index != 0 {
			t.Fatalf("Start Lag warnings = %+v, want one about Worker 0", warnings)
		}
	})
}

func TestHTTPAttackerFailsWhenTheBodyCannotBeReadEvenWithoutACheck(t *testing.T) {
	body := &failingBody{}
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: body, Request: r}, nil
	})}
	attacker := ultron.NewHTTPAttacker("http",
		ultron.WithClient(client),
		ultron.WithPrepareFunc(func(context.Context) (*http.Request, error) {
			return http.NewRequest(http.MethodGet, "http://example.invalid/", nil)
		}),
	)
	if err := attacker.Fire(context.Background()); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("Fire returned %v, want the read error", err)
	}
	if !body.closed {
		t.Error("the response body was not closed")
	}
}

func TestHTTPAttackerKeepsTheContextThePreparedRequestWasMadeWith(t *testing.T) {
	type key struct{}
	var got any
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.Context().Value(key{})
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})}
	attacker := ultron.NewHTTPAttacker("http",
		ultron.WithClient(client),
		ultron.WithPrepareFunc(func(ctx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(context.WithValue(ctx, key{}, "mine"), http.MethodGet, "http://example.invalid/", nil)
		}),
	)
	if err := attacker.Fire(context.Background()); err != nil {
		t.Fatalf("Fire: %v", err)
	}
	if got != "mine" {
		t.Errorf("the request's context holds %v, want the value the prepare function put there", got)
	}
}
