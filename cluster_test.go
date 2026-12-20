package ultron_test

// Distributed Runs: one Controller and several Workers over the in-process
// transport of ultron.NewCluster, in virtual time.

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// vuTracker is an Attacker that remembers, per Worker index, which Virtual
// Users ran Attacks and when.
type vuTracker struct {
	name string
	d    time.Duration

	mu  sync.Mutex
	vus map[int]map[int]bool // Worker index → Virtual User indexes
	// attacks counts, per Worker index, the Attacks started.
	attacks map[int]int
	// busy counts, per Worker index, the Attacks in progress; peak is the
	// highest busy count seen since the last reset.
	busy, peak map[int]int
}

func newTracker(name string, d time.Duration) *vuTracker {
	return &vuTracker{name: name, d: d, vus: map[int]map[int]bool{}, attacks: map[int]int{}, busy: map[int]int{}, peak: map[int]int{}}
}

func (a *vuTracker) Name() string { return a.name }

func (a *vuTracker) Fire(ctx context.Context) error {
	w, _ := ultron.WorkerIndex(ctx)
	vu, _ := ultron.VirtualUserIndex(ctx)
	a.mu.Lock()
	if a.vus[w] == nil {
		a.vus[w] = map[int]bool{}
	}
	a.vus[w][vu] = true
	a.attacks[w]++
	a.busy[w]++
	a.peak[w] = max(a.peak[w], a.busy[w])
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.busy[w]--
		a.mu.Unlock()
	}()
	return ultron.Sleep(ctx, a.d)
}

// busyNow returns the Attacks in progress per Worker index.
func (a *vuTracker) busyNow() map[int]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[int]int{}
	for w, n := range a.busy {
		if n > 0 {
			out[w] = n
		}
	}
	return out
}

func (a *vuTracker) vuCounts() map[int]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[int]int{}
	for w, vus := range a.vus {
		out[w] = len(vus)
	}
	return out
}

// workers starts one resident Worker per name on cluster. They run until the
// test ends.
func startWorkers(t *testing.T, cluster *ultron.Cluster, mix *ultron.Mix, names ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	for _, name := range names {
		wg.Go(func() { _ = ultron.RunWorker(ctx, mix, cluster.Worker(name)) })
	}
}

func equalCounts(got, want map[int]int) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

func TestConcurrencyIsSplitEvenlyWithTheRemainderGoingToTheFirstWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", 100*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		startWorkers(t, cluster, mix, "w1", "w2")

		report, err := ultron.Run(t.Context(), closedPlan(5, 2*time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got, want := a.vuCounts(), map[int]int{0: 3, 1: 2}; !equalCounts(got, want) {
			t.Errorf("Virtual Users per Worker = %v, want %v", got, want)
		}
		// 5 Virtual Users for 2s at 100ms per Attack.
		assertNear(t, "Attacks", int64(attackerRow(t, report, "a").Attacks), 100, 0.05)
	})
}

// startWorker starts one resident Worker on cluster and returns the function
// that stops it, as its process ending does, and the channel its RunWorker
// error arrives on.
func startWorker(t *testing.T, cluster *ultron.Cluster, mix *ultron.Mix, name string, opts ...ultron.WorkerOption) (stop func(), errc <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ch <- ultron.RunWorker(ctx, mix, cluster.Worker(name, opts...))
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop, ch
}

// runAsync starts Run in the background; the returned function waits for
// its outcome.
func runAsync(t *testing.T, plan *ultron.Plan, opts ...ultron.Option) func() (*ultron.Report, error) {
	t.Helper()
	type outcome struct {
		report *ultron.Report
		err    error
	}
	ch := make(chan outcome, 1)
	go func() {
		r, err := ultron.Run(t.Context(), plan, opts...)
		ch <- outcome{r, err}
	}()
	return func() (*ultron.Report, error) {
		o := <-ch
		return o.report, o.err
	}
}

func eventsOf(report *ultron.Report, kind ultron.EventKind) []ultron.Event {
	var out []ultron.Event
	for _, e := range report.Events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func TestWorkersRegisterWithTheirNameAndGetIndexesFromZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		result := runAsync(t, closedPlan(2, time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		startWorker(t, cluster, mix, "first")
		time.Sleep(time.Second) // "first" registers first
		startWorker(t, cluster, mix, "second")
		synctest.Wait()
		start := time.Now() // the Run starts once both are there

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(report.Workers) != 2 {
			t.Fatalf("Report.Workers = %+v, want 2", report.Workers)
		}
		for i, name := range []string{"first", "second"} {
			w := report.Workers[i]
			if w.Index != i || w.Name != name || w.Version == "" || !w.JoinTime.Equal(start) || !w.LeaveTime.IsZero() {
				t.Errorf("Report.Workers[%d] = %+v, want index %d named %q with a version, joined at the start, not left", i, w, i, name)
			}
		}
		if n := len(eventsOf(report, ultron.EventWorkerJoined)); n != 0 {
			t.Errorf("%d joined events, want none for the Workers there at the start", n)
		}
	})
}

func TestAWorkerWithAnotherMixIsRejectedWithTheReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		other := mixOf(newAttacker("b", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		startWorker(t, cluster, mix, "good")
		_, errc := startWorker(t, cluster, other, "bad")

		report, err := ultron.Run(t.Context(), closedPlan(2, 3*time.Second), cluster.Controller(), ultron.WithMix(mix))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		var rejected *ultron.RejectedError
		if err := <-errc; !errors.As(err, &rejected) || !strings.Contains(rejected.Reason, "Mix") {
			t.Errorf("RunWorker of the other Mix = %v, want a RejectedError about the Mix", err)
		}
		if len(report.Workers) != 1 || report.Workers[0].Name != "good" {
			t.Errorf("Report.Workers = %+v, want only the good one", report.Workers)
		}
	})
}

func TestWithoutAMixTheControllerTakesTheFirstWorkersMix(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		other := mixOf(newAttacker("a", sleeping(100*time.Millisecond)), newAttacker("b", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		result := runAsync(t, closedPlan(2, 3*time.Second), cluster.Controller())
		startWorker(t, cluster, mix, "first")
		time.Sleep(time.Second)
		_, errc := startWorker(t, cluster, other, "second")

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		var rejected *ultron.RejectedError
		if err := <-errc; !errors.As(err, &rejected) {
			t.Errorf("RunWorker of the second Mix = %v, want a RejectedError", err)
		}
		if len(report.Attackers) != 1 || report.Attackers[0].Name != "a" || report.Attackers[0].Attacks == 0 {
			t.Errorf("Report.Attackers = %+v, want the first Worker's Attacker a", report.Attackers)
		}
	})
}

func TestAWorkerOfAnotherProtocolVersionIsRejected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		startWorker(t, cluster, mix, "good")
		_, errc := startWorker(t, cluster, mix, "old", ultron.WithProtocolVersion(99))

		if _, err := ultron.Run(t.Context(), closedPlan(2, 3*time.Second), cluster.Controller()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		var rejected *ultron.RejectedError
		if err := <-errc; !errors.As(err, &rejected) || !strings.Contains(rejected.Reason, "protocol version 99") {
			t.Errorf("RunWorker = %v, want a RejectedError about protocol version 99", err)
		}
	})
}

func TestARunWaitsForTheExpectedWorkersAtMost60Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		startWorker(t, cluster, mix, "only")

		start := time.Now()
		report, err := ultron.Run(t.Context(), closedPlan(2, time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		if !errors.Is(err, ultron.ErrWorkerWaitTimeout) {
			t.Fatalf("Run error = %v, want ErrWorkerWaitTimeout", err)
		}
		if waited := time.Since(start); waited != 60*time.Second {
			t.Errorf("waited %v, want 60s", waited)
		}
		if code := ultron.ExitCode(report, err); code != 2 {
			t.Errorf("ExitCode = %d, want 2", code)
		}
	})
}

func TestARunStartsAsSoonAsTheExpectedWorkersAreThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		start := time.Now()
		result := runAsync(t, closedPlan(2, time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		startWorker(t, cluster, mix, "w1")
		time.Sleep(10 * time.Second)
		startWorker(t, cluster, mix, "w2")

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := report.StartTime.Sub(start); got != 10*time.Second {
			t.Errorf("the Run started after %v, want 10s", got)
		}
	})
}

func TestARunDoesNotStartWithFewerWorkersThanTheMinimum(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		startWorkers(t, cluster, mix, "w1", "w2")

		report, err := ultron.Run(t.Context(), closedPlan(2, time.Second), cluster.Controller(),
			ultron.WithExpectedWorkers(2), ultron.WithMinWorkers(3))
		if !errors.Is(err, ultron.ErrTooFewWorkers) || report != nil {
			t.Fatalf("Run = %v, %v; want no Report and ErrTooFewWorkers", report, err)
		}
		if code := ultron.ExitCode(report, err); code != 2 {
			t.Errorf("ExitCode = %d, want 2", code)
		}
	})
}

func TestWhenAWorkerLeavesTheOthersTakeOverItsLoadAndItsReportedDataStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", 100*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		stop0, _ := startWorker(t, cluster, mix, "w0")
		result := runAsync(t, closedPlan(4, 10*time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		time.Sleep(time.Second)
		startWorker(t, cluster, mix, "w1")

		time.Sleep(3*time.Second + 50*time.Millisecond) // 3s into the Run
		if got := a.busyNow(); !equalCounts(got, map[int]int{0: 2, 1: 2}) {
			t.Fatalf("busy Virtual Users per Worker = %v, want 2 and 2", got)
		}
		time.Sleep(450 * time.Millisecond) // just after w0's report at 3s
		stop0()
		left := time.Now()
		time.Sleep(time.Second + 50*time.Millisecond) // between two Attacks
		if got := a.busyNow(); !equalCounts(got, map[int]int{1: 4}) {
			t.Errorf("busy Virtual Users per Worker after w0 left = %v, want 4 on Worker 1", got)
		}

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		// w0 reported its Attacks up to 3s: 2 Virtual Users × 30 Attacks,
		// all counted; w1 ran 2 for 3.5s and 4 for 6.5s.
		a.mu.Lock()
		w0 := a.attacks[0]
		a.mu.Unlock()
		if w0 < 60 {
			t.Fatalf("Worker 0 started %d Attacks, want at least 60", w0)
		}
		assertNear(t, "Attacks", int64(attackerRow(t, report, "a").Attacks), 60+70+260, 0.03)

		leftEvents := eventsOf(report, ultron.EventWorkerLeft)
		if len(leftEvents) != 1 || leftEvents[0].Worker == nil || leftEvents[0].Worker.Index != 0 || !leftEvents[0].Time.Equal(left) {
			t.Errorf("left events = %+v, want Worker 0 at %v", leftEvents, left)
		}
		if n := len(eventsOf(report, ultron.EventRebalanced)); n != 1 {
			t.Errorf("%d rebalanced events, want 1", n)
		}
		if w := report.Workers[0]; !w.LeaveTime.Equal(left) {
			t.Errorf("Worker 0 LeaveTime = %v, want %v", w.LeaveTime, left)
		}
		if report.EndReason != ultron.EndCompleted {
			t.Errorf("EndReason = %q, want completed", report.EndReason)
		}
	})
}

func TestAWorkerJoiningMidStageTakesItsShareAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", 100*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		startWorker(t, cluster, mix, "w0")
		// The Ramp goes from 0 to 6 over 6s; w1 joins at 3s, when the
		// level is 3: from then on both follow half of the curve.
		result := runAsync(t, planOf(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 6, Ramp: 6 * time.Second},
			Exit: ultron.ExitAfter(10 * time.Second),
		}), cluster.Controller())
		time.Sleep(3*time.Second + 10*time.Millisecond)
		startWorker(t, cluster, mix, "w1")
		// The Virtual Users w0 gives up finish their Attack first.
		time.Sleep(150 * time.Millisecond)
		if got := a.busyNow(); !equalCounts(got, map[int]int{0: 1, 1: 1}) {
			t.Errorf("busy Virtual Users per Worker right after w1 joined = %v, want 1 and 1", got)
		}
		time.Sleep(4*time.Second + 45*time.Millisecond) // Steady, between two Attacks
		if got := a.busyNow(); !equalCounts(got, map[int]int{0: 3, 1: 3}) {
			t.Errorf("busy Virtual Users per Worker in Steady = %v, want 3 and 3", got)
		}

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		joined := eventsOf(report, ultron.EventWorkerJoined)
		if len(joined) != 1 || joined[0].Worker == nil || joined[0].Worker.Name != "w1" {
			t.Errorf("joined events = %+v, want w1", joined)
		}
		if n := len(eventsOf(report, ultron.EventRebalanced)); n != 1 {
			t.Errorf("%d rebalanced events, want 1", n)
		}
		if steady := report.Stages[0].Steady; steady == nil || !steady.Final {
			t.Errorf("Steady segment = %+v, want final", steady)
		}
	})
}

func TestARunIsAbortedWhenFewerWorkersThanTheMinimumRemain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		stop0, _ := startWorker(t, cluster, mix, "w0")
		startWorker(t, cluster, mix, "w1")
		plan := closedPlan(4, time.Minute)
		plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0))
		result := runAsync(t, plan, cluster.Controller(), ultron.WithExpectedWorkers(2), ultron.WithMinWorkers(2))
		time.Sleep(5 * time.Second)
		stop0()
		left := time.Now()

		report, err := result()
		if !errors.Is(err, ultron.ErrTooFewWorkers) {
			t.Fatalf("Run error = %v, want ErrTooFewWorkers", err)
		}
		if report == nil || report.EndReason != ultron.EndTooFewWorkers || report.EndDetail == "" {
			t.Fatalf("Report = %+v, want EndTooFewWorkers with a detail", report)
		}
		if !report.EndTime.Equal(left) {
			t.Errorf("EndTime = %v, want when w0 left, %v", report.EndTime, left)
		}
		if report.Attackers[0].Attacks == 0 {
			t.Error("no Attacks counted, want those reported before the abort")
		}
		assertVerdicts(t, report, 0, map[string]ultron.Verdict{"failure ratio at most 0%": ultron.VerdictUndecided})
		if code := ultron.ExitCode(report, err); code != 2 {
			t.Errorf("ExitCode = %d, want 2", code)
		}
	})
}

func TestALostWorkerStopsFirstThenTheControllerRebalancesAndItComesBackAsANewWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", 100*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		start := time.Now()
		result := runAsync(t, closedPlan(4, 20*time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		startWorker(t, cluster, mix, "w0")
		time.Sleep(10 * time.Millisecond)
		startWorker(t, cluster, mix, "w1")

		// Heartbeats and reports flow once per second; after the one at 3s
		// the network of w0 goes silent.
		time.Sleep(3*time.Second + 50*time.Millisecond - time.Since(start))
		cluster.Partition("w0")

		// w0 gives up 5s after it last heard from the Controller, and stops
		// its load at once; the Controller has not let it go yet.
		time.Sleep(4900 * time.Millisecond) // 7.95s
		if got := a.busyNow(); !equalCounts(got, map[int]int{0: 2, 1: 2}) {
			t.Errorf("busy Virtual Users at 7.95s = %v, want 2 and 2", got)
		}
		time.Sleep(100 * time.Millisecond) // 8.05s
		if got := a.busyNow(); !equalCounts(got, map[int]int{1: 2}) {
			t.Errorf("busy Virtual Users at 8.05s = %v, want only Worker 1's 2", got)
		}

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		left := eventsOf(report, ultron.EventWorkerLeft)
		if len(left) != 1 || left[0].Worker.Index != 0 || left[0].Time.Sub(start) <= 8*time.Second || !strings.Contains(left[0].Message, "lost") {
			t.Errorf("left events = %+v, want Worker 0 lost after 8s", left)
		}
		joined := eventsOf(report, ultron.EventWorkerJoined)
		if len(joined) != 1 || joined[0].Worker.Index != 2 || joined[0].Worker.Name != "w0" {
			t.Errorf("joined events = %+v, want w0 back as Worker 2", joined)
		}
		// In the end Workers 1 and 2 share the load.
		if got := a.vuCounts(); got[2] != 2 {
			t.Errorf("Virtual Users of Worker 2 = %d, want 2", got[2])
		}
		if len(report.Workers) != 3 || report.Workers[0].LeaveTime.IsZero() || !report.Workers[2].LeaveTime.IsZero() {
			t.Errorf("Report.Workers = %+v, want Workers 0 (left), 1 and 2", report.Workers)
		}
	})
}

func TestAWorkerWhoseSendsBlockStillStopsItsLoadAtTheLossTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", 100*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		start := time.Now()
		result := runAsync(t, closedPlan(4, 20*time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2))
		startWorker(t, cluster, mix, "w0")
		time.Sleep(10 * time.Millisecond)
		startWorker(t, cluster, mix, "w1")

		// After the messages at 3s the network of w0 stalls: what it sends
		// next, its report at 4s, never leaves.
		time.Sleep(3*time.Second + 50*time.Millisecond - time.Since(start))
		cluster.Clog("w0")

		// w0 still gives up 5s after it last heard from the Controller.
		time.Sleep(5 * time.Second) // 8.05s
		if got := a.busyNow(); !equalCounts(got, map[int]int{1: 2}) {
			t.Errorf("busy Virtual Users at 8.05s = %v, want only Worker 1's 2", got)
		}
		if _, err := result(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
}

func TestASegmentIsFinalizedWithoutTheWorkersThatDoNotReportInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		// w1 goes silent just before the Stage ends; it is not considered
		// lost for a minute, so the segment waits for it until the
		// finalization wait (2s) plus a report period ran out.
		result := runAsync(t, closedPlan(2, 5*time.Second), cluster.Controller(), ultron.WithExpectedWorkers(2),
			ultron.WithLossTimeout(time.Minute), ultron.WithFinalizeTimeout(2*time.Second))
		startWorker(t, cluster, mix, "w0")
		time.Sleep(10 * time.Millisecond)
		startWorker(t, cluster, mix, "w1")
		synctest.Wait()
		start := time.Now()
		time.Sleep(4500 * time.Millisecond)
		cluster.Partition("w1")

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if took := time.Since(start); took != 8*time.Second {
			t.Errorf("the Run returned after %v, want 8s", took)
		}
		steady := report.Stages[0].Steady
		if steady == nil || !steady.Final || len(steady.MissingWorkers) != 1 || steady.MissingWorkers[0] != 1 {
			t.Fatalf("Steady segment = %+v, want final without Worker 1", steady)
		}
		var warned bool
		for _, e := range eventsOf(report, ultron.EventWarning) {
			warned = warned || strings.Contains(e.Message, "without Workers 1 (w1)")
		}
		if !warned {
			t.Errorf("events = %+v, want a warning naming Worker 1", report.Events)
		}
		if report.EndReason != ultron.EndCompleted {
			t.Errorf("EndReason = %q, want completed", report.EndReason)
		}
	})
}

func TestArrivalRateAndMaxVirtualUsersAreSplitEvenly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", 50*time.Millisecond)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		startWorkers(t, cluster, mix, "w0", "w1")
		// 10/s overall, 5/s per Worker; at most 4 Virtual Users overall, 2
		// per Worker, while each Attack takes 50ms.
		report, err := ultron.Run(t.Context(), planOf(ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 10, MaxVirtualUsers: 4},
			Exit: ultron.ExitAfter(9900 * time.Millisecond),
		}), cluster.Controller(), ultron.WithExpectedWorkers(2))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		a.mu.Lock()
		perWorker := map[int]int{0: a.attacks[0], 1: a.attacks[1]}
		a.mu.Unlock()
		if !equalCounts(perWorker, map[int]int{0: 50, 1: 50}) {
			t.Errorf("Attacks per Worker = %v, want 50 each", perWorker)
		}
		if got := attackerRow(t, report, "a").Attacks; got != 100 {
			t.Errorf("Attacks = %d, want 100", got)
		}
	})
}

func TestMaxVirtualUsersCapEachWorkersShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTracker("a", time.Second)
		mix := mixOf(a)
		cluster := ultron.NewCluster()
		startWorkers(t, cluster, mix, "w0", "w1")
		// 20/s of one-second Attacks would need 20 Virtual Users; 6 are
		// allowed, 3 per Worker.
		if _, err := ultron.Run(t.Context(), planOf(ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 20, MaxVirtualUsers: 6},
			Exit: ultron.ExitAfter(5 * time.Second),
		}), cluster.Controller(), ultron.WithExpectedWorkers(2)); err != nil {
			t.Fatalf("Run: %v", err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if !equalCounts(a.peak, map[int]int{0: 3, 1: 3}) {
			t.Errorf("most Attacks in progress per Worker = %v, want 3 each", a.peak)
		}
	})
}

func TestAOneShotWorkerReturnsOnceItsRunIsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		_, errc := startWorker(t, cluster, mix, "w0", ultron.WithOneShot())

		report, err := ultron.Run(t.Context(), closedPlan(2, 3*time.Second), cluster.Controller())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		end := time.Now()
		if err := <-errc; err != nil {
			t.Errorf("RunWorker = %v, want nil", err)
		}
		if time.Since(end) != 0 || report.Attackers[0].Attacks == 0 {
			t.Errorf("the Worker returned %v after the Run, with %d Attacks; want at once, after some", time.Since(end), report.Attackers[0].Attacks)
		}
	})
}

func TestAOneShotWorkerGivesUpAfterAMinuteWithoutAController(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		start := time.Now()
		_, errc := startWorker(t, cluster, mix, "w0", ultron.WithOneShot())
		err := <-errc
		if !errors.Is(err, ultron.ErrControllerUnreachable) {
			t.Fatalf("RunWorker = %v, want ErrControllerUnreachable", err)
		}
		if waited := time.Since(start); waited < time.Minute || waited > time.Minute+10*time.Second {
			t.Errorf("gave up after %v, want about a minute", waited)
		}
	})
}

func TestTimePointsFollowTheTargetLevelAndTheWorkersOnline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		cluster := ultron.NewCluster()
		prom := ultron.NewPrometheusOutput()
		result := runAsync(t, planOf(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 4, Ramp: 4 * time.Second},
			Exit: ultron.ExitAfter(6 * time.Second),
		}), cluster.Controller(), ultron.WithExpectedWorkers(2), ultron.WithOutput(prom))
		stop0, _ := startWorker(t, cluster, mix, "w0")
		startWorker(t, cluster, mix, "w1")
		time.Sleep(4500 * time.Millisecond)
		stop0()
		time.Sleep(time.Second)
		synctest.Wait()
		samples := scrape(t, prom)
		if got := one(t, samples, "ultron_workers_online", nil); got != 1 {
			t.Errorf("ultron_workers_online = %v, want 1", got)
		}
		if got := one(t, samples, "ultron_target_concurrency", map[string]string{"stage": "0"}); got != 4 {
			t.Errorf("ultron_target_concurrency = %v, want 4", got)
		}

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		var levels []float64
		var workers []int
		for _, p := range report.TimeSeries {
			levels = append(levels, p.Level)
			workers = append(workers, p.Workers)
		}
		// One point per second, plus the last, shorter one when the Run ends.
		if want := []float64{1, 2, 3, 4, 4, 4, 4}; !slices.Equal(levels, want) {
			t.Errorf("levels = %v, want %v", levels, want)
		}
		if want := []int{2, 2, 2, 2, 1, 1, 1}; !slices.Equal(workers, want) {
			t.Errorf("Workers online = %v, want %v", workers, want)
		}

		// The Workers and their events survive the JSON encoding.
		var buf bytes.Buffer
		if err := ultron.EncodeReport(&buf, report); err != nil {
			t.Fatal(err)
		}
		decoded, err := ultron.DecodeReport(&buf)
		if err != nil {
			t.Fatal(err)
		}
		// Times are compared as instants: a decoded time carries another
		// *time.Location than the original when the zone is UTC.
		sameWorker := func(a, b ultron.WorkerStatus) bool {
			joined, left := a.JoinTime.Equal(b.JoinTime), a.LeaveTime.Equal(b.LeaveTime)
			a.JoinTime, a.LeaveTime, b.JoinTime, b.LeaveTime = time.Time{}, time.Time{}, time.Time{}, time.Time{}
			return joined && left && a == b
		}
		if !slices.EqualFunc(decoded.Workers, report.Workers, sameWorker) {
			t.Errorf("decoded Workers = %+v, want %+v", decoded.Workers, report.Workers)
		}
		left := eventsOf(decoded, ultron.EventWorkerLeft)
		if len(left) != 1 || left[0].Worker == nil || left[0].Worker.Name != "w0" || len(eventsOf(decoded, ultron.EventRebalanced)) != 1 {
			t.Errorf("decoded events = %+v, want w0 leaving and a Rebalance", decoded.Events)
		}
	})
}

func TestALongReportIntervalStretchesTheLossTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Messages come every 10s, more than the 5s loss timeout: the
		// timeout stretches to two report periods instead of losing the
		// Worker between two of them.
		mix := mixOf(newAttacker("a", sleeping(100*time.Millisecond)))
		report := runLocal(t, closedPlan(1, time.Minute), mix, ultron.WithReportInterval(10*time.Second))
		if n := len(eventsOf(report, ultron.EventWorkerLeft)); n != 0 || report.EndReason != ultron.EndCompleted {
			t.Errorf("%d Workers left, EndReason %q; want none, completed", n, report.EndReason)
		}
	})
}
