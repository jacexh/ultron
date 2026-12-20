package ultron_test

import (
	"context"
	"fmt"
	"time"

	"github.com/jacexh/ultron/v3"
)

type account struct{ user, password string }

var accounts []account // loaded in main, before the Run

// Each Virtual User takes its own account: Virtual User i of Worker w uses
// a block of accounts reserved for that Worker. A Worker that reconnects
// gets a new, larger index, so reserve blocks for more Workers than run at
// once, or wrap the index around as below.
func ExampleVirtualUserIndex() {
	const perWorker = 1000 // the most Virtual Users one Worker runs
	fire := func(ctx context.Context) error {
		w, _ := ultron.WorkerIndex(ctx)
		vu, _ := ultron.VirtualUserIndex(ctx)
		acc := accounts[(w*perWorker+vu)%len(accounts)]
		_ = acc // log in with acc
		return nil
	}
	_ = fire
}

type shopSession struct{ token string }

func (s *shopSession) Close() error { return nil } // log out

// A user journey: log in once per Virtual User, then browse and check out in
// every Attack, with a pause that does not count as Service Time.
func ExampleStep() {
	fire := func(ctx context.Context) error {
		sess, err := ultron.State(ctx, func(ctx context.Context) (*shopSession, error) {
			var s shopSession
			err := ultron.Step(ctx, "login", func(ctx context.Context) error {
				s.token = "..." // call the login endpoint
				return nil
			})
			return &s, err
		})
		if err != nil {
			return err
		}
		if err := ultron.Step(ctx, "browse", func(ctx context.Context) error {
			ultron.Count(ctx, "items_seen", 20)
			return nil
		}); err != nil {
			return err
		}
		if err := ultron.Sleep(ctx, 2*time.Second); err != nil {
			return err
		}
		return ultron.Step(ctx, "checkout", func(ctx context.Context) error {
			_ = sess.token
			return fmt.Errorf("not implemented")
		})
	}
	_ = fire
}

// A one-shot Run for CI: Thresholds on every Stage and on one of them, a
// custom one, one that aborts the Run as soon as it fails, and the exit code
// from the outcome.
func ExampleExitCode() {
	plan := ultron.NewPlan("checkout")
	plan.AddStages(
		ultron.Stage{Load: ultron.ClosedModel{Concurrency: 200, Ramp: 30 * time.Second}, Exit: ultron.ExitAfter(5 * time.Minute)},
		ultron.Stage{
			Load:       ultron.OpenModel{ArrivalRate: 5000, Ramp: time.Minute},
			Exit:       ultron.ExitAfter(5 * time.Minute),
			Thresholds: []ultron.Threshold{ultron.ForAll().DroppedRatio().AtMost(0.001)},
		},
	)
	plan.Threshold(
		ultron.For("login").P99().AtMost(200*time.Millisecond),
		ultron.ForAll().FailureRatio().AtMost(0.01).AbortOnFail(),
		ultron.Custom("at least 1000 checkouts", func(seg *ultron.SegmentReport) bool {
			return seg.Total.Attacks >= 1000
		}),
	)
	run := func(ctx context.Context, mix *ultron.Mix) int {
		report, err := ultron.Run(ctx, plan, ultron.WithMix(mix))
		return ultron.ExitCode(report, err) // os.Exit it in main
	}
	_ = run
}
