package ultron_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// recorder is an output that keeps everything it receives, in order.
type recorder struct {
	ultron.NopOutput
	mu     sync.Mutex
	calls  []string // "start", "point", "event", "end" in arrival order
	info   ultron.RunInfo
	points []ultron.TimePoint
	events []ultron.Event
	final  *ultron.Report

	// slowPoint, if set, is called for each time point before recording.
	slowPoint func(n int)
}

func (r *recorder) OnRunStart(_ context.Context, info ultron.RunInfo) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "start")
	r.info = info
	return nil
}

func (r *recorder) OnTimePoint(_ context.Context, p ultron.TimePoint) error {
	r.mu.Lock()
	n := len(r.points)
	r.mu.Unlock()
	if r.slowPoint != nil {
		r.slowPoint(n)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "point")
	r.points = append(r.points, p)
	return nil
}

func (r *recorder) OnEvent(_ context.Context, e ultron.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "event")
	r.events = append(r.events, e)
	return nil
}

func (r *recorder) OnRunEnd(_ context.Context, report *ultron.Report) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "end")
	r.final = report
	return nil
}

func (r *recorder) eventsOf(kind ultron.EventKind) []ultron.Event {
	var out []ultron.Event
	for _, e := range r.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func TestOutputReceivesRunStartTimePointsFinalizedSegmentsAndRunEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Stage 0: Ramp 0 → 1 over 1s, then Steady until 2s; the Attack
		// started at 1.4s completes at 2.8s, so Stage 0 Steady is finalized
		// only after that.
		mix := mixOf(newAttacker("a", sleeping(1400*time.Millisecond)))
		plan := planOf(
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1, Ramp: time.Second}, Exit: ultron.ExitAfter(2 * time.Second)},
			ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(3 * time.Second)},
		)
		rec := &recorder{}
		start := time.Now()
		report := runLocal(t, plan, mix, ultron.WithOutput(rec))

		rec.mu.Lock()
		defer rec.mu.Unlock()
		if rec.calls[0] != "start" || rec.calls[len(rec.calls)-1] != "end" {
			t.Errorf("calls = %v, want start first and end last", rec.calls)
		}
		if rec.info.Plan != "test" || len(rec.info.Stages) != 2 || !rec.info.StartTime.Equal(start) {
			t.Errorf("RunInfo = %+v", rec.info)
		}
		if rec.final != report {
			t.Error("OnRunEnd did not get the Report Run returned")
		}
		if len(rec.points) != len(report.TimeSeries) {
			t.Errorf("got %d time points, Report has %d", len(rec.points), len(report.TimeSeries))
		}

		// One event per segment, carrying the same figures as the Report.
		finalized := rec.eventsOf(ultron.EventSegmentFinalized)
		want := []*ultron.SegmentReport{report.Stages[0].Ramp, report.Stages[0].Steady, report.Stages[1].Steady}
		if len(finalized) != len(want) {
			t.Fatalf("got %d segment finalized events, want %d", len(finalized), len(want))
		}
		for i, e := range finalized {
			got, w := e.Segment, want[i]
			if got.Stage != w.Stage || got.Phase != w.Phase || !got.Final || got.Total != w.Total || got.StartTime != w.StartTime || got.EndTime != w.EndTime {
				t.Errorf("event %d segment = %+v, want %+v", i, got, w)
			}
		}
		if s0 := finalized[1]; s0.Time.Sub(start) < 2800*time.Millisecond || s0.Segment.Total.Attacks != 1 {
			t.Errorf("stage 0 Steady finalized at %v with %d Attacks; want after 2.8s, with the late Attack", s0.Time.Sub(start), s0.Segment.Total.Attacks)
		}
	})
}

func TestASlowOutputLosesOnlyItsOldestTimePoints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		start := time.Now()
		slow := &recorder{slowPoint: func(n int) {
			if n == 0 {
				time.Sleep(time.Until(start.Add(150 * time.Second)))
			}
		}}
		fast := &recorder{}
		report := runLocal(t, closedPlan(1, 200*time.Second), mix, ultron.WithOutput(slow), ultron.WithOutput(fast))

		if len(fast.points) != len(report.TimeSeries) {
			t.Errorf("fast output got %d points, want all %d", len(fast.points), len(report.TimeSeries))
		}
		n := len(slow.points)
		if n >= len(report.TimeSeries) || n < 2 {
			t.Fatalf("slow output got %d of %d points, want some dropped", n, len(report.TimeSeries))
		}
		// It kept the first point it was handling and the most recent ones.
		if slow.points[0].Time != report.TimeSeries[0].Time {
			t.Error("slow output's first point is not the Run's first")
		}
		tail := report.TimeSeries[len(report.TimeSeries)-(n-1):]
		for i, p := range slow.points[1:] {
			if p.Time != tail[i].Time {
				t.Fatalf("slow output's points after the first are not the latest ones")
			}
		}
		// One warning, seen by both outputs and kept in the Report; the
		// final Report still arrives.
		for name, rec := range map[string]*recorder{"slow": slow, "fast": fast} {
			if w := rec.eventsOf(ultron.EventWarning); len(w) != 1 || !strings.Contains(w[0].Message, "time point") {
				t.Errorf("%s output got warnings %+v, want one about dropped time points", name, w)
			}
			if rec.final == nil {
				t.Errorf("%s output got no final Report", name)
			}
		}
		if len(report.Events) != 1 || report.Events[0].Kind != ultron.EventWarning {
			t.Errorf("Report.Events = %+v, want the warning", report.Events)
		}
	})
}

// failing is an output whose every method fails.
type failing struct{ ultron.NopOutput }

func (failing) OnTimePoint(context.Context, ultron.TimePoint) error { return errors.New("disk full") }
func (failing) OnEvent(context.Context, ultron.Event) error         { return errors.New("disk full") }

func TestOutputErrorsBecomeAWarningAndDoNotAffectTheRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		rec := &recorder{}
		report := runLocal(t, closedPlan(1, 5050*time.Millisecond), mix, ultron.WithOutput(failing{}), ultron.WithOutput(rec))
		if report.Total.Attacks != 51 {
			t.Errorf("Attacks = %d, want 51", report.Total.Attacks)
		}
		var warnings int
		for _, e := range report.Events {
			if e.Kind == ultron.EventWarning && strings.Contains(e.Message, "disk full") {
				warnings++
			}
		}
		if warnings != 1 {
			t.Errorf("Report.Events = %+v, want one warning about the output error", report.Events)
		}
		if len(rec.eventsOf(ultron.EventWarning)) != 1 {
			t.Errorf("other output got warnings %+v, want the one", rec.eventsOf(ultron.EventWarning))
		}
	})
}

// stuck is an output that never finishes handling the final Report.
type stuck struct{ ultron.NopOutput }

func (stuck) OnRunEnd(ctx context.Context, _ *ultron.Report) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestRunWaitsForOutputsAtMostTheOutputTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The Stage ends at 5.05s and its last Attack completes at 5.1s,
		// when the final Report is ready.
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		for _, tc := range []struct {
			opts []ultron.Option
			want time.Duration
		}{
			{nil, 10 * time.Second},
			{[]ultron.Option{ultron.WithOutputTimeout(3 * time.Second)}, 3 * time.Second},
		} {
			start := time.Now()
			runLocal(t, closedPlan(1, 5050*time.Millisecond), mix, append(tc.opts, ultron.WithOutput(stuck{}))...)
			if waited := time.Since(start) - 5100*time.Millisecond; waited != tc.want {
				t.Errorf("Run returned %v after the final Report, want %v", waited, tc.want)
			}
		}
	})
}
