package ultron

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Option configures Run.
type Option func(*config)

type config struct {
	mix            *Mix
	reportInterval time.Duration
}

const defaultReportInterval = time.Second

// WithMix gives the Run the Mix to execute. With a Mix, Run works Local: the
// process runs a Controller and a Worker connected in-process.
func WithMix(m *Mix) Option {
	return func(c *config) { c.mix = m }
}

// WithReportInterval sets how often Workers report their statistics to the
// Controller. The default is one second. Non-positive values are ignored.
func WithReportInterval(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.reportInterval = d
		}
	}
}

// Run executes plan once and blocks until it ends, then returns the Report.
// A Plan that cannot be carried out is rejected before any load starts. If
// ctx ends first, Run aborts the Attacks in progress and returns what was
// reported so far together with the cause.
//
// Run never exits the process and reads no command line, environment or
// configuration file; everything is configured through opts.
func Run(ctx context.Context, plan *Plan, opts ...Option) (*Report, error) {
	cfg := config{reportInterval: defaultReportInterval}
	for _, opt := range opts {
		opt(&cfg)
	}
	if err := plan.validateForRun(); err != nil {
		return nil, err
	}
	if cfg.mix == nil {
		return nil, errors.New("ultron: no Mix to run; pass WithMix")
	}
	if err := cfg.mix.validate(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Local: one Controller and one Worker over the in-process transport.
	l := newInProcessListener()
	var wg sync.WaitGroup
	defer wg.Wait()
	w := newWorker(cfg.mix)
	wg.Go(func() { _ = w.run(ctx, l.Dial()) })

	c := &controller{plan: plan, reportInterval: cfg.reportInterval}
	report, err := c.run(ctx, l)
	cancel()
	return report, err
}
