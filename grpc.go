package ultron

import (
	"context"
	"errors"
	"net"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/jacexh/ultron/v3/internal/ultronpb"
)

// This file is the gRPC adapter of the transport: one bidirectional stream
// per Worker, service ultron.v3.Controller (see proto/ultron/v3).

// WithListener makes the Run distributed: the Controller serves gRPC on lis
// and Workers connect to it (see RunWorker). The Run starts once enough
// Workers are online (see WithExpectedWorkers and WithMinWorkers). The
// listener is closed when Run returns.
func WithListener(lis net.Listener) Option {
	return func(c *config) { c.netListener = lis }
}

// WithServerOptions adds options to the gRPC server of the Controller (see
// WithListener), for example its transport credentials.
func WithServerOptions(opts ...grpc.ServerOption) Option {
	return func(c *config) { c.serverOptions = append(c.serverOptions, opts...) }
}

// WithDialOptions adds options to the gRPC connection of a Worker to its
// Controller. Without transport credentials among them, the connection is
// not encrypted.
func WithDialOptions(opts ...grpc.DialOption) WorkerOption {
	return func(c *workerConfig) { c.dialOptions = append(c.dialOptions, opts...) }
}

// grpcListener serves the Controller service and hands every stream to
// Accept.
type grpcListener struct {
	server *grpc.Server
	conns  chan controllerConn
	closed chan struct{}
	once   sync.Once
}

// maxReportSize bounds a message from a Worker. A statistics report holds a
// sketch per Attacker, Step and custom metric of every segment with data,
// which at the default limits on names can exceed gRPC's default of 4 MiB;
// a Worker whose report is refused reconnects and loses it.
const maxReportSize = 64 << 20

func newGRPCListener(lis net.Listener, opts ...grpc.ServerOption) *grpcListener {
	opts = append([]grpc.ServerOption{grpc.MaxRecvMsgSize(maxReportSize)}, opts...)
	l := &grpcListener{server: grpc.NewServer(opts...), conns: make(chan controllerConn), closed: make(chan struct{})}
	pb.RegisterControllerServer(l.server, &controllerService{l: l})
	go func() { _ = l.server.Serve(lis) }()
	return l
}

func (l *grpcListener) Accept(ctx context.Context) (controllerConn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, errConnClosed
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Close stops the server, ending every stream.
func (l *grpcListener) Close() error {
	l.once.Do(func() {
		close(l.closed)
		l.server.Stop()
	})
	return nil
}

type controllerService struct {
	pb.UnimplementedControllerServer
	l *grpcListener
}

// Connect serves the stream of one Worker until the Controller closes it.
func (s *controllerService) Connect(stream grpc.BidiStreamingServer[pb.WorkerMessage, pb.ControllerMessage]) error {
	done := make(chan struct{})
	var once sync.Once
	c := newStreamConn(
		func(m controllerMessage) error { return stream.Send(encodeControllerMessage(m)) },
		func() (workerMessage, error) {
			m, err := stream.Recv()
			if err != nil {
				return workerMessage{}, err
			}
			return decodeWorkerMessage(m)
		},
		func() { once.Do(func() { close(done) }) },
	)
	select {
	case s.l.conns <- c:
	case <-s.l.closed:
		return errConnClosed
	case <-stream.Context().Done():
		return nil
	}
	select {
	case <-done:
	case <-stream.Context().Done():
		c.Close()
	}
	return nil
}

// grpcDialer connects to the Controller at addr.
func grpcDialer(addr string, opts []grpc.DialOption) func(ctx context.Context) (workerConn, error) {
	return func(ctx context.Context) (workerConn, error) {
		opts := append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)
		cc, err := grpc.NewClient(addr, opts...)
		if err != nil {
			return nil, err
		}
		// Wait until the connection is up; fail when it fails or ctx ends,
		// the caller retries.
		cc.Connect()
		for state := cc.GetState(); state != connectivity.Ready; state = cc.GetState() {
			if state == connectivity.TransientFailure || state == connectivity.Shutdown || !cc.WaitForStateChange(ctx, state) {
				cc.Close()
				if err := ctx.Err(); err != nil {
					return nil, context.Cause(ctx)
				}
				return nil, errors.New("ultron: cannot connect to the Controller at " + addr)
			}
		}
		sctx, cancel := context.WithCancel(context.Background())
		stream, err := pb.NewControllerClient(cc).Connect(sctx)
		if err != nil {
			cancel()
			cc.Close()
			return nil, err
		}
		return newStreamConn(
			func(m workerMessage) error { return stream.Send(encodeWorkerMessage(m)) },
			func() (controllerMessage, error) {
				m, err := stream.Recv()
				if err != nil {
					return controllerMessage{}, err
				}
				return decodeControllerMessage(m)
			},
			func() {
				cancel()
				cc.Close()
			},
		), nil
	}
}

// streamConn adapts a gRPC stream to conn. One goroutine receives, so that
// Recv can give up when its ctx ends without losing a message.
type streamConn[Out, In any] struct {
	send func(Out) error
	end  func() // ends the stream

	in     chan In
	err    error // why in was closed
	closed chan struct{}
	once   sync.Once
	sendMu sync.Mutex
}

func newStreamConn[Out, In any](send func(Out) error, recv func() (In, error), end func()) *streamConn[Out, In] {
	c := &streamConn[Out, In]{send: send, end: end, in: make(chan In, pipeBuffer), closed: make(chan struct{})}
	go func() {
		defer close(c.in)
		for {
			m, err := recv()
			if err != nil {
				c.err = err
				return
			}
			select {
			case c.in <- m:
			case <-c.closed:
				c.err = errConnClosed
				return
			}
		}
	}()
	return c
}

func (c *streamConn[Out, In]) Send(ctx context.Context, m Out) error {
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	select {
	case <-c.closed:
		return errConnClosed
	default:
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.send(m)
}

func (c *streamConn[Out, In]) Recv(ctx context.Context) (In, error) {
	var zero In
	select {
	case m, ok := <-c.in:
		if !ok {
			return zero, c.err
		}
		return m, nil
	case <-ctx.Done():
		return zero, context.Cause(ctx)
	}
}

func (c *streamConn[Out, In]) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.end()
	})
	return nil
}
