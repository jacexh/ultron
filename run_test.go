package ultron_test

import (
	"testing"
	"testing/synctest"
	"time"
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
