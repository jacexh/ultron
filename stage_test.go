package ultron_test

import (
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
