package ultron

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"time"

	"google.golang.org/grpc"
)

// WorkerOption configures RunWorker.
type WorkerOption func(*workerConfig)

type workerConfig struct {
	address        string
	name           string
	oneShot        bool
	connectTimeout time.Duration
	retryInterval  time.Duration
	// dial connects to the Controller; it defaults to gRPC to address,
	// with dialOptions.
	dial        func(ctx context.Context) (workerConn, error)
	dialOptions []grpc.DialOption

	// beforeDispatch and protocolVersion are for tests (see worker).
	beforeDispatch  func()
	protocolVersion int
}

const (
	defaultConnectTimeout = 60 * time.Second
	defaultRetryInterval  = time.Second
)

// ErrControllerUnreachable is returned by a one-shot Worker (see
// WithOneShot) that could not reach its Controller in time.
var ErrControllerUnreachable = errors.New("ultron: the Controller could not be reached")

// WithControllerAddress sets the address of the Controller, host:port.
func WithControllerAddress(addr string) WorkerOption {
	return func(c *workerConfig) { c.address = addr }
}

// WithWorkerName sets the display name of the Worker. The default is the
// host name and the process ID.
func WithWorkerName(name string) WorkerOption {
	return func(c *workerConfig) {
		if name != "" {
			c.name = name
		}
	}
}

// WithOneShot makes the Worker return once the Controller says the Run it
// joined is over, and give up when it cannot reach the Controller for the
// connect timeout (see WithConnectTimeout). By default a Worker stays: it
// serves Run after Run and keeps trying to connect.
func WithOneShot() WorkerOption {
	return func(c *workerConfig) { c.oneShot = true }
}

// WithConnectTimeout sets how long a one-shot Worker (see WithOneShot) keeps
// trying to reach the Controller before RunWorker returns
// ErrControllerUnreachable. The default is 60 seconds. Non-positive values
// are ignored.
func WithConnectTimeout(d time.Duration) WorkerOption {
	return func(c *workerConfig) {
		if d > 0 {
			c.connectTimeout = d
		}
	}
}

// RunWorker runs a Worker: it connects to the Controller (see
// WithControllerAddress), registers with mix and runs its share of the load
// of every Run the Controller carries out. Everything else, the report
// interval and the limits included, is set on the Controller.
//
// When the connection breaks, or the Controller goes silent for its loss
// timeout, the Worker stops its load, discards its Virtual Users and
// connects again, as a new Worker with a new index. It keeps trying until
// ctx ends, and then returns the cause of ctx; a one-shot Worker returns as
// described in WithOneShot. A Worker the Controller rejects returns a
// *RejectedError.
func RunWorker(ctx context.Context, mix *Mix, opts ...WorkerOption) error {
	cfg := workerConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}
	if err := mix.validate(); err != nil {
		return err
	}
	if cfg.dial == nil {
		if cfg.address == "" {
			return errors.New("ultron: no Controller to connect to; pass WithControllerAddress")
		}
		cfg.dial = grpcDialer(cfg.address, cfg.dialOptions)
	}
	return runWorker(ctx, mix, &cfg)
}

func runWorker(ctx context.Context, mix *Mix, cfg *workerConfig) error {
	if cfg.name == "" {
		cfg.name = defaultWorkerName()
	}
	if cfg.connectTimeout == 0 {
		cfg.connectTimeout = defaultConnectTimeout
	}
	if cfg.retryInterval == 0 {
		cfg.retryInterval = defaultRetryInterval
	}
	since := time.Now() // since when the Worker has been without a Controller
	for {
		dctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
		conn, err := cfg.dial(dctx)
		cancel()
		if err == nil {
			w := newWorker(mix)
			w.name, w.beforeDispatch = cfg.name, cfg.beforeDispatch
			if cfg.protocolVersion != 0 {
				w.protocolVersion = cfg.protocolVersion
			}
			welcomed := false
			var ended bool
			ended, err = w.run(ctx, conn, cfg.oneShot, func() { welcomed = true })
			if ended {
				return nil
			}
			if rejected := (*RejectedError)(nil); errors.As(err, &rejected) {
				return err
			}
			if welcomed {
				since = time.Now()
			}
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if cfg.oneShot && time.Since(since) >= cfg.connectTimeout {
			return fmt.Errorf("%w within %v: %v", ErrControllerUnreachable, cfg.connectTimeout, err)
		}
		slog.Info("ultron: no connection to the Controller; retrying", "worker", cfg.name, "error", err)
		t := time.NewTimer(cfg.retryInterval)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return context.Cause(ctx)
		}
	}
}

func defaultWorkerName() string {
	host, err := os.Hostname()
	if err != nil {
		host = "worker"
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid())
}

// moduleVersion is the version of ultron the program was built with.
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "(unknown)"
	}
	if info.Main.Path == modulePath {
		return info.Main.Version
	}
	for _, d := range info.Deps {
		if d.Path == modulePath {
			if d.Replace != nil && d.Replace.Version != "" {
				return d.Replace.Version
			}
			return d.Version
		}
	}
	return "(devel)"
}

const modulePath = "github.com/jacexh/ultron/v3"
