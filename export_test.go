package ultron

import (
	"context"
	"sync"
)

// WithSnapshot hands f the function that queries the Report of the Run in
// progress, as the REST interface will.
func WithSnapshot(f func(query func() *Report)) Option {
	return func(c *config) { c.onController = func(ctl *controller) { f(ctl.snapshot) } }
}

// WithSchedulerStall has the Open Model scheduler call f each time it wakes
// up, before it reads the clock, so that a test can make the Worker late.
func WithSchedulerStall(f func()) Option {
	return func(c *config) { c.beforeDispatch = f }
}

// Cluster is an in-process network for distributed Runs in tests: a Run
// given Controller() takes the Workers that RunWorker connects with
// Worker(name).
type Cluster struct {
	l *inProcessListener

	mu    sync.Mutex
	pipes map[string][]*pipeEnd[workerMessage, controllerMessage]
	held  map[string]chan struct{} // closed when the Worker's sends resume
}

func NewCluster() *Cluster {
	return &Cluster{l: newInProcessListener(), pipes: map[string][]*pipeEnd[workerMessage, controllerMessage]{}}
}

// Controller makes the Run distributed over the cluster.
func (c *Cluster) Controller() Option {
	return func(cfg *config) { cfg.transport = c.l }
}

// Worker connects a Worker to the cluster under name.
func (c *Cluster) Worker(name string, opts ...WorkerOption) WorkerOption {
	return func(cfg *workerConfig) {
		cfg.name = name
		cfg.dial = func(ctx context.Context) (workerConn, error) {
			cc, w := newPipe()
			select {
			case c.l.pending <- cc:
			case <-c.l.closed:
				return nil, errConnClosed
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			}
			c.mu.Lock()
			c.pipes[name] = append(c.pipes[name], w)
			c.mu.Unlock()
			return &heldConn{workerConn: w, held: func() <-chan struct{} {
				c.mu.Lock()
				defer c.mu.Unlock()
				return c.held[name]
			}}, nil
		}
		for _, o := range opts {
			o(cfg)
		}
	}
}

// Partition makes the connections of the named Worker lose every message
// from now on, without closing: the network went silent.
func (c *Cluster) Partition(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pipes[name] {
		p.partition()
	}
}

// Clog makes the network of the named Worker go silent as a stalled TCP
// connection does: every message is lost, and once its flow-control window
// is full a send blocks until the connection is closed.
func (c *Cluster) Clog(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pipes[name] {
		p.clog()
	}
}

// Hold delays what the named Worker sends from now on, in order, until the
// function returned is called: a network that delivers late.
func (c *Cluster) Hold(name string) (release func()) {
	ch := make(chan struct{})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = map[string]chan struct{}{}
	}
	c.held[name] = ch
	return func() { close(ch) }
}

// heldConn is a Worker's conn whose sends wait while the Cluster holds them.
type heldConn struct {
	workerConn
	held func() <-chan struct{}
}

func (h *heldConn) Send(ctx context.Context, m workerMessage) error {
	if ch := h.held(); ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	return h.workerConn.Send(ctx, m)
}

// Disconnect closes the connections of the named Worker.
func (c *Cluster) Disconnect(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pipes[name] {
		p.Close()
	}
}

// WithProtocolVersion makes a Worker register with another protocol version.
func WithProtocolVersion(v int) WorkerOption {
	return func(c *workerConfig) { c.protocolVersion = v }
}

// Routes lists the operations of the Controller's HTTP interface as
// "METHOD /path", the Web interface aside.
func (c *Controller) Routes() []string {
	var out []string
	for _, r := range c.routes() {
		out = append(out, r.method+" "+r.path)
	}
	return out
}

// PushNames lists the names of the events of the Controller's stream.
func PushNames() []string { return append([]string(nil), pushNames...) }
