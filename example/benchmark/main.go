// Benchmark measures how many Attacks per second a single process drives
// with Attacks that do nothing but wait.
package main

import (
	"context"
	"os"
	"time"

	"github.com/jacexh/ultron/v3"
)

type benchmarkAttacker struct{}

func (benchmarkAttacker) Name() string { return "benchmark" }

func (benchmarkAttacker) Fire(context.Context) error {
	time.Sleep(10 * time.Millisecond)
	return nil
}

func main() {
	mix := ultron.NewMix()
	mix.Add(benchmarkAttacker{}, 1)
	plan := ultron.NewPlan("benchmark")
	plan.AddStages(ultron.Stage{
		Load: ultron.ClosedModel{Concurrency: 20000, Ramp: 50 * time.Second},
		Exit: ultron.ExitAfter(5 * time.Minute),
	})
	report, err := ultron.Run(context.Background(), plan, ultron.WithMix(mix), ultron.WithOutput(ultron.NewConsoleOutput(os.Stdout)))
	os.Exit(ultron.ExitCode(report, err))
}
