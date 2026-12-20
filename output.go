package ultron

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Output receives the results of a Run as they come: built-in outputs and
// third-party ones (files, databases, dashboards) implement it. Outputs run
// on the Controller only.
//
// Each Output gets its own queue and goroutine, so a slow or failing Output
// affects neither the others nor the Run. When its queue is full, its oldest
// time points are dropped (with one warning); events and the final Report are
// never dropped. An error an Output returns is logged and the first one
// becomes a warning event; it does not change the Run's outcome.
//
// Embed NopOutput to implement only the methods of interest.
type Output interface {
	// OnRunStart is called first, when the load starts.
	OnRunStart(ctx context.Context, run RunInfo) error
	// OnTimePoint is called once per report period.
	OnTimePoint(ctx context.Context, p TimePoint) error
	// OnEvent is called for every event, including each segment being
	// finalized.
	OnEvent(ctx context.Context, e Event) error
	// OnRunEnd is called last, with the final Report. The Run waits for it
	// at most the output timeout (see WithOutputTimeout), then cancels ctx.
	OnRunEnd(ctx context.Context, r *Report) error
}

// RunInfo describes a Run that starts.
type RunInfo struct {
	// Plan is the name of the Plan.
	Plan string
	// Stages are the Stages of the Plan.
	Stages []Stage
	// StartTime is when the load starts.
	StartTime time.Time
	// Labels are the labels of the Run (see WithLabels).
	Labels map[string]string
}

// NopOutput is an Output that does nothing. Embed it in an Output to
// implement only some of the methods.
type NopOutput struct{}

func (NopOutput) OnRunStart(context.Context, RunInfo) error    { return nil }
func (NopOutput) OnTimePoint(context.Context, TimePoint) error { return nil }
func (NopOutput) OnEvent(context.Context, Event) error         { return nil }
func (NopOutput) OnRunEnd(context.Context, *Report) error      { return nil }

// outputQueueSize is how many time points an Output's queue holds.
const outputQueueSize = 64

const defaultOutputTimeout = 10 * time.Second

// outputSet dispatches to the Outputs of a Run.
type outputSet struct {
	queues []*outputQueue
	ctx    context.Context
	cancel context.CancelFunc
}

// newOutputSet starts one goroutine per Output. warn reports the failure of
// an Output as a warning event of the Run; it is called from the Output's
// goroutine, holding no lock of the outputSet.
func newOutputSet(ctx context.Context, outputs []Output, warn func(msg string)) *outputSet {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &outputSet{ctx: ctx, cancel: cancel}
	for i, o := range outputs {
		q := &outputQueue{
			out:    o,
			name:   fmt.Sprintf("output #%d (%T)", i, o),
			warn:   warn,
			signal: make(chan struct{}, 1),
			done:   make(chan struct{}),
		}
		s.queues = append(s.queues, q)
		go q.serve(ctx)
	}
	return s
}

func (s *outputSet) runStart(info RunInfo) {
	for _, q := range s.queues {
		q.push(outputItem{start: &info})
	}
}

// timePoint queues p for every Output. It returns a warning for each Output
// that just started dropping time points.
func (s *outputSet) timePoint(p TimePoint) []string {
	var warnings []string
	for _, q := range s.queues {
		if q.push(outputItem{point: &p}) {
			warnings = append(warnings, fmt.Sprintf("%s is too slow: dropping its oldest time points", q.name))
		}
	}
	return warnings
}

func (s *outputSet) event(e Event, fromOutput bool) {
	for _, q := range s.queues {
		q.push(outputItem{event: &e, fromOutput: fromOutput})
	}
}

// runEnd hands every Output the final Report and waits until they have all
// handled it, or timeout passed; then it cancels what is left.
func (s *outputSet) runEnd(r *Report, timeout time.Duration) {
	defer s.cancel()
	for _, q := range s.queues {
		q.push(outputItem{end: r})
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for _, q := range s.queues {
		select {
		case <-q.done:
		case <-deadline.C:
			slog.Warn("ultron: gave up waiting for outputs to handle the final Report", "timeout", timeout)
			return
		}
	}
}

// outputItem is one thing to hand an Output; exactly one field besides
// fromOutput is set.
type outputItem struct {
	start *RunInfo
	point *TimePoint
	event *Event
	end   *Report
	// fromOutput marks a warning about an Output; an error handling it is
	// only logged, so that failing Outputs cannot feed each other warnings.
	fromOutput bool
}

type outputQueue struct {
	out    Output
	name   string
	warn   func(msg string)
	signal chan struct{}
	done   chan struct{}

	mu      sync.Mutex
	items   []outputItem
	points  int // time points in items
	dropped int
	ended   bool
	failed  bool // an error was already reported as a warning
}

// push queues it. It reports whether a time point was dropped for the first
// time.
func (q *outputQueue) push(it outputItem) bool {
	q.mu.Lock()
	if q.ended {
		q.mu.Unlock()
		return false
	}
	firstDrop := false
	if it.point != nil {
		if q.points == outputQueueSize {
			i := slices.IndexFunc(q.items, func(it outputItem) bool { return it.point != nil })
			q.items = slices.Delete(q.items, i, i+1)
			q.points--
			q.dropped++
			firstDrop = q.dropped == 1
		}
		q.points++
	}
	if it.end != nil {
		q.ended = true
	}
	q.items = append(q.items, it)
	q.mu.Unlock()

	select {
	case q.signal <- struct{}{}:
	default:
	}
	return firstDrop
}

func (q *outputQueue) pop() (outputItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return outputItem{}, false
	}
	it := q.items[0]
	q.items = q.items[1:]
	if it.point != nil {
		q.points--
	}
	return it, true
}

func (q *outputQueue) serve(ctx context.Context) {
	defer close(q.done)
	for {
		it, ok := q.pop()
		if !ok {
			select {
			case <-q.signal:
				continue
			case <-ctx.Done():
				return
			}
		}
		var err error
		switch {
		case it.start != nil:
			err = q.out.OnRunStart(ctx, *it.start)
		case it.point != nil:
			err = q.out.OnTimePoint(ctx, *it.point)
		case it.event != nil:
			err = q.out.OnEvent(ctx, *it.event)
		case it.end != nil:
			err = q.out.OnRunEnd(ctx, it.end)
		}
		if err != nil {
			slog.Warn("ultron: output failed", "output", q.name, "error", err)
			if !it.fromOutput && it.end == nil && !q.failed {
				q.failed = true
				q.warn(fmt.Sprintf("%s failed: %v", q.name, err))
			}
		}
		if it.end != nil {
			q.mu.Lock()
			dropped := q.dropped
			q.mu.Unlock()
			if dropped > 0 {
				slog.Warn("ultron: output dropped time points", "output", q.name, "dropped", dropped)
			}
			return
		}
	}
}
