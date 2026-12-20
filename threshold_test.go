package ultron_test

import (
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
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"login p99 <= 150ms": ultron.VerdictPassed})
		if report.Verdict != ultron.VerdictPassed {
			t.Errorf("Verdict = %q, want passed", report.Verdict)
		}
		if code := ultron.ExitCode(report, nil); code != 0 {
			t.Errorf("ExitCode = %d, want 0", code)
		}

		fail := closedPlan(1, 3*time.Second)
		fail.Threshold(ultron.For("login").P99().AtMost(50 * time.Millisecond))
		report = runLocal(t, fail, mix)
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"login p99 <= 50ms": ultron.VerdictFailed})
		if report.Verdict != ultron.VerdictFailed {
			t.Errorf("Verdict = %q, want failed", report.Verdict)
		}
		if code := ultron.ExitCode(report, nil); code != 1 {
			t.Errorf("ExitCode = %d, want 1", code)
		}
	})
}
