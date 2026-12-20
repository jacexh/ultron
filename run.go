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
	quantiles      []float64
	outputs        []Output
	outputTimeout  time.Duration

	// onController, if set, is handed the Controller before the Run starts.
	onController func(*controller)
}

const defaultReportInterval = time.Second

// defaultQuantiles are the quantiles a time point carries unless
// WithQuantiles says otherwise: p50, p90, p95, p99 and p99.9.
var defaultQuantiles = []float64{0.5, 0.9, 0.95, 0.99, 0.999}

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

// WithQuantiles sets the quantiles of the Service Time that every time point
// carries, each in [0, 1]. The default is p50, p90, p95, p99 and p99.9.
// Values outside [0, 1] are ignored.
func WithQuantiles(qs ...float64) Option {
	return func(c *config) {
		c.quantiles = c.quantiles[:0:0]
		for _, q := range qs {
			if q >= 0 && q <= 1 {
				c.quantiles = append(c.quantiles, q)
			}
		}
	}
}

// WithOutput adds an Output that receives the results of the Run. It can be
// given several times.
func WithOutput(o Output) Option {
	return func(c *config) {
		if o != nil {
			c.outputs = append(c.outputs, o)
		}
	}
}

// WithOutputTimeout sets how long a Run waits at its end for the Outputs to
// handle the final Report. The default is ten seconds. Non-positive values
// are ignored.
func WithOutputTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.outputTimeout = d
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
	cfg := config{reportInterval: defaultReportInterval, quantiles: defaultQuantiles, outputTimeout: defaultOutputTimeout}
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

	c := &controller{plan: plan, cfg: &cfg}
	if cfg.onController != nil {
		cfg.onController(c)
	}
	report, err := c.run(ctx, l)
	cancel()
	return report, err
}
