package ultron

import (
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// segmentKey names one segment of a Stage: its Ramp or its Steady part.
type segmentKey struct {
	stage int
	phase Phase
}

// statKey is the key statistics are kept under: the segment the Attack
// started in, the Attacker, and the Step; step is empty for the row of the
// Attacks themselves.
type statKey struct {
	segment  segmentKey
	attacker string
	step     string
}

// attackStats aggregates the Results under one statKey: of Attacks when the
// key has no Step, of the Step's executions otherwise. A Step uses attacks,
// failures and the two distributions only.
type attackStats struct {
	attacks  uint64 // completed Attacks, successful or not
	failures uint64
	skipped  uint64        // Attacks that returned ErrSkip, counted nowhere else
	service  *Distribution // Service Time of the successful Attacks
	failed   *Distribution // Service Time of the Failures; nil until the first

	categories map[string]uint64             // Failures by category
	counters   map[string]int64              // custom metrics fed by Count
	observed   map[string]*ValueDistribution // custom metrics fed by Observe
	// response is the Response Time of the successful Attacks; nil unless
	// an Attack of the Open Model was recorded.
	response *Distribution
	// cancelled counts the Attacks cancelled before they completed; they
	// count nowhere else.
	cancelled uint64
}

func newAttackStats() *attackStats {
	return &attackStats{service: newDistribution()}
}

func (s *attackStats) record(d time.Duration, failed bool) {
	s.attacks++
	if !failed {
		s.service.add(d)
		return
	}
	s.failures++
	if s.failed == nil {
		s.failed = newDistribution()
	}
	s.failed.add(d)
}

func (s *attackStats) addCategory(name string, n uint64) {
	if s.categories == nil {
		s.categories = map[string]uint64{}
	}
	s.categories[name] += n
}

func (s *attackStats) addCount(name string, n int64) {
	if s.counters == nil {
		s.counters = map[string]int64{}
	}
	s.counters[name] += n
}

func (s *attackStats) observedOf(name string) *ValueDistribution {
	if s.observed == nil {
		s.observed = map[string]*ValueDistribution{}
	}
	d, ok := s.observed[name]
	if !ok {
		d = newValueDistribution()
		s.observed[name] = d
	}
	return d
}

// addResponse records the Response Time of a successful Open Model
// Attack.
func (s *attackStats) addResponse(d time.Duration) {
	if s.response == nil {
		s.response = newDistribution()
	}
	s.response.add(d)
}

func (s *attackStats) merge(o *attackStats) {
	s.attacks += o.attacks
	s.failures += o.failures
	s.skipped += o.skipped
	s.cancelled += o.cancelled
	s.service.merge(o.service)
	if o.failed != nil {
		if s.failed == nil {
			s.failed = newDistribution()
		}
		s.failed.merge(o.failed)
	}
	for name, n := range o.categories {
		s.addCategory(name, n)
	}
	for name, n := range o.counters {
		s.addCount(name, n)
	}
	for name, d := range o.observed {
		s.observedOf(name).merge(d)
	}
	if o.response != nil {
		if s.response == nil {
			s.response = newDistribution()
		}
		s.response.merge(o.response)
	}
}

// withResponse returns a copy of s whose Response Time is r.
func (s *attackStats) withResponse(r *Distribution) *attackStats {
	c := *s
	c.response = r
	return &c
}

// primary is the distribution the figures of a time point come from: the
// Response Time under the Open Model, the Service Time under the Closed one.
func (s *attackStats) primary() *Distribution {
	if s.response != nil {
		return s.response
	}
	return s.service
}

// statsSet is a set of statistics keyed by statKey. It is not safe for
// concurrent use.
type statsSet map[statKey]*attackStats

func (s statsSet) get(k statKey) *attackStats {
	st, ok := s[k]
	if !ok {
		st = newAttackStats()
		s[k] = st
	}
	return st
}

func (s statsSet) merge(o statsSet) {
	for k, st := range o {
		s.get(k).merge(st)
	}
}

// segment is the segment Virtual Users start their Attacks in, together with
// what the Stage asks of them between Attacks.
type segment struct {
	key       segmentKey
	thinkTime time.Duration
	// attackTimeout, if positive, bounds each Attack (see
	// Plan.SetAttackTimeout).
	attackTimeout time.Duration
}

// shardedStats is where Virtual Users record Results on a Worker. It has one
// shard per CPU, each guarded by its own lock; a Virtual User always records
// into the same shard, directly from its own goroutine.
//
// Each shard also counts the Attacks in progress per segment, so that the
// Worker can tell when a closed segment has no more data to come.
type shardedStats struct {
	shards []*statsShard
}

type statsShard struct {
	mu  sync.Mutex
	set statsSet
	// rowKey and row cache the row of set the last Attack went to: most
	// Attacks of a shard go to the same one.
	rowKey statKey
	row    *attackStats
	// hot is the segment the last Attacks started in and hotN how many of
	// them are in progress; inflight counts those of the other segments,
	// keeping an entry at zero rather than inserting it again.
	hot      segmentKey
	hotN     int
	inflight map[segmentKey]int
	lag      lagStats
}

// rowOf returns the row of set under k, which has no Step.
func (sh *statsShard) rowOf(k statKey) *attackStats {
	if sh.row == nil || sh.rowKey != k {
		sh.rowKey, sh.row = k, sh.set.get(k)
	}
	return sh.row
}

// addInflight adds d to the number of Attacks of seg in progress.
func (sh *statsShard) addInflight(seg segmentKey, d int) {
	switch {
	case seg == sh.hot:
		sh.hotN += d
	case sh.hotN == 0:
		// Nothing of the hot segment is in progress: seg takes its place.
		sh.hot, sh.hotN = seg, sh.inflight[seg]+d
		delete(sh.inflight, seg)
	default:
		sh.inflight[seg] += d
	}
}

func (sh *statsShard) inflightOf(seg segmentKey) int {
	if seg == sh.hot {
		return sh.hotN
	}
	return sh.inflight[seg]
}

// lagStats aggregates the Start Lag of the Open Model Attacks of a report
// period.
type lagStats struct {
	count uint64
	sum   float64 // nanoseconds; see Distribution.sum
	max   time.Duration
}

func (l *lagStats) add(d time.Duration) {
	l.count++
	l.sum += float64(d)
	l.max = max(l.max, d)
}

func (l *lagStats) merge(o lagStats) {
	l.count += o.count
	l.sum += o.sum
	l.max = max(l.max, o.max)
}

func (l lagStats) mean() time.Duration {
	if l.count == 0 {
		return 0
	}
	return time.Duration(math.Round(l.sum / float64(l.count)))
}

func newShardedStats() *shardedStats {
	n := runtime.GOMAXPROCS(0)
	s := &shardedStats{shards: make([]*statsShard, n)}
	for i := range s.shards {
		s.shards[i] = &statsShard{set: statsSet{}, inflight: map[segmentKey]int{}}
	}
	return s
}

// shard returns the shard for the Virtual User with the given index.
func (s *shardedStats) shard(vu int) *statsShard {
	return s.shards[vu%len(s.shards)]
}

// begin marks the start of an Attack in the current segment and returns that
// segment, or nil if there is none. Reading the current segment under the
// shard lock guarantees that once the Worker has replaced it, every later
// begin sees the replacement, so a closed segment gains no new Attacks.
func (sh *statsShard) begin(current *atomic.Pointer[segment]) *segment {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	seg := current.Load()
	if seg != nil {
		sh.addInflight(seg.key, 1)
	}
	return seg
}

// beginIn marks the start of an Attack in seg.
func (sh *statsShard) beginIn(seg segmentKey) {
	sh.mu.Lock()
	sh.addInflight(seg, 1)
	sh.mu.Unlock()
}

// flushOpen adds the closed Open Model Attack to sh under segment seg,
// with its Response Time: the Start Lag plus the Service Time.
func (sc *attackScope) flushOpen(sh *statsShard, seg segmentKey, lag time.Duration) {
	sc.flush(sh, seg)
	if sc.skipped {
		return
	}
	st := sh.rowOf(statKey{segment: seg, attacker: sc.attacker})
	if st.response == nil {
		st.response = newDistribution()
	}
	if !sc.failed {
		st.addResponse(lag + sc.elapsed)
	}
}

// finishOpen records the Result of an Open Model Attack that beginIn
// started, together with what it recorded into its scope, its Response Time
// and its Start Lag.
func (sh *statsShard) finishOpen(seg segmentKey, sc *attackScope, lag time.Duration) {
	sh.mu.Lock()
	sc.flushOpen(sh, seg, lag)
	sh.lag.add(lag)
	sh.inflightDone(seg)
	sh.mu.Unlock()
}

// cancel ends an Attack that was started under k and is being cancelled: it
// counts as cancelled and nowhere else, and is no longer in progress.
func (sh *statsShard) cancel(k statKey) {
	sh.mu.Lock()
	sh.rowOf(k).cancelled++
	sh.inflightDone(k.segment)
	sh.mu.Unlock()
}

// finish records the Result of an Attack that begin started, together with
// what the Attack recorded into its scope.
func (sh *statsShard) finish(seg segmentKey, sc *attackScope) {
	sh.mu.Lock()
	sc.flush(sh, seg)
	sh.inflightDone(seg)
	sh.mu.Unlock()
}

func (sh *statsShard) inflightDone(seg segmentKey) {
	sh.addInflight(seg, -1)
}

// idle reports whether no Attack of seg is in progress. Combined with a drain
// that follows it, it guarantees the drain holds every Result of seg.
func (s *shardedStats) idle(seg segmentKey) bool {
	busy := make([]bool, len(s.shards))
	s.locked(func(i int, sh *statsShard) {
		busy[i] = sh.inflightOf(seg) > 0
	})
	return !slices.Contains(busy, true)
}

// drain takes everything recorded since the previous drain, leaving the
// shards empty.
func (s *shardedStats) drain() (statsSet, lagStats) {
	sets := make([]statsSet, len(s.shards))
	lags := make([]lagStats, len(s.shards))
	s.locked(func(i int, sh *statsShard) {
		sets[i], lags[i] = sh.set, sh.lag
		sh.set, sh.lag = statsSet{}, lagStats{}
		sh.row = nil
	})
	out := statsSet{}
	var lag lagStats
	for i := range sets {
		out.merge(sets[i])
		lag.merge(lags[i])
	}
	return out, lag
}

// locked calls f on every shard while holding its lock, and returns once all
// the calls returned. Each shard is locked from a goroutine of its own, all
// at the same time, and released after f's result is handed back: with many
// Virtual Users ready to run, one may be holding a lock while waiting for a
// CPU, and so may whoever releases a lock others wait for. One after another,
// those waits added up to seconds, and the Worker's loop lost its Controller.
func (s *shardedStats) locked(f func(i int, sh *statsShard)) {
	var wg sync.WaitGroup
	wg.Add(len(s.shards))
	for i, sh := range s.shards {
		go func() {
			sh.mu.Lock()
			f(i, sh)
			wg.Done()
			sh.mu.Unlock()
		}()
	}
	wg.Wait()
}
