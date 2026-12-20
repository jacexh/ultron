package ultron_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func TestSleepTimeCountsNeitherTowardsTheAttackNorItsSteps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Each Attack: Step "a" works 100ms and sleeps 1s through
		// ultron.Sleep; then the Attack sleeps 500ms more through
		// ultron.Sleep and 50ms through time.Sleep, which does count.
		mix := mixOf(newAttacker("journey", func(ctx context.Context) error {
			_ = ultron.Step(ctx, "a", func(ctx context.Context) error {
				time.Sleep(100 * time.Millisecond)
				return ultron.Sleep(ctx, time.Second)
			})
			if err := ultron.Sleep(ctx, 500*time.Millisecond); err != nil {
				return err
			}
			time.Sleep(50 * time.Millisecond)
			return nil
		}))
		// Each Attack takes 1.65s of wall time: 3 in 4s.
		report := runLocal(t, closedPlan(1, 4*time.Second), mix)

		row := segmentRow(t, report.Stages[0].Steady, "journey")
		if row.Attacks != 3 {
			t.Fatalf("Attacks = %d, want 3", row.Attacks)
		}
		if got := row.ServiceTime.Max(); got != 150*time.Millisecond {
			t.Errorf("Attack Service Time = %v, want 150ms", got)
		}
		if got := stepRow(t, row, "a").ServiceTime.Max(); got != 100*time.Millisecond {
			t.Errorf("Step Service Time = %v, want 100ms", got)
		}
	})
}

func TestStepNamesBeyondTheLimitAreCountedAsOtherWithOneWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Every Attack runs 103 distinct Steps; the default limit is 100.
		mix := mixOf(newAttacker("many", func(ctx context.Context) error {
			for i := range 103 {
				_ = ultron.Step(ctx, fmt.Sprintf("s%03d", i), func(context.Context) error { return nil })
			}
			time.Sleep(time.Second)
			return nil
		}))
		rec := &recorder{}
		report := runLocal(t, closedPlan(1, 2500*time.Millisecond), mix, ultron.WithOutput(rec))

		row := segmentRow(t, report.Stages[0].Steady, "many")
		if len(row.Steps) != 101 {
			t.Fatalf("%d Step rows, want 100 plus %q", len(row.Steps), ultron.OtherName)
		}
		if last := row.Steps[100]; last.Name != ultron.OtherName || last.Count != 3*3 {
			t.Errorf("last Step row = %s with Count %d, want %s with 9 (3 names × 3 Attacks)", last.Name, last.Count, ultron.OtherName)
		}
		if s := stepRow(t, row, "s099"); s.Count != 3 {
			t.Errorf("s099 Count = %d, want 3", s.Count)
		}
		warnings := warningsAbout(report, "Step names")
		if len(warnings) != 1 || !strings.Contains(warnings[0].Message, `"many"`) {
			t.Errorf("warnings about Step names = %+v, want one naming the Attacker", warnings)
		}
	})
}

// warningsAbout returns the warnings of report whose message contains s.
func warningsAbout(report *ultron.Report, s string) []ultron.Event {
	var out []ultron.Event
	for _, e := range report.Events {
		if e.Kind == ultron.EventWarning && strings.Contains(e.Message, s) {
			out = append(out, e)
		}
	}
	return out
}

type session struct {
	vu      int
	created int
	closed  *atomic.Int32
}

func (s *session) Close() error {
	s.closed.Add(1)
	return nil
}

func TestStateIsCreatedOncePerVirtualUserAndKeptAcrossStages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Two Virtual Users over two Stages. Creating the state takes 5s,
		// which does not count towards the Attack, and fails the first time
		// for Virtual User 0, which makes that Attack a Failure.
		var inits, closed atomic.Int32
		failedOnce := false
		var seen sync.Map // *session → Virtual User index
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			vu, _ := ultron.VirtualUserIndex(ctx)
			sess, err := ultron.State(ctx, func(ctx context.Context) (*session, error) {
				time.Sleep(5 * time.Second)
				if vu == 0 && !failedOnce {
					failedOnce = true
					return nil, errors.New("login failed")
				}
				return &session{vu: vu, created: int(inits.Add(1)), closed: &closed}, nil
			})
			if err != nil {
				time.Sleep(time.Second)
				return err
			}
			if prev, ok := seen.LoadOrStore(sess, vu); ok && prev != vu {
				t.Errorf("Virtual Users %d and %d share a state", prev, vu)
			}
			if sess.vu != vu {
				t.Errorf("Virtual User %d got the state of %d", vu, sess.vu)
			}
			time.Sleep(time.Second)
			return nil
		}))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfter(10 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfter(10 * time.Second)},
		)
		report := runLocal(t, plan, mix)

		if got := inits.Load(); got != 2 {
			t.Errorf("states created = %d, want 2 (one per Virtual User)", got)
		}
		row := attackerRow(t, report, "a")
		if row.Failures != 1 {
			t.Errorf("Failures = %d, want 1 (the failed init)", row.Failures)
		}
		if got := row.ServiceTime.Max(); got != time.Second {
			t.Errorf("max Service Time = %v, want 1s: creating the state does not count", got)
		}
		if got := row.FailureServiceTime.Max(); got != time.Second {
			t.Errorf("Service Time of the failed init = %v, want 1s", got)
		}
		if got := closed.Load(); got != 2 {
			t.Errorf("states closed after the Run = %d, want 2", got)
		}
	})
}

// slowSession takes a minute to close and records into the Attack it was
// created in while closing.
type slowSession struct {
	ctx    context.Context
	closed *atomic.Int32
}

func (s *slowSession) Close() error {
	ultron.Count(s.ctx, "closing", 1)
	_ = ultron.Step(s.ctx, "logout", func(context.Context) error { return nil })
	time.Sleep(time.Minute)
	s.closed.Add(1)
	return nil
}

func TestClosingStatesIsWaitedForAtMostTheCleanupTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var closed atomic.Int32
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			if _, err := ultron.State(ctx, func(ctx context.Context) (*slowSession, error) {
				return &slowSession{ctx: ctx, closed: &closed}, nil
			}); err != nil {
				return err
			}
			time.Sleep(time.Second)
			return nil
		}))
		start := time.Now()
		report := runLocal(t, closedPlan(3, 1500*time.Millisecond), mix, ultron.WithCleanupTimeout(4*time.Second))

		// The last Attacks complete at 2s; the Worker gives the states 4s.
		if got := time.Since(start); got != 6*time.Second {
			t.Errorf("Run returned after %v, want 6s", got)
		}
		if got := closed.Load(); got != 0 {
			t.Errorf("%d states finished closing before Run returned, want 0", got)
		}
		row := attackerRow(t, report, "a")
		if len(row.Steps) != 0 || len(row.Metrics) != 0 {
			t.Errorf("what Close recorded was counted: Steps %+v, Metrics %+v", row.Steps, row.Metrics)
		}
		// Let the abandoned Close calls end before the bubble does.
		time.Sleep(time.Minute)
		if got := closed.Load(); got != 3 {
			t.Errorf("%d states finished closing in the end, want 3", got)
		}
	})
}

func TestStatesAreClosedWhenTheRunIsStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var closed atomic.Int32
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			if _, err := ultron.State(ctx, func(ctx context.Context) (*session, error) {
				return &session{closed: &closed}, nil
			}); err != nil {
				return err
			}
			time.Sleep(time.Second)
			return nil
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		_, err := ultron.Run(ctx, closedPlan(4, 10*time.Second), ultron.WithMix(mix))
		if err == nil {
			t.Fatal("Run returned no error, want the cause of the stop")
		}
		if got := closed.Load(); got != 4 {
			t.Errorf("states closed = %d, want 4", got)
		}
	})
}

func TestAttacksKnowTheirWorkerAndVirtualUserIndexes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		vus := map[int]bool{}
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			w, okW := ultron.WorkerIndex(ctx)
			vu, okV := ultron.VirtualUserIndex(ctx)
			if !okW || !okV || w != 0 {
				t.Errorf("WorkerIndex, VirtualUserIndex = %d %v, %d %v; want 0 true, n true", w, okW, vu, okV)
			}
			mu.Lock()
			vus[vu] = true
			mu.Unlock()
			time.Sleep(time.Second)
			return nil
		}))
		runLocal(t, closedPlan(3, 2*time.Second), mix)
		if len(vus) != 3 || !vus[0] || !vus[1] || !vus[2] {
			t.Errorf("Virtual User indexes = %v, want 0, 1, 2", vus)
		}
		if _, ok := ultron.WorkerIndex(t.Context()); ok {
			t.Error("WorkerIndex outside an Attack reported ok")
		}
	})
}

func TestSkippedAttacksAreCountedOnlyAsSkippedAndStillThink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// One Virtual User, Think Time 1s, every Attack takes 1s and every
		// second one skips, after recording a Step and a metric. Attacks
		// start at 0, 2, 4 and 6s in a 7.5s Stage.
		n := 0
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			n++
			_ = ultron.Step(ctx, "s", sleeping(time.Second))
			ultron.Count(ctx, "c", 1)
			if n%2 == 0 {
				return ultron.ErrSkip
			}
			return nil
		}))
		plan := planOf(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1, ThinkTime: time.Second}, Exit: ultron.ExitAfter(7500 * time.Millisecond)})
		report := runLocal(t, plan, mix)

		seg := report.Stages[0].Steady
		row := segmentRow(t, seg, "a")
		if row.Attacks != 2 || row.Failures != 0 || row.Skipped != 2 {
			t.Errorf("Attacks, Failures, Skipped = %d, %d, %d; want 2, 0, 2", row.Attacks, row.Failures, row.Skipped)
		}
		if seg.Total.Skipped != 2 || report.Total.Skipped != 2 || report.Total.Attacks != 2 {
			t.Errorf("segment, Run Skipped = %d, %d; Run Attacks %d; want 2, 2, 2", seg.Total.Skipped, report.Total.Skipped, report.Total.Attacks)
		}
		if s := stepRow(t, row, "s"); s.Count != 2 {
			t.Errorf("Step Count = %d, want 2: a skipped Attack's Steps are not counted", s.Count)
		}
		if len(row.Metrics) != 1 || row.Metrics[0].Total != 2 {
			t.Errorf("Metrics = %+v, want c with Total 2", row.Metrics)
		}
	})
}

func TestSuccessesAndFailuresHaveSeparateDistributions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		mix := mixOf(newAttacker("a", func(context.Context) error {
			n++
			if n%2 == 0 {
				time.Sleep(3 * time.Second)
				return errors.New("slow failure")
			}
			time.Sleep(time.Second)
			return nil
		}))
		report := runLocal(t, closedPlan(1, 15*time.Second), mix)

		row := attackerRow(t, report, "a")
		if row.Attacks != 8 || row.Failures != 4 {
			t.Fatalf("Attacks, Failures = %d, %d, want 8, 4", row.Attacks, row.Failures)
		}
		if row.ServiceTime.Count() != 4 || row.ServiceTime.Max() != time.Second {
			t.Errorf("ServiceTime count %d, max %v; want 4, 1s", row.ServiceTime.Count(), row.ServiceTime.Max())
		}
		assertNear(t, "ServiceTime p99", row.ServiceTime.Quantile(0.99), time.Second, 0.01)
		if f := row.FailureServiceTime; f == nil || f.Count() != 4 || f.Min() != 3*time.Second || f.Max() != 3*time.Second {
			t.Errorf("FailureServiceTime = %+v, want 4 values of 3s", f)
		}
		var pointMax time.Duration
		for _, p := range report.TimeSeries {
			pointMax = max(pointMax, p.Attackers[0].Max)
		}
		if pointMax != time.Second {
			t.Errorf("largest time point Max = %v, want 1s: it follows the successful Attacks", pointMax)
		}
	})
}

// categorized is an error that names its own Failure category.
type categorized struct{ code int }

func (e categorized) Error() string           { return fmt.Sprintf("status %d", e.code) }
func (e categorized) FailureCategory() string { return fmt.Sprintf("http %d", e.code) }

func TestFailuresAreCountedByCategory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		long := strings.Repeat("é", 250)
		n := 0
		mix := mixOf(newAttacker("a", func(context.Context) error {
			n++
			time.Sleep(time.Second)
			switch {
			case n <= 3:
				return fmt.Errorf("wrapped: %w", categorized{503})
			case n <= 5:
				return errors.New(long)
			case n <= 6:
				return errors.New("connection refused")
			}
			return nil
		}))
		report := runLocal(t, closedPlan(1, 7500*time.Millisecond), mix)

		row := attackerRow(t, report, "a")
		want := []ultron.FailureCategory{{Name: "http 503", Count: 3}, {Name: strings.Repeat("é", 200), Count: 2}, {Name: "connection refused", Count: 1}}
		if !slices.Equal(row.FailureCategories, want) {
			t.Errorf("FailureCategories = %v, want %v", row.FailureCategories, want)
		}
	})
}

func TestFailureCategoriesBeyondTheLimitAreCountedAsOtherWithOneWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 55 distinct errors; the default limit is 50.
		n := 0
		mix := mixOf(newAttacker("a", func(context.Context) error {
			n++
			time.Sleep(time.Second)
			return fmt.Errorf("error %02d", n)
		}))
		report := runLocal(t, closedPlan(1, 54500*time.Millisecond), mix)

		row := attackerRow(t, report, "a")
		if len(row.FailureCategories) != 51 {
			t.Fatalf("%d categories, want 50 plus %q", len(row.FailureCategories), ultron.OtherName)
		}
		if c := row.FailureCategories[0]; c.Name != ultron.OtherName || c.Count != 5 {
			t.Errorf("most frequent category = %+v, want %s with 5", c, ultron.OtherName)
		}
		if w := warningsAbout(report, "Failure categories"); len(w) != 1 {
			t.Errorf("warnings about Failure categories = %+v, want one", w)
		}
	})
}

// logCounter is a slog handler that counts the records with a message.
type logCounter struct {
	msg string
	n   *atomic.Int32
}

func (h logCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h logCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.n.Add(1)
	}
	return nil
}
func (h logCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h logCounter) WithGroup(string) slog.Handler      { return h }

func TestAPanicIsAFailureOfCategoryPanicAndTheVirtualUserCarriesOn(t *testing.T) {
	var logged atomic.Int32
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(logCounter{msg: "ultron: Fire panicked", n: &logged}))

	synctest.Test(t, func(t *testing.T) {
		// One Virtual User panics in every Attack, at 1s, 2s, ..., 25s.
		mix := mixOf(newAttacker("a", func(context.Context) error {
			time.Sleep(time.Second)
			panic("boom")
		}))
		report := runLocal(t, closedPlan(1, 24500*time.Millisecond), mix)

		row := attackerRow(t, report, "a")
		if row.Attacks != 25 || row.Failures != 25 {
			t.Errorf("Attacks, Failures = %d, %d, want 25, 25", row.Attacks, row.Failures)
		}
		if want := []ultron.FailureCategory{{Name: ultron.CategoryPanic, Count: 25}}; !slices.Equal(row.FailureCategories, want) {
			t.Errorf("FailureCategories = %v, want %v", row.FailureCategories, want)
		}
		// The stack is logged at most once per 10s: at 1s, 11s and 21s.
		if got := logged.Load(); got != 3 {
			t.Errorf("panics logged = %d, want 3", got)
		}
	})
}

func TestAnAttackFailingAfterItsTimeoutIsAFailureOfCategoryTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// "polite" gives up when ctx ends; "stubborn" ignores ctx and
		// succeeds after 2s all the same: it is not stopped.
		mix := mixOf(
			newAttacker("polite", func(ctx context.Context) error {
				select {
				case <-time.After(2 * time.Second):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}),
			newAttacker("stubborn", sleeping(2*time.Second)),
		)
		plan := closedPlan(2, 3*time.Second)
		plan.SetAttackTimeout(500 * time.Millisecond)
		report := runLocal(t, plan, mix)

		polite := attackerRow(t, report, "polite")
		if polite.Failures == 0 || polite.Failures != polite.Attacks {
			t.Errorf("polite Attacks, Failures = %d, %d, want all Failures", polite.Attacks, polite.Failures)
		}
		if want := []ultron.FailureCategory{{Name: ultron.CategoryTimeout, Count: polite.Failures}}; !slices.Equal(polite.FailureCategories, want) {
			t.Errorf("polite FailureCategories = %v, want %v", polite.FailureCategories, want)
		}
		if f := polite.FailureServiceTime; f == nil || f.Max() != 500*time.Millisecond {
			t.Errorf("polite FailureServiceTime = %+v, want 500ms", f)
		}
		stubborn := attackerRow(t, report, "stubborn")
		if stubborn.Attacks == 0 || stubborn.Failures != 0 || stubborn.ServiceTime.Max() != 2*time.Second {
			t.Errorf("stubborn Attacks, Failures, max = %d, %d, %v; want some, 0, 2s", stubborn.Attacks, stubborn.Failures, stubborn.ServiceTime.Max())
		}
	})
}

func TestRunRejectsANegativeAttackTimeout(t *testing.T) {
	plan := closedPlan(1, time.Second)
	plan.SetAttackTimeout(-time.Second)
	if _, err := ultron.Run(t.Context(), plan, ultron.WithMix(mixOf(newAttacker("a", sleeping(time.Second))))); err == nil {
		t.Error("Run accepted a negative Attack timeout")
	}
}

// metricOf finds the custom metric named name in row.
func metricOf(t *testing.T, row ultron.AttackerReport, name string) ultron.MetricReport {
	t.Helper()
	for _, m := range row.Metrics {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("attacker %q has no metric %q; it has %+v", row.Name, name, row.Metrics)
	return ultron.MetricReport{}
}

func TestCustomMetricsAreSplitBySegmentAndAppearInTheTimeSeries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Each 1s Attack counts 100 bytes and observes a TTFB of 10, 20,
		// 30, ... Stage 0 (0..2.5s) gets the Attacks started at 0, 1 and
		// 2s; Stage 1 (2.5..4.5s) those started at 3 and 4s.
		n := 0
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			n++
			ultron.Count(ctx, "bytes", 100)
			ultron.Observe(ctx, "ttfb", float64(10*n))
			time.Sleep(time.Second)
			return nil
		}))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2500 * time.Millisecond)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
		)
		rec := &recorder{}
		report := runLocal(t, plan, mix, ultron.WithOutput(rec))

		for i, want := range []struct {
			total         int64
			rate          float64
			count         uint64
			minTTFB, maxT float64
		}{{300, 120, 3, 10, 30}, {200, 100, 2, 40, 50}} {
			row := segmentRow(t, report.Stages[i].Steady, "a")
			bytes := metricOf(t, row, "bytes")
			if bytes.Kind != ultron.MetricCount || bytes.Total != want.total || bytes.Values != nil {
				t.Errorf("stage %d bytes = %+v, want a counter of %d", i, bytes, want.total)
			}
			assertNear(t, "bytes rate", bytes.Rate, want.rate, 1e-9)
			ttfb := metricOf(t, row, "ttfb")
			if ttfb.Kind != ultron.MetricObserve || ttfb.Values == nil {
				t.Fatalf("stage %d ttfb = %+v, want an observed distribution", i, ttfb)
			}
			if v := ttfb.Values; v.Count() != want.count || v.Min() != want.minTTFB || v.Max() != want.maxT {
				t.Errorf("stage %d ttfb count, min, max = %d, %v, %v; want %d, %v, %v", i, v.Count(), v.Min(), v.Max(), want.count, want.minTTFB, want.maxT)
			}
		}
		if total := metricOf(t, attackerRow(t, report, "a"), "bytes").Total; total != 500 {
			t.Errorf("Run bytes = %d, want 500", total)
		}
		ttfb := metricOf(t, attackerRow(t, report, "a"), "ttfb").Values
		assertNear(t, "Run ttfb p50", ttfb.Quantile(0.5), 30, 0.01)

		// The time series carries them by completion time.
		var bytes int64
		var observed uint64
		var maxTTFB float64
		for _, p := range rec.final.TimeSeries {
			for _, m := range p.Attackers[0].Metrics {
				switch m.Kind {
				case ultron.MetricCount:
					bytes += m.Total
				case ultron.MetricObserve:
					observed += m.Count
					maxTTFB = max(maxTTFB, m.Max)
					if len(m.Quantiles) != 5 {
						t.Errorf("observed metric point has %d quantiles, want the 5 default ones", len(m.Quantiles))
					}
				}
			}
		}
		if bytes != 500 || observed != 5 || maxTTFB != 50 {
			t.Errorf("time series bytes, observations, max ttfb = %d, %d, %v; want 500, 5, 50", bytes, observed, maxTTFB)
		}
	})
}

func TestCustomMetricsBeyondTheLimitAreDroppedWithOneWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 22 names per Attack; the default limit is 20.
		mix := mixOf(newAttacker("a", func(ctx context.Context) error {
			for i := range 22 {
				ultron.Count(ctx, fmt.Sprintf("m%02d", i), 1)
			}
			time.Sleep(time.Second)
			return nil
		}))
		report := runLocal(t, closedPlan(1, 2500*time.Millisecond), mix)

		row := attackerRow(t, report, "a")
		if len(row.Metrics) != 20 || row.Metrics[19].Name != "m19" {
			t.Errorf("Metrics = %+v, want m00..m19", row.Metrics)
		}
		if w := warningsAbout(report, "custom metric names"); len(w) != 1 {
			t.Errorf("warnings about custom metrics = %+v, want one", w)
		}
	})
}

func TestRunLabelsAppearInTheReportAndReachOutputsAsTheyAre(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		labels := map[string]string{"env": "staging", "build": "1234"}
		rec := &recorder{}
		report := runLocal(t, closedPlan(1, time.Second), mixOf(newAttacker("a", sleeping(time.Second))),
			ultron.WithLabels(labels), ultron.WithOutput(rec))
		labels["env"] = "changed after the Run started"

		want := map[string]string{"env": "staging", "build": "1234"}
		if !maps.Equal(report.Labels, want) || !maps.Equal(rec.info.Labels, want) || !maps.Equal(rec.final.Labels, want) {
			t.Errorf("Labels in Report, RunInfo, final Report = %v, %v, %v; want %v", report.Labels, rec.info.Labels, rec.final.Labels, want)
		}
	})
}
