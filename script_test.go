package ultron_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// stepRow finds the row of the named Step under an Attacker row.
func stepRow(t *testing.T, row ultron.AttackerReport, name string) ultron.StepReport {
	t.Helper()
	for _, s := range row.Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("attacker %q has no row for step %q; it has %+v", row.Name, name, row.Steps)
	return ultron.StepReport{}
}

func TestStepsHaveTheirOwnRowsUnderTheirAttacker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Each Attack: "login" takes 100ms, then "pay" takes 300ms, of which
		// the nested "card" takes 200ms. Every second "pay" fails, but the
		// Attack returns nil all the same: only Fire's return value decides.
		errDeclined := errors.New("declined")
		n := 0
		var gotErrs []error
		mix := mixOf(newAttacker("checkout", func(ctx context.Context) error {
			n++
			_ = ultron.Step(ctx, "login", sleeping(100*time.Millisecond))
			err := ultron.Step(ctx, "pay", func(ctx context.Context) error {
				time.Sleep(100 * time.Millisecond)
				_ = ultron.Step(ctx, "card", sleeping(200*time.Millisecond))
				if n%2 == 0 {
					return errDeclined
				}
				return nil
			})
			gotErrs = append(gotErrs, err)
			return nil
		}))
		// One Virtual User, 400ms per Attack, 3.9s: 10 Attacks.
		report := runLocal(t, closedPlan(1, 3900*time.Millisecond), mix)

		row := segmentRow(t, report.Stages[0].Steady, "checkout")
		if row.Attacks != 10 || row.Failures != 0 {
			t.Errorf("checkout Attacks, Failures = %d, %d, want 10, 0", row.Attacks, row.Failures)
		}
		assertNear(t, "checkout p50", row.ServiceTime.Quantile(0.5), 400*time.Millisecond, 0.01)
		if len(row.Steps) != 3 {
			t.Errorf("checkout has %d Step rows, want 3", len(row.Steps))
		}
		for _, want := range []struct {
			name     string
			failures uint64
			d        time.Duration
		}{{"login", 0, 100 * time.Millisecond}, {"pay", 5, 300 * time.Millisecond}, {"card", 0, 200 * time.Millisecond}} {
			s := stepRow(t, row, want.name)
			if s.Count != 10 || s.Failures != want.failures {
				t.Errorf("step %s Count, Failures = %d, %d, want 10, %d", want.name, s.Count, s.Failures, want.failures)
			}
			if s.ServiceTime.Count() != 10-want.failures {
				t.Errorf("step %s successful ServiceTime count = %d, want %d", want.name, s.ServiceTime.Count(), 10-want.failures)
			}
			assertNear(t, "step "+want.name+" p50", s.ServiceTime.Quantile(0.5), want.d, 0.01)
		}
		if pay := stepRow(t, row, "pay"); pay.FailureServiceTime == nil || pay.FailureServiceTime.Count() != 5 {
			t.Errorf("pay FailureServiceTime = %+v, want 5 values", pay.FailureServiceTime)
		}
		// Steps also add up over the Run.
		if s := stepRow(t, attackerRow(t, report, "checkout"), "pay"); s.Count != 10 {
			t.Errorf("Run-level pay Count = %d, want 10", s.Count)
		}
		// The error of the function is handed back as is.
		for i, err := range gotErrs {
			if want := (i+1)%2 == 0; (err == errDeclined) != want || (err != nil && err != errDeclined) {
				t.Errorf("Step returned %v for Attack %d", err, i+1)
			}
		}
	})
}
