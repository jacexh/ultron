package ultron_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// verdictsOf returns the verdict of every Threshold of Stage i, by name.
func verdictsOf(t *testing.T, report *ultron.Report, i int) map[string]ultron.Verdict {
	t.Helper()
	out := map[string]ultron.Verdict{}
	for _, r := range report.Stages[i].Thresholds {
		out[r.Threshold] = r.Verdict
	}
	return out
}

func assertVerdicts(t *testing.T, report *ultron.Report, i int, want map[string]ultron.Verdict) {
	t.Helper()
	got := verdictsOf(t, report, i)
	if len(got) != len(want) {
		t.Errorf("stage %d verdicts = %v, want %v", i, got, want)
		return
	}
	for name, v := range want {
		if got[name] != v {
			t.Errorf("stage %d verdicts = %v, want %v", i, got, want)
			return
		}
	}
}

func TestAPlanPassesWhenItsDurationThresholdIsMetAndFailsWhenNot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Attacks of 100ms: p99 ≤ 150ms is met, p99 ≤ 50ms is not.
		mix := mixOf(newAttacker("login", sleeping(100*time.Millisecond)))
		pass := closedPlan(1, 3*time.Second)
		pass.Threshold(ultron.For("login").P99().AtMost(150 * time.Millisecond))
		report := runLocal(t, pass, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"login p99 at most 150 ms": ultron.VerdictPassed})
		if report.Verdict != ultron.VerdictPassed {
			t.Errorf("Verdict = %q, want passed", report.Verdict)
		}
		if code := ultron.ExitCode(report, nil); code != 0 {
			t.Errorf("ExitCode = %d, want 0", code)
		}

		fail := closedPlan(1, 3*time.Second)
		fail.Threshold(ultron.For("login").P99().AtMost(50 * time.Millisecond))
		report = runLocal(t, fail, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"login p99 at most 50 ms": ultron.VerdictFailed})
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
		if code := ultron.ExitCode(report, nil); code != 1 {
			t.Errorf("ExitCode = %d, want 1", code)
		}
	})
}

func TestDurationThresholdsLookAtTheSuccessfulAttacksOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Every other Attack fails after 1s; the successful ones take 100ms.
		var calls atomic.Int64
		mix := mixOf(newAttacker("a", func(context.Context) error {
			if calls.Add(1)%2 == 0 {
				time.Sleep(time.Second)
				return errors.New("boom")
			}
			time.Sleep(100 * time.Millisecond)
			return nil
		}))
		plan := closedPlan(1, 5*time.Second)
		plan.Threshold(ultron.ForAll().Quantile(1).AtMost(100 * time.Millisecond))
		report := runLocal(t, plan, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"p100 at most 100 ms": ultron.VerdictPassed})
	})
}

func TestUnderTheOpenModelDurationThresholdsLookAtTheResponseTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// As in TestOpenModelStartsSlightlyLateAttacksAtOnceAndDropsVeryLateOnes:
		// the Service Times are 200ms, one Response Time is 700ms, and the
		// Start Lag raises a warning.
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
		plan.Threshold(
			ultron.For("a").Quantile(1).AtMost(500*time.Millisecond),
			ultron.For("a").Quantile(1).AtMost(800*time.Millisecond),
			ultron.NoWarnings(),
		)
		report := runLocal(t, plan, mix, stall)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{
			"a p100 at most 500 ms": ultron.VerdictFailed,
			"a p100 at most 800 ms": ultron.VerdictPassed,
			"no warnings":           ultron.VerdictFailed,
		})
		// The value observed is in the unit of the limit: nanoseconds here,
		// a number of warnings there.
		if got := report.Stages[0].Thresholds[0].Observed; got == nil || time.Duration(*got) < 650*time.Millisecond {
			t.Errorf("Observed = %v, want about 700ms", got)
		}
		if got := report.Stages[0].Thresholds[2].Observed; got == nil || *got < 1 {
			t.Errorf("Observed warnings = %v, want at least 1", got)
		}
	})
}

func TestPlanThresholdsApplyToEveryStageAndStageThresholdsToTheirOwnSteadySegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Ramp 0 → 2 over 2s: VU 0 joins at 1s and its first Attack, in the
		// Ramp, takes 1.5s; every Attack started from 2s on takes 100ms.
		start := time.Now()
		mix := mixOf(newAttacker("a", func(context.Context) error {
			if time.Since(start) < 2*time.Second {
				time.Sleep(1500 * time.Millisecond)
			} else {
				time.Sleep(100 * time.Millisecond)
			}
			return nil
		}))
		slow := ultron.ForAll().P99().AtMost(50 * time.Millisecond)
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, Ramp: 2 * time.Second}, Exit: ultron.ExitAfter(5 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfter(3 * time.Second), Thresholds: []ultron.Threshold{slow}},
		)
		plan.Threshold(ultron.ForAll().P99().AtMost(200 * time.Millisecond))
		report := runLocal(t, plan, mix)

		if max := report.Stages[0].Ramp.Attackers[0].ServiceTime.Max(); max != 1500*time.Millisecond {
			t.Fatalf("Ramp max Service Time = %v, want 1.5s", max)
		}
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"p99 at most 200 ms": ultron.VerdictPassed})
		assertVerdicts(t, report, 1, map[string]ultron.Verdict{
			"p99 at most 200 ms": ultron.VerdictPassed,
			"p99 at most 50 ms":  ultron.VerdictFailed,
		})
		if report.Verdict != ultron.VerdictFailed || ultron.ExitCode(report, nil) != 1 {
			t.Errorf("Verdict, ExitCode = %q, %d; want failed, 1", report.Verdict, ultron.ExitCode(report, nil))
		}
	})
}

func TestFailureRatioAndThroughputThresholdsTargetOneAttackerOrAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Two Virtual Users run "ok" and "bad" in turn, 100ms each, for 3s:
		// about 10 Attacks per second each, all of "bad" failing.
		mix := mixOf(
			newAttacker("ok", sleeping(100*time.Millisecond)),
			newAttacker("bad", func(context.Context) error {
				time.Sleep(100 * time.Millisecond)
				return errors.New("boom")
			}),
		)
		plan := closedPlan(2, 3*time.Second)
		plan.Threshold(
			ultron.For("ok").FailureRatio().AtMost(0),
			ultron.For("bad").FailureRatio().AtMost(0.9),
			ultron.ForAll().FailureRatio().AtMost(0.6),
			ultron.ForAll().FailureRatio().AtMost(0.4),
			ultron.ForAll().Throughput().AtLeast(19),
			ultron.For("ok").Throughput().AtLeast(15),
		)
		report := runLocal(t, plan, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{
			"ok failure ratio at most 0%":   ultron.VerdictPassed,
			"bad failure ratio at most 90%": ultron.VerdictFailed,
			"failure ratio at most 60%":     ultron.VerdictPassed,
			"failure ratio at most 40%":     ultron.VerdictFailed,
			"throughput at least 19/s":      ultron.VerdictPassed,
			"ok throughput at least 15/s":   ultron.VerdictFailed,
		})
	})
}

func TestDroppedRatioThreshold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// As in TestOpenModelDropsAttacksWhenTheMaximumOfVirtualUsersIsBusy:
		// half of the planned Attacks are Dropped.
		mix := mixOf(newAttacker("a", sleeping(29500*time.Millisecond)))
		plan := planOf(
			ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 1}, Exit: ultron.ExitAfter(39900 * time.Millisecond)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Second)},
		)
		plan.Threshold(ultron.ForAll().DroppedRatio().AtMost(0.5), ultron.ForAll().DroppedRatio().AtMost(0.4))
		report := runLocal(t, plan, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{
			"dropped ratio at most 50%": ultron.VerdictPassed,
			"dropped ratio at most 40%": ultron.VerdictFailed,
		})
		// The Closed Model drops nothing.
		assertVerdicts(t, report, 1, map[string]ultron.Verdict{
			"dropped ratio at most 50%": ultron.VerdictPassed,
			"dropped ratio at most 40%": ultron.VerdictPassed,
		})
	})
}

func TestNoWarningsIsMetByARunWithoutWarnings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plan := closedPlan(1, 2*time.Second)
		plan.Threshold(ultron.NoWarnings())
		report := runLocal(t, plan, mixOf(newAttacker("a", sleeping(100*time.Millisecond))))
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"no warnings": ultron.VerdictPassed})
		if ultron.ExitCode(report, nil) != 0 {
			t.Errorf("ExitCode = %d, want 0", ultron.ExitCode(report, nil))
		}
	})
}

func TestACustomThresholdDecidesOnTheStatisticsOfTheSteadySegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var seen []*ultron.SegmentReport
		custom := ultron.Custom("at least 25 Attacks", func(seg *ultron.SegmentReport) bool {
			seen = append(seen, seg)
			return seg.Total.Attacks >= 25
		})
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(3 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
		)
		plan.Threshold(custom)
		report := runLocal(t, plan, mixOf(newAttacker("a", sleeping(100*time.Millisecond))))
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"at least 25 Attacks": ultron.VerdictPassed})
		assertVerdicts(t, report, 1, map[string]ultron.Verdict{"at least 25 Attacks": ultron.VerdictFailed})
		if len(seen) != 2 || seen[0].Stage != 0 || seen[1].Stage != 1 || seen[0].Phase != ultron.PhaseSteady || !seen[0].Final {
			t.Errorf("the function saw %+v, want the final Steady segments of Stages 0 and 1", seen)
		}
	})
}

func TestAStageEndingDuringItsRampLeavesItsThresholdsUndecidedAndTheRunFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		plan := planOf(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 10, Ramp: time.Minute},
			Exit: ultron.ExitAfterAttacks(5),
		})
		plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0))
		report := runLocal(t, plan, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"failure ratio at most 0%": ultron.VerdictUndecided})
		if report.EndReason != ultron.EndCompleted || report.Verdict != ultron.VerdictFailed {
			t.Errorf("EndReason, Verdict = %q, %q; want completed, failed", report.EndReason, report.Verdict)
		}
		if code := ultron.ExitCode(report, nil); code != 1 {
			t.Errorf("ExitCode = %d, want 1", code)
		}
	})
}

func TestAnAbortedRunFailsAndJudgesOnlyTheSegmentsFinalizedBeforeTheAbort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Stage 0 ends at 2s and is judged; the user stops the Run at 3.5s,
		// during Stage 1, which is not judged on its partial data; Stage 2
		// never starts.
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Minute)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Minute)},
		)
		plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0))
		report := abortAfter(t, 3500*time.Millisecond, plan, mixOf(newAttacker("a", sleeping(100*time.Millisecond))))
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"failure ratio at most 0%": ultron.VerdictPassed})
		assertVerdicts(t, report, 1, map[string]ultron.Verdict{"failure ratio at most 0%": ultron.VerdictUndecided})
		assertVerdicts(t, report, 2, map[string]ultron.Verdict{"failure ratio at most 0%": ultron.VerdictUndecided})
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
		if code := ultron.ExitCode(report, context.Canceled); code != 2 {
			t.Errorf("ExitCode = %d, want 2", code)
		}
	})
}

func TestAThresholdIsWordedAsTheWebInterfaceWordsIt(t *testing.T) {
	for th, want := range map[*ultron.Threshold]string{
		ptr(ultron.For("login").P99().AtMost(200 * time.Millisecond)):     "login p99 at most 200 ms",
		ptr(ultron.ForAll().P999().AtMost(1290 * time.Millisecond)):       "p99.9 at most 1.29 s",
		ptr(ultron.ForAll().Quantile(0.5).AtMost(420 * time.Microsecond)): "p50 at most 0.42 ms",
		ptr(ultron.For("search").FailureRatio().AtMost(0.0125)):           "search failure ratio at most 1.25%",
		ptr(ultron.ForAll().Throughput().AtLeast(1500)):                   "throughput at least 1,500/s",
		ptr(ultron.ForAll().Throughput().AtLeast(0.5)):                    "throughput at least 0.5/s",
		ptr(ultron.ForAll().DroppedRatio().AtMost(0.001)):                 "dropped ratio at most 0.1%",
		ptr(ultron.NoWarnings()):                                          "no warnings",
	} {
		if got := th.String(); got != want {
			t.Errorf("%+v reads %q, want %q", th.Spec(), got, want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestExitCodeIsTwoWhenTheRunCouldNotRun(t *testing.T) {
	if code := ultron.ExitCode(nil, errors.New("no Mix")); code != 2 {
		t.Errorf("ExitCode = %d, want 2", code)
	}
}

func TestAPlanWithoutThresholdsPassesWhenItCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		report := runLocal(t, closedPlan(1, time.Second), mixOf(newAttacker("a", sleeping(100*time.Millisecond))))
		if report.Verdict != ultron.VerdictPassed || ultron.ExitCode(report, nil) != 0 {
			t.Errorf("Verdict, ExitCode = %q, %d; want passed, 0", report.Verdict, ultron.ExitCode(report, nil))
		}
	})
}

// failingAfter returns a Fire function that takes d and fails.
func failingAfter(d time.Duration) func(context.Context) error {
	return func(context.Context) error {
		time.Sleep(d)
		return errors.New("boom")
	}
}

func TestAThresholdSetToAbortOnFailAbortsTheRunAfterTheGracePeriodOfTheSteadySegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Every Attack fails. The Steady segment starts at 5s; the first ten
		// seconds of it are not checked, so the report at 15s aborts the Run.
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1, Ramp: 5 * time.Second}, Exit: ultron.ExitAfter(time.Minute)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Minute)},
		)
		plan.Threshold(
			ultron.ForAll().P99().AtMost(time.Second),
			ultron.ForAll().FailureRatio().AtMost(0.1).AbortOnFail(),
		)
		start := time.Now()
		report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mixOf(newAttacker("a", failingAfter(100*time.Millisecond)))))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if report.EndReason != ultron.EndThresholdFailed || !strings.Contains(report.EndDetail, "failure ratio at most 10%") {
			t.Errorf("EndReason, EndDetail = %q, %q; want the Threshold that failed", report.EndReason, report.EndDetail)
		}
		if got := report.EndTime.Sub(start); got != 15*time.Second {
			t.Errorf("the Run was aborted after %v, want 15s", got)
		}
		if !report.Stages[1].StartTime.IsZero() {
			t.Errorf("Stage 1 started at %v, want never", report.Stages[1].StartTime)
		}
		// Stage 0 was interrupted: none of its Thresholds is judged on its
		// partial data, the one that aborted the Run included.
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{
			"p99 at most 1 s": ultron.VerdictUndecided, "failure ratio at most 10%": ultron.VerdictUndecided})
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
		if code := ultron.ExitCode(report, err); code != 1 {
			t.Errorf("ExitCode = %d, want 1", code)
		}
	})
}

func TestTheGracePeriodOfAbortOnFailCanBeSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plan := closedPlan(1, time.Minute)
		plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0.1).AbortOnFail())
		start := time.Now()
		report := runLocal(t, plan, mixOf(newAttacker("a", failingAfter(100*time.Millisecond))), ultron.WithThresholdGracePeriod(2*time.Second))
		if report.EndReason != ultron.EndThresholdFailed {
			t.Errorf("EndReason = %q, want %q", report.EndReason, ultron.EndThresholdFailed)
		}
		if got := report.EndTime.Sub(start); got != 2*time.Second {
			t.Errorf("the Run was aborted after %v, want 2s", got)
		}
	})
}

func TestPlansWithInvalidThresholdsAreRejectedBeforeTheyStart(t *testing.T) {
	mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
	cases := map[string]struct {
		threshold ultron.Threshold
		want      string
	}{
		"unknown Attacker":          {ultron.For("nope").P99().AtMost(time.Second), `"nope"`},
		"Dropped of one Attacker":   {ultron.For("a").DroppedRatio().AtMost(0.1), "ForAll"},
		"quantile out of range":     {ultron.ForAll().Quantile(1.5).AtMost(time.Second), "quantile"},
		"ratio above 1":             {ultron.ForAll().FailureRatio().AtMost(2), "ratio"},
		"negative throughput":       {ultron.ForAll().Throughput().AtLeast(-1), "rate"},
		"custom without a function": {ultron.Custom("x", nil), "function"},
		"zero Threshold":            {ultron.Threshold{}, "Threshold"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			plan := closedPlan(1, time.Second)
			plan.Threshold(c.threshold)
			_, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Run error = %v, want one mentioning %q", err, c.want)
			}
			if code := ultron.ExitCode(nil, err); code != 2 {
				t.Errorf("ExitCode = %d, want 2", code)
			}
		})
	}
	t.Run("on a Stage", func(t *testing.T) {
		plan := planOf(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(time.Second), Thresholds: []ultron.Threshold{ultron.For("nope").P99().AtMost(time.Second)}})
		if _, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix)); err == nil || !strings.Contains(err.Error(), "stage 0") {
			t.Errorf("Run error = %v, want one naming stage 0", err)
		}
	})
}

func TestABuiltInThresholdCanBeBuiltBackFromItsSpec(t *testing.T) {
	for _, th := range []ultron.Threshold{
		ultron.For("login").P99().AtMost(200 * time.Millisecond).AbortOnFail(),
		ultron.ForAll().FailureRatio().AtMost(0.01),
		ultron.ForAll().Throughput().AtLeast(100),
		ultron.ForAll().DroppedRatio().AtMost(0.001),
		ultron.NoWarnings(),
	} {
		back, err := th.Spec().Threshold()
		if err != nil || back.Spec() != th.Spec() || back.String() != th.String() {
			t.Errorf("%v built back as %v, %v", th, back, err)
		}
	}
	if _, err := ultron.Custom("x", func(*ultron.SegmentReport) bool { return true }).Spec().Threshold(); err == nil {
		t.Error("a custom Threshold was built back from its spec, want an error")
	}
	if _, err := (ultron.ThresholdSpec{Kind: ultron.ThresholdQuantile, Quantile: 2}).Threshold(); err == nil {
		t.Error("an invalid spec was built, want an error")
	}
}

func TestBuiltInOutputsShowTheVerdicts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	synctest.Test(t, func(t *testing.T) {
		// shopPlan: one checkout in four fails; Attacks take at most 300ms.
		plan := shopPlan()
		plan.Threshold(ultron.ForAll().P99().AtMost(time.Second), ultron.For("checkout").FailureRatio().AtMost(0.1).AbortOnFail())
		var out bytes.Buffer
		report := runLocal(t, plan, shopMix(),
			ultron.WithOutput(ultron.NewJSONFileOutput(path)),
			ultron.WithOutput(ultron.NewConsoleOutput(&out)),
			ultron.WithThresholdGracePeriod(time.Second))
		if report.EndReason != ultron.EndThresholdFailed {
			t.Fatalf("EndReason = %q, want %q", report.EndReason, ultron.EndThresholdFailed)
		}

		// The console summary gives the verdict of the Run, why it ended and
		// the verdict of every Threshold under each Stage.
		summary := section(t, out.String(), `Run "shop" threshold failed after`, "")
		if !strings.Contains(summary[0], "FAILED") || !strings.Contains(strings.Join(summary, "\n"), report.EndDetail) {
			t.Errorf("summary header %q, want the verdict and %q", summary[0], report.EndDetail)
		}
		stage0 := strings.Join(section(t, strings.Join(summary, "\n"), "Stage 0", "Stage 1"), "\n")
		// Stage 0 was interrupted by the abort: its Thresholds are undecided.
		for _, want := range []string{"undecided  p99 at most 1 s", "undecided  checkout failure ratio at most 10%"} {
			if !strings.Contains(stage0, want) {
				t.Errorf("stage 0 summary has no %q:\n%s", want, stage0)
			}
		}
		stage1 := strings.Join(section(t, strings.Join(summary, "\n"), "Stage 1", ""), "\n")
		if !strings.Contains(stage1, "undecided") {
			t.Errorf("stage 1 summary has no undecided verdict:\n%s", stage1)
		}

		// The JSON file carries them, and decodes back to the same.
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ultron.DecodeReport(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("DecodeReport: %v", err)
		}
		if got.Verdict != ultron.VerdictFailed || got.EndDetail != report.EndDetail ||
			!reflect.DeepEqual(got.Stages[0].Thresholds, report.Stages[0].Thresholds) ||
			!reflect.DeepEqual(got.Stages[1].Thresholds, report.Stages[1].Thresholds) {
			t.Errorf("decoded verdicts %q, %+v; want %q, %+v", got.Verdict, got.Stages[0].Thresholds, report.Verdict, report.Stages[0].Thresholds)
		}
		if !strings.Contains(string(raw), `"Verdict": "failed"`) || !strings.Contains(string(raw), `"Kind": "failure_ratio"`) {
			t.Errorf("the JSON does not spell the verdicts and kinds as words")
		}
	})
}
