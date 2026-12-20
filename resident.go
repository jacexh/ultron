package ultron

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
)

// Controller is a resident Controller: it stays up and carries out the Plans
// submitted through its HTTP interface, one Run at a time, until its Serve
// ctx ends. It is the same Controller that Run uses once: Workers connect to
// it the same way (see WithListener; with a Mix and no listener it works
// Local, with an in-process Worker that stays for every Run), the options
// mean the same, and every Run is judged against its Thresholds the same
// way.
//
// Controller is an http.Handler serving
//
//   - the REST interface under /api/v1/ (described by the OpenAPI document
//     it serves at /api/v1/openapi.json): the state of the latest Run and a
//     stream of its changes, submitting and stopping a Run, its Report, the
//     default Plan and the Mix, and the Workers;
//   - the Prometheus metrics of the Runs at /metrics (see
//     PrometheusOutput), always;
//   - the Web interface at /.
//
// Mount it on the HTTP server of the process; the library does not listen
// for HTTP itself. The interface has no authentication: expose it only
// where the people who may run load tests can reach it.
type Controller struct {
	cfg         config
	defaultPlan *Plan
	ctl         *controller
	prom        *PrometheusOutput
	handler     http.Handler
	serving     atomic.Bool
}

// NewController returns a resident Controller configured with opts. plan is
// the default Plan it offers to the REST interface and the Web interface,
// which may change it before submitting it; nil means none. Unlike a Plan
// given to Run, it may have a last Stage that runs until stopped. The
// Controller does nothing until Serve is called.
func NewController(plan *Plan, opts ...Option) (*Controller, error) {
	cfg := newConfig(opts)
	if plan != nil {
		if err := plan.validate(); err != nil {
			return nil, err
		}
	}
	if err := cfg.check(plan); err != nil {
		return nil, err
	}
	prom := NewPrometheusOutput()
	cfg.outputs = append(cfg.outputs[:len(cfg.outputs):len(cfg.outputs)], prom)
	c := &Controller{cfg: cfg, defaultPlan: plan, prom: prom}
	c.ctl = newController(&c.cfg)
	if c.cfg.onController != nil {
		c.cfg.onController(c.ctl)
	}
	c.handler = c.newHandler()
	return c, nil
}

// Serve accepts Workers and carries out the Runs submitted through the HTTP
// interface until ctx ends; then it aborts the Run in progress, lets the
// Workers go and returns the cause of ctx. It can be called once.
func (c *Controller) Serve(ctx context.Context) error {
	if !c.serving.CompareAndSwap(false, true) {
		return errors.New("ultron: the Controller is already serving")
	}
	l, closeNodes := c.cfg.startNodes(ctx, false)
	defer closeNodes()
	c.ctl.serve(ctx, l)
	return context.Cause(ctx)
}

// ServeHTTP serves the HTTP interface of the Controller.
func (c *Controller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.handler.ServeHTTP(w, r)
}

// start submits plan and waits until its Run starts; expected, when
// positive, is the number of Workers it waits for. It returns why the Run
// could not start.
func (c *Controller) start(plan *Plan, expected int) error {
	ctx, cancel := context.WithCancel(context.Background())
	req := &runRequest{ctx: ctx, plan: plan, expected: expected, started: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		defer cancel()
		_, err := c.ctl.submit(req)
		done <- err
	}()
	select {
	case <-req.started:
		return nil
	case err := <-done:
		select {
		case <-req.started:
			return nil // it started, then ended at once
		default:
			return err
		}
	}
}
