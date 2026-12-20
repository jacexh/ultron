package ultron_test

// Distributed Runs: one Controller and several Workers over the in-process
// transport of ultron.NewCluster, in virtual time.

import (
	"context"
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
