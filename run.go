package ultron

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
)

// Option configures Run.
type Option func(*config)

type config struct {
	mix            *Mix
	reportInterval time.Duration
	quantiles      []float64
	outputs        []Output
	outputTimeout  time.Duration
	labels         map[string]string

	stepLimit, categoryLimit, metricLimit int
	cleanupTimeout                        time.Duration
	lateTolerance                         time.Duration
	abortTimeout                          time.Duration
	finalize                              time.Duration
	startLagLimit                         time.Duration
	thresholdGrace                        time.Duration

	// minWorkers, expectedWorkers, workerWait and lossTimeout: see
	// WithMinWorkers, WithExpectedWorkers, WithWorkerWaitTimeout and
	// WithLossTimeout.
	minWorkers      int
	expectedWorkers int
	workerWait      time.Duration
	lossTimeout     time.Duration
	// transport, if set, is where Workers connect: the Run is distributed.
	// WithListener sets it up from netListener and serverOptions.
	transport     listener
	netListener   net.Listener
	serverOptions []grpc.ServerOption

	// beforeDispatch, if set, is handed to the Worker (see
	// worker.beforeDispatch).
	beforeDispatch func()

	// onController, if set, is handed the Controller before the Run starts.
	onController func(*controller)
}

const (
	defaultReportInterval  = time.Second
	defaultCleanupTimeout  = 10 * time.Second
	defaultLateTolerance   = time.Second
	defaultAbortTimeout    = 10 * time.Second
	defaultFinalizeTimeout = 30 * time.Second
	defaultStartLagLimit   = 100 * time.Millisecond
	defaultThresholdGrace  = 10 * time.Second
	defaultMinWorkers      = 1
	defaultWorkerWait      = 60 * time.Second
	defaultLossTimeout     = 5 * time.Second
)

// defaultQuantiles are the quantiles a time point carries unless
// WithQuantiles says otherwise: p50, p90, p95, p99 and p99.9.
var defaultQuantiles = []float64{0.5, 0.9, 0.95, 0.99, 0.999}

// WithMix gives the Run the Mix to execute. With a Mix and no Workers to
// connect to (see WithListener), Run works Local: the process runs a
// Controller and a Worker connected in-process, the same way a Controller
// and its Workers work over the network. In a distributed Run the Mix is
// optional: when given, every Worker must have the same Mix; otherwise the
// first Worker sets the Mix of the Run.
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

// WithLateTolerance sets how late an Open Model Attack may start: when the
// Worker reaches an Attack's planned moment later than this, for example
// because the load generator itself is overloaded, the Attack is Dropped
// instead of started. A later start within the tolerance starts at once and
// shows as Start Lag. The default is one second. Non-positive values are
// ignored.
func WithLateTolerance(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.lateTolerance = d
		}
	}
}

// WithLabels attaches labels to the Run. They appear in the Report and are
// handed to every Output as they are. It can be given several times; later
// values win.
func WithLabels(labels map[string]string) Option {
	return func(c *config) {
		if c.labels == nil {
			c.labels = make(map[string]string, len(labels))
		}
		for k, v := range labels {
			c.labels[k] = v
		}
	}
}

// WithAbortTimeout sets how long an aborted Run waits for the Fire calls in
// progress to return after their ctx was cancelled. Those that have not
// returned by then are given up on with a warning. The default is ten
// seconds. Non-positive values are ignored.
func WithAbortTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.abortTimeout = d
		}
	}
}

// WithStepLimit sets how many distinct Step names an Attacker may have; the
// names beyond it are counted as "(other)", with one warning. The default
// is 100. Non-positive values are ignored.
func WithStepLimit(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.stepLimit = n
		}
	}
}

// WithFinalizeTimeout sets how long the Attacks of a segment may go on once
// no new Attack can start in it (its Stage or Ramp ended): when the time is
// up, the ctx of those still in progress is cancelled, and they count as
// cancelled. The Controller waits that long plus one report period for
// every Worker to report the segment finished; then it finalizes the
// segment without the Workers still missing (SegmentReport.MissingWorkers).
// The default is 30 seconds. Non-positive values are ignored.
func WithFinalizeTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.finalize = d
		}
	}
}

// WithFailureCategoryLimit sets how many distinct Failure categories an
// Attacker may have; the categories beyond it are counted as "(other)",
// with one warning. The default is 50. Non-positive values are ignored.
func WithFailureCategoryLimit(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.categoryLimit = n
		}
	}
}

// WithStartLagWarning sets the Start Lag above which a time point raises a
// warning that the load generator may have become the bottleneck. The
// default is 100 milliseconds. Non-positive values are ignored.
func WithStartLagWarning(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.startLagLimit = d
		}
	}
}

// WithThresholdGracePeriod sets how long after its Steady segment starts a
// Stage is not checked against the Thresholds set to AbortOnFail, so that a
// few early figures do not abort the Run. The default is ten seconds.
// Negative values are ignored.
func WithThresholdGracePeriod(d time.Duration) Option {
	return func(c *config) {
		if d >= 0 {
			c.thresholdGrace = d
		}
	}
}

// WithMetricLimit sets how many distinct custom metric names (see Count and
// Observe) an Attacker may have; the metrics beyond it are dropped, with one
// warning. The default is 20. Non-positive values are ignored.
func WithMetricLimit(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.metricLimit = n
		}
	}
}

// WithCleanupTimeout sets how long a Worker waits, all together, for the
// states of its Virtual Users to close (see State) when it discards them.
// The default is ten seconds. Non-positive values are ignored.
func WithCleanupTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.cleanupTimeout = d
		}
	}
}

// WithMinWorkers sets the fewest Workers a distributed Run needs online. A
// Run does not start with fewer (Run returns ErrTooFewWorkers), and is
// aborted when fewer remain while it runs (EndTooFewWorkers). The default is
// 1. Values below 1 are ignored.
func WithMinWorkers(n int) Option {
	return func(c *config) {
		if n >= 1 {
			c.minWorkers = n
		}
	}
}

// WithExpectedWorkers makes a distributed Run wait until n Workers are
// online before it starts; it fails with ErrWorkerWaitTimeout if they are
// not there in time (see WithWorkerWaitTimeout). It is independent of
// WithMinWorkers. Without it, the Run of Run waits for the minimum, since its
// Workers can only connect once it began; a Run submitted to a resident
// Controller does not wait: it starts with the Workers online, or is refused
// at once with ErrTooFewWorkers when they are fewer than the minimum.
// Values below 1 are ignored.
func WithExpectedWorkers(n int) Option {
	return func(c *config) {
		if n >= 1 {
			c.expectedWorkers = n
		}
	}
}

// WithWorkerWaitTimeout sets how long a Run waits for the expected Workers
// (see WithExpectedWorkers). The default is 60 seconds. Non-positive values
// are ignored.
func WithWorkerWaitTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.workerWait = d
		}
	}
}

// WithLossTimeout sets how long the Controller and a Worker go without a
// message from each other before they consider the other lost. A lost
// Worker stops its load and discards its Virtual Users at once; the
// Controller lets it go one report period later and divides its load among
// the other Workers. The default is five seconds, and it is at least two
// report periods (see WithReportInterval). Non-positive values are ignored.
func WithLossTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.lossTimeout = d
		}
	}
}

// Run executes plan once and blocks until it ends, then returns the Report.
// A Plan that cannot be carried out is rejected before any load starts. If
// ctx ends first, Run aborts the Attacks in progress and returns what was
// reported so far together with the cause: the Attacks in progress are
// cancelled through their ctx, do not count, and the Report gives how many
// there were. A Threshold set to AbortOnFail aborts the Run the same way,
// but Run then returns no error: the Report says which Threshold did it.
// ExitCode turns the outcome into a process exit code.
//
// Run never exits the process and reads no command line, environment or
// configuration file; everything is configured through opts.
func Run(ctx context.Context, plan *Plan, opts ...Option) (*Report, error) {
	cfg := newConfig(opts)
	if err := plan.validateForRun(); err != nil {
		return nil, err
	}
	if err := cfg.check(plan); err != nil {
		return nil, err
	}

	// The nodes outlive ctx: when it ends, the Controller aborts the Run
	// through the Workers and waits for their last report.
	nodes, stopNodes := context.WithCancel(context.WithoutCancel(ctx))
	defer stopNodes()
	l, closeNodes := cfg.startNodes(nodes, true)
	defer closeNodes()

	c := newController(&cfg)
	if cfg.onController != nil {
		cfg.onController(c)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		c.serve(nodes, l)
	}()
	report, err := c.runPlan(ctx, plan)
	// Let the Workers go before the listener closes.
	stopNodes()
	<-served
	return report, err
}

// newConfig applies opts to the defaults.
func newConfig(opts []Option) config {
	cfg := config{
		reportInterval: defaultReportInterval,
		quantiles:      defaultQuantiles,
		outputTimeout:  defaultOutputTimeout,
		lateTolerance:  defaultLateTolerance,
		abortTimeout:   defaultAbortTimeout,
		finalize:       defaultFinalizeTimeout,
		startLagLimit:  defaultStartLagLimit,
		thresholdGrace: defaultThresholdGrace,
		stepLimit:      defaultStepLimit,
		categoryLimit:  defaultCategoryLimit,
		metricLimit:    defaultMetricLimit,
		cleanupTimeout: defaultCleanupTimeout,
		minWorkers:     defaultMinWorkers,
		workerWait:     defaultWorkerWait,
		lossTimeout:    defaultLossTimeout,
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	// Messages come once per report period: a shorter loss timeout would
	// lose the other side between two of them.
	cfg.lossTimeout = max(cfg.lossTimeout, 2*cfg.reportInterval)
	return cfg
}

// local reports whether the Controller runs its own Worker in-process.
func (cfg *config) local() bool {
	return cfg.transport == nil && cfg.netListener == nil
}

// check rejects a configuration the Controller cannot work with, and a Plan
// (nil for none) aimed at Attackers outside the Mix.
func (cfg *config) check(plan *Plan) error {
	if cfg.local() && cfg.mix == nil {
		return errors.New("ultron: no Mix to run; pass WithMix")
	}
	if cfg.mix != nil {
		if err := cfg.mix.validate(); err != nil {
			return err
		}
		if plan != nil {
			if err := plan.validateTargets(cfg.mix.names()); err != nil {
				return err
			}
		}
	}
	return nil
}

// startNodes returns the listener the Controller accepts Workers through:
// the gRPC server of WithListener, the transport of a test, or, Local, an
// in-process one with its Worker started; oneShot makes that Worker return
// after its first Run. The Worker runs until nodes ends; closeNodes closes
// the listener and waits for the Worker.
func (cfg *config) startNodes(nodes context.Context, oneShot bool) (l listener, closeNodes func()) {
	var wg sync.WaitGroup
	closeListener := func() {}
	l = cfg.transport
	switch {
	case cfg.netListener != nil:
		g := newGRPCListener(cfg.netListener, cfg.serverOptions...)
		l, closeListener = g, func() { g.Close() }
	case cfg.local():
		// Local: one Controller and one Worker over the in-process
		// transport.
		inProcess := newInProcessListener()
		l, closeListener = inProcess, func() { inProcess.Close() }
		wc := workerConfig{name: "local", oneShot: oneShot, dial: inProcess.Dial, beforeDispatch: cfg.beforeDispatch}
		wg.Go(func() { _ = runWorker(nodes, cfg.mix, &wc) })
	}
	return l, func() {
		closeListener()
		wg.Wait()
	}
}
