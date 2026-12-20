package ultron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// controller orchestrates a Plan over the Workers it accepts and adds up
// their statistics into the Report.
type controller struct {
	plan           *Plan
	reportInterval time.Duration
}

// run carries out the Plan with the single Worker that connects through l.
func (c *controller) run(ctx context.Context, l listener) (*Report, error) {
	conn, err := l.Accept(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	first, err := conn.Recv(ctx)
	if err != nil {
		return nil, err
	}
	if first.register == nil {
		return nil, errors.New("ultron: the Worker did not register")
	}
	mix := first.register.attackers
	if err := conn.Send(ctx, controllerMessage{welcome: &welcome{index: 0, reportInterval: c.reportInterval}}); err != nil {
		return nil, err
	}

	stage := c.plan.stages[0]
	load := stage.Load.(ClosedModel)
	if err := conn.Send(ctx, controllerMessage{share: &stageShare{stage: 0, concurrency: load.Concurrency}}); err != nil {
		return nil, err
	}
	start := time.Now()
	exit := time.NewTimer(stage.Exit.duration)
	defer exit.Stop()

	var recvErr error
	msgs := receive(ctx, conn, &recvErr)
	total := statsSet{}
	var end time.Time
	for {
		select {
		case <-ctx.Done():
			if end.IsZero() {
				end = time.Now()
			}
			return c.report(mix, total, start, end), context.Cause(ctx)

		case <-exit.C:
			end = time.Now()
			if err := conn.Send(ctx, controllerMessage{stop: &stopOrder{}}); err != nil {
				return nil, err
			}

		case m, ok := <-msgs:
			if !ok {
				if errors.Is(recvErr, io.EOF) {
					recvErr = errors.New("ultron: the Worker disconnected")
				}
				return nil, recvErr
			}
			if m.stats == nil {
				return nil, fmt.Errorf("ultron: unexpected message from the Worker: %+v", m)
			}
			total.merge(m.stats.stats)
			if m.stats.done {
				return c.report(mix, total, start, end), nil
			}
		}
	}
}

func (c *controller) report(mix []attackerWeight, total statsSet, start, end time.Time) *Report {
	r := &Report{Plan: c.plan.name, StartTime: start, EndTime: end}
	seconds := end.Sub(start).Seconds()
	for _, a := range mix {
		st := total.get(statKey{attacker: a.name})
		row := AttackerReport{
			Name:        a.name,
			Attacks:     st.attacks,
			Failures:    st.failures,
			ServiceTime: st.service.clone(),
		}
		if st.attacks > 0 {
			row.FailureRatio = float64(st.failures) / float64(st.attacks)
		}
		if seconds > 0 {
			row.Throughput = float64(st.attacks) / seconds
		}
		r.Attackers = append(r.Attackers, row)
	}
	return r
}
