package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// worker runs Virtual Users for the Controller it is connected to and
// reports their statistics once per report period.
type worker struct {
	mix   *Mix
	seq   []*mixEntry
	stats *shardedStats
}

func newWorker(mix *Mix) *worker {
	return &worker{mix: mix, seq: mix.sequence(), stats: newShardedStats()}
}

// run serves one connection to a Controller until the Controller closes it
// or ctx ends.
func (w *worker) run(ctx context.Context, c workerConn) error {
	defer c.Close()

	reg := &registration{}
	for _, e := range w.mix.entries {
		reg.attackers = append(reg.attackers, attackerWeight{name: e.name, weight: e.weight})
	}
	if err := c.Send(ctx, workerMessage{register: reg}); err != nil {
		return err
	}
	first, err := c.Recv(ctx)
	if err != nil {
		return err
	}
	if first.welcome == nil {
		return errors.New("ultron: the Controller did not welcome the Worker")
	}

	var recvErr error
	msgs := receive(ctx, c, &recvErr)
	ticker := time.NewTicker(first.welcome.reportInterval)
	defer ticker.Stop()

	vus := newVUPool(w)
	defer vus.abort()

	var seq uint64
	report := func(done bool) error {
		seq++
		return c.Send(ctx, workerMessage{stats: &statsReport{seq: seq, stats: w.stats.drain(), done: done}})
	}

	var stopped <-chan struct{} // closed once the Virtual Users stopped
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)

		case <-ticker.C:
			if err := report(false); err != nil {
				return err
			}

		case <-stopped:
			stopped = nil
			if err := report(true); err != nil {
				return err
			}

		case m, ok := <-msgs:
			if !ok {
				if errors.Is(recvErr, io.EOF) {
					return nil
				}
				return recvErr
			}
			switch {
			case m.share != nil:
				vus.scale(ctx, m.share.concurrency)
			case m.stop != nil:
				stopped = vus.stop()
			default:
				return fmt.Errorf("ultron: unexpected message from the Controller: %+v", m)
			}
		}
	}
}

// vuPool holds the Virtual Users of a Worker.
type vuPool struct {
	w       *worker
	n       int
	halt    chan struct{} // closed to let Virtual Users finish and stop
	cancel  context.CancelFunc
	running sync.WaitGroup
}

func newVUPool(w *worker) *vuPool {
	return &vuPool{w: w, halt: make(chan struct{})}
}

// scale starts Virtual Users until there are n of them.
func (p *vuPool) scale(ctx context.Context, n int) {
	if p.cancel == nil {
		ctx, p.cancel = context.WithCancel(ctx)
	}
	for ; p.n < n; p.n++ {
		vu := &virtualUser{
			index:  p.n,
			cursor: newMixCursor(p.w.seq, p.n),
			shard:  p.w.stats.shard(p.n),
		}
		p.running.Go(func() { vu.run(ctx, p.halt) })
	}
}

// stop lets every Virtual User finish its current Attack and stop. The
// returned channel is closed once all of them have stopped.
func (p *vuPool) stop() <-chan struct{} {
	close(p.halt)
	done := make(chan struct{})
	go func() {
		p.running.Wait()
		close(done)
	}()
	return done
}

// abort cancels the Attacks in progress and waits for every Virtual User to
// return.
func (p *vuPool) abort() {
	if p.cancel != nil {
		p.cancel()
	}
	p.running.Wait()
}

// virtualUser executes Attacks one after another and records their Results
// into its shard.
type virtualUser struct {
	index  int
	cursor *mixCursor
	shard  *statsShard
}

func (vu *virtualUser) run(ctx context.Context, halt <-chan struct{}) {
	for {
		select {
		case <-halt:
			return
		case <-ctx.Done():
			return
		default:
		}
		e := vu.cursor.next()
		start := time.Now()
		err := e.attacker.Fire(ctx)
		elapsed := time.Since(start)
		if ctx.Err() != nil {
			// The Run was aborted; a cancelled Attack is not counted.
			return
		}
		vu.shard.record(statKey{attacker: e.name}, elapsed, err != nil)
	}
}
