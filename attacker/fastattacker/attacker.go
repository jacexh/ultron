package fastattacker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jacexh/ultron/v3"
	"github.com/valyala/fasthttp"
)

type (
	// FastHTTPAttacker Attacker接口的fasthttp实现
	FastHTTPAttacker struct {
		name        string
		client      *fasthttp.Client
		prepareFunc FastHTTPPrepareFunc
		checkFuncs  []FastHTTPCheckFunc
	}

	// FastHTTPPrepareFunc 构造fasthttp.Request的请求
	FastHTTPPrepareFunc func(context.Context, *fasthttp.Request) error
	// FastHTTPCheckFunc fasthttp.Response检查函数
	FastHTTPCheckFunc func(context.Context, *fasthttp.Response) error
	// FastHTTPAttackerOption FastHTTPAttacker的配置项
	FastHTTPAttackerOption func(*FastHTTPAttacker)
)

const defaultUserAgent = "github.com/jacexh/ultron"

var (
	// defaultFastHTTPClient is the client FastHTTPAttackers share unless
	// given their own (WithClient) or a timeout (WithTimeout).
	defaultFastHTTPClient = newDefaultClient()

	_ ultron.Attacker = (*FastHTTPAttacker)(nil)
)

// newDefaultClient returns a client set up to generate load rather than to
// serve an application: it sends each request once, where fasthttp would
// send an idempotent one up to five times, and it opens as many connections
// to a host as there are Attacks in progress, where fasthttp would fail the
// Attacks beyond a limit without sending them.
func newDefaultClient() *fasthttp.Client {
	return &fasthttp.Client{
		Name:                      defaultUserAgent,
		MaxConnsPerHost:           math.MaxInt32,
		MaxIdemponentCallAttempts: 1,
		MaxIdleConnDuration:       30 * time.Second,
		ReadTimeout:               30 * time.Second,
		WriteTimeout:              30 * time.Second,
	}
}

// NewFastHTTPAttacker returns a FastHTTPAttacker named name; configure it
// with Apply.
func NewFastHTTPAttacker(name string) *FastHTTPAttacker {
	return &FastHTTPAttacker{
		name:       name,
		client:     defaultFastHTTPClient,
		checkFuncs: make([]FastHTTPCheckFunc, 0),
	}
}

func (fa *FastHTTPAttacker) Name() string {
	return fa.name
}

// Fire sends the request once and checks the response. The deadline of ctx
// (see ultron.Plan.SetAttackTimeout) bounds the whole exchange: when it
// passes, Fire fails with context.DeadlineExceeded and the connection is
// dropped. fasthttp cannot interrupt a request in progress otherwise: a ctx
// cancelled without a deadline stops Fire before it sends, not after.
func (fa *FastHTTPAttacker) Fire(ctx context.Context) error {
	if fa.prepareFunc == nil {
		panic("call Apply(WithPrepareFunc()) first")
	}

	req := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(req)
	res := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseResponse(res)

	err := fa.prepareFunc(ctx, req)
	if err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	if deadline, ok := ctx.Deadline(); ok {
		err = fa.client.DoDeadline(req, res, deadline)
		if errors.Is(err, fasthttp.ErrTimeout) && !time.Now().Before(deadline) {
			// The deadline of ctx passed, so ctx ends at once: report it
			// the way every Attacker does.
			<-ctx.Done()
			err = ctx.Err()
		}
	} else {
		err = fa.client.Do(req, res)
	}
	if err != nil {
		return err
	}

	for _, check := range fa.checkFuncs {
		if err = check(ctx, res); err != nil {
			return err
		}
	}
	return nil
}

func (fa *FastHTTPAttacker) Apply(opts ...FastHTTPAttackerOption) {
	for _, opt := range opts {
		opt(fa)
	}
}

// WithClient sets the client that sends the requests; nil is ignored. A
// client that leaves MaxIdemponentCallAttempts unset is set to send each
// request once: fasthttp would otherwise send an idempotent request up to
// five times within one Attack. The other settings are the caller's; note
// that MaxConnsPerHost, 512 when unset, fails the Attacks beyond it with
// fasthttp.ErrNoFreeConns unless MaxConnWaitTimeout is set.
func WithClient(client *fasthttp.Client) FastHTTPAttackerOption {
	return func(fh *FastHTTPAttacker) {
		if client == nil {
			return
		}
		if client.MaxIdemponentCallAttempts <= 0 {
			client.MaxIdemponentCallAttempts = 1
		}
		fh.client = client
	}
}

func WithCheckFunc(checks ...FastHTTPCheckFunc) FastHTTPAttackerOption {
	return func(fh *FastHTTPAttacker) {
		for _, check := range checks {
			if check == nil {
				panic("invalid FastHTTPCheckFunc")
			}
		}
		fh.checkFuncs = append(fh.checkFuncs, checks...)
	}
}

func WithPrepareFunc(prepare FastHTTPPrepareFunc) FastHTTPAttackerOption {
	return func(fh *FastHTTPAttacker) {
		if prepare == nil {
			panic("invalid FastHTTPPrepareFunc")
		}
		fh.prepareFunc = prepare
	}
}

// WithTimeout sets the read and write timeouts of the client. On the
// default client, which every FastHTTPAttacker shares, it gives the
// FastHTTPAttacker a client of its own first. To bound the whole Attack,
// use ultron.Plan.SetAttackTimeout.
func WithTimeout(t time.Duration) FastHTTPAttackerOption {
	return func(fh *FastHTTPAttacker) {
		if fh.client == defaultFastHTTPClient {
			fh.client = newDefaultClient()
		}
		fh.client.ReadTimeout = t
		fh.client.WriteTimeout = t
	}
}

func CheckHTTPStatusCode(_ context.Context, res *fasthttp.Response) error {
	if code := res.StatusCode(); code >= fasthttp.StatusBadRequest {
		return fmt.Errorf("bad status code: %d", code)
	}
	return nil
}
