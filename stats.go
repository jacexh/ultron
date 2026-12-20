package ultron

import (
	"runtime"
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
// started in and the Attacker. Steps will extend it.
type statKey struct {
	segment  segmentKey
	attacker string
}

// attackStats aggregates the Results of the Attacks under one statKey.
type attackStats struct {
	attacks  uint64 // completed Attacks, successful or not
	failures uint64
	service  *Distribution // Service Time of the successful Attacks
}

func newAttackStats() *attackStats {
	return &attackStats{service: newDistribution()}
}

func (s *attackStats) record(d time.Duration, failed bool) {
	s.attacks++
	if failed {
		s.failures++
		return
	}
	s.service.add(d)
}

func (s *attackStats) merge(o *attackStats) {
	s.attacks += o.attacks
	s.failures += o.failures
	s.service.merge(o.service)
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
	mu       sync.Mutex
	set      statsSet
	inflight map[segmentKey]int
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
		sh.inflight[seg.key]++
	}
	return seg
}

// finish records the Result of an Attack that begin started.
func (sh *statsShard) finish(k statKey, d time.Duration, failed bool) {
	sh.mu.Lock()
	sh.set.get(k).record(d, failed)
	sh.inflightDone(k.segment)
	sh.mu.Unlock()
}

// abandon ends an Attack that begin started without recording it.
func (sh *statsShard) abandon(seg segmentKey) {
	sh.mu.Lock()
	sh.inflightDone(seg)
	sh.mu.Unlock()
}

func (sh *statsShard) inflightDone(seg segmentKey) {
	if sh.inflight[seg]--; sh.inflight[seg] == 0 {
		delete(sh.inflight, seg)
	}
}

// idle reports whether no Attack of seg is in progress. Combined with a drain
// that follows it, it guarantees the drain holds every Result of seg.
func (s *shardedStats) idle(seg segmentKey) bool {
	for _, sh := range s.shards {
		sh.mu.Lock()
		n := sh.inflight[seg]
		sh.mu.Unlock()
		if n > 0 {
			return false
		}
	}
	return true
}

// drain takes everything recorded since the previous drain, leaving the
// shards empty.
func (s *shardedStats) drain() statsSet {
	out := statsSet{}
	for _, sh := range s.shards {
		sh.mu.Lock()
		set := sh.set
		sh.set = statsSet{}
		sh.mu.Unlock()
		out.merge(set)
	}
	return out
}
