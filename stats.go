package ultron

import (
	"runtime"
	"sync"
	"time"
)

// statKey is the key statistics are kept under. Stage segments and Steps
// will extend it.
type statKey struct {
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

// shardedStats is where Virtual Users record Results on a Worker. It has one
// shard per CPU, each guarded by its own lock; a Virtual User always records
// into the same shard, directly from its own goroutine.
type shardedStats struct {
	shards []*statsShard
}

type statsShard struct {
	mu  sync.Mutex
	set statsSet
}

func newShardedStats() *shardedStats {
	n := runtime.GOMAXPROCS(0)
	s := &shardedStats{shards: make([]*statsShard, n)}
	for i := range s.shards {
		s.shards[i] = &statsShard{set: statsSet{}}
	}
	return s
}

// shard returns the shard for the Virtual User with the given index.
func (s *shardedStats) shard(vu int) *statsShard {
	return s.shards[vu%len(s.shards)]
}

func (sh *statsShard) record(k statKey, d time.Duration, failed bool) {
	sh.mu.Lock()
	sh.set.get(k).record(d, failed)
	sh.mu.Unlock()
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
