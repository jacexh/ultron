package ultron

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

type (
	// HTTPPrepareFunc builds the request an HTTPAttacker sends in an Attack.
	HTTPPrepareFunc func(context.Context) (*http.Request, error)

	// HTTPCheckFunc checks a response and its body; an error makes the Attack
	// a Failure.
	HTTPCheckFunc func(context.Context, *http.Response, []byte) error

	// HTTPAttacker is the built-in Attacker that sends one request with
	// net/http per Attack. Every HTTPAttacker shares one default client, and
	// its connection pool, unless given its own (WithClient) or configured
	// with an option that changes the client.
	HTTPAttacker struct {
		client          *http.Client
		name            string
		prepareFunc     HTTPPrepareFunc
		checkFuncs      []HTTPCheckFunc
		timingMetrics   bool
		transferMetrics bool
	}

	// HTTPAttackerOption configures an HTTPAttacker.
	HTTPAttackerOption func(*HTTPAttacker)
)

const (
	defaultUserAgent = "github.com/jacexh/ultron"
)

// The custom metrics of the HTTPAttacker (see Observe and Count), reported
// under the Attacker only when switched on.
const (
	// HTTPMetricDNS is how long looking up the host took, in milliseconds;
	// observed only when the Attack looked the host up.
	HTTPMetricDNS = "dns_ms"
	// HTTPMetricConnect is how long opening the TCP connection took, in
	// milliseconds; observed only when the Attack opened one.
	HTTPMetricConnect = "connect_ms"
	// HTTPMetricTLSHandshake is how long the TLS handshake took, in
	// milliseconds; observed only when the Attack made one.
	HTTPMetricTLSHandshake = "tls_handshake_ms"
	// HTTPMetricFirstByte is the time from sending the request, connecting
	// included, to the first byte of the response, in milliseconds.
	HTTPMetricFirstByte = "ttfb_ms"
	// HTTPMetricBytesSent counts the bytes of the request bodies sent.
	HTTPMetricBytesSent = "bytes_sent"
	// HTTPMetricBytesReceived counts the bytes of the response bodies
	// received, as the client returns them (decompressed, if the transport
	// decompresses).
	HTTPMetricBytesReceived = "bytes_received"
)

var (
	// defaultHTTPClient is the client HTTPAttackers share by default, tuned
	// for load testing:
	// http://tleyden.github.io/blog/2016/11/21/tuning-the-go-http-client-library-for-load-testing/
	defaultHTTPClient = &http.Client{
		Timeout: 45 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			DisableKeepAlives:     false,
			MaxIdleConns:          1000,
			MaxIdleConnsPerHost:   1000,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}

	_ Attacker = (*HTTPAttacker)(nil)
)

// NewHTTPAttacker returns an HTTPAttacker named name.
func NewHTTPAttacker(name string, opts ...HTTPAttackerOption) *HTTPAttacker {
	attacker := &HTTPAttacker{
		client:     defaultHTTPClient,
		name:       name,
		checkFuncs: make([]HTTPCheckFunc, 0),
	}
	attacker.Apply(opts...)
	return attacker
}

func (ha *HTTPAttacker) Name() string {
	return ha.name
}

func (ha *HTTPAttacker) Fire(ctx context.Context) error {
	if ha.prepareFunc == nil {
		panic("call Apply(WithPrepareFunc()) first")
	}

	req, err := ha.prepareFunc(ctx)
	if err != nil {
		return err
	}
	// A request made without a context gets the Attack's; one made with a
	// context derived from it (a deadline of its own, values) keeps it.
	if req.Context() == context.Background() {
		req = req.WithContext(ctx)
	}
	// change user agent
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", defaultUserAgent)
	}

	var timing *httpTiming
	if ha.timingMetrics {
		timing = new(httpTiming)
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), timing.trace()))
	}
	var sent *countingReader
	if ha.transferMetrics && req.Body != nil && req.Body != http.NoBody {
		sent = &countingReader{ReadCloser: req.Body}
		req.Body = sent
	}

	timing.start()
	res, err := ha.client.Do(req)
	timing.report(ctx)
	if sent != nil {
		Count(ctx, HTTPMetricBytesSent, sent.n.Load())
	}
	if err != nil {
		return err
	}

	if len(ha.checkFuncs) == 0 {
		// No checker defined: discard the body. A body that cannot be read
		// to its end is a Failure, as it is with a checker.
		n, err := io.Copy(io.Discard, res.Body)
		res.Body.Close()
		ha.countReceived(ctx, n)
		return err
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	ha.countReceived(ctx, int64(len(body)))
	if err != nil {
		return err
	}

	for _, check := range ha.checkFuncs {
		if err = check(ctx, res, body); err != nil {
			return err
		}
	}
	return nil
}

func (ha *HTTPAttacker) countReceived(ctx context.Context, n int64) {
	if ha.transferMetrics {
		Count(ctx, HTTPMetricBytesReceived, n)
	}
}

func (ha *HTTPAttacker) Apply(opts ...HTTPAttackerOption) {
	for _, opt := range opts {
		opt(ha)
	}
}

// WithClient makes the HTTPAttacker send its requests with client. The
// options that change the client (WithTimeout, WithDisableKeepAlives and
// WithProxy) then change this client.
func WithClient(client *http.Client) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		h.client = client
	}
}

// WithPrepareFunc sets the function that builds the request of every Attack.
// It is required.
func WithPrepareFunc(prepare HTTPPrepareFunc) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		if prepare == nil {
			panic("invalid HTTPPrepareFunc")
		}
		h.prepareFunc = prepare
	}
}

// WithCheckFuncs adds checks of the response; the first that returns an
// error makes the Attack a Failure with that error.
func WithCheckFuncs(checks ...HTTPCheckFunc) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		for _, check := range checks {
			if check == nil {
				panic("invalid HTTPCheckFunc")
			}
		}
		h.checkFuncs = append(h.checkFuncs, checks...)
	}
}

// WithDisableKeepAlives makes the HTTPAttacker open a new connection for
// every request when disable is true.
func WithDisableKeepAlives(disable bool) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		if tran, ok := h.ownTransport(); ok {
			tran.DisableKeepAlives = disable
		}
	}
}

// WithTimeout sets the time limit of each request, as http.Client.Timeout.
func WithTimeout(t time.Duration) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		h.ownClient().Timeout = t
	}
}

// WithProxy sets the proxy of the requests, as http.Transport.Proxy.
func WithProxy(proxy func(*http.Request) (*url.URL, error)) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		if transport, ok := h.ownTransport(); ok {
			transport.Proxy = proxy
		}
	}
}

// ownClient returns the client to change: a copy of the default client the
// first time, since every HTTPAttacker starts out sharing it.
func (ha *HTTPAttacker) ownClient() *http.Client {
	if ha.client == defaultHTTPClient {
		c := *defaultHTTPClient
		ha.client = &c
	}
	return ha.client
}

// ownTransport returns the transport to change, if it is an
// *http.Transport: a copy of the default transport the first time.
func (ha *HTTPAttacker) ownTransport() (*http.Transport, bool) {
	c := ha.ownClient()
	if c.Transport == defaultHTTPClient.Transport {
		c.Transport = defaultHTTPClient.Transport.(*http.Transport).Clone()
	}
	t, ok := c.Transport.(*http.Transport)
	return t, ok
}

// WithTimingMetrics switches on, or off, the timing metrics of the
// HTTPAttacker: how long each Attack took to look up the host
// (HTTPMetricDNS), connect (HTTPMetricConnect), make the TLS handshake
// (HTTPMetricTLSHandshake) and receive the first byte of the response
// (HTTPMetricFirstByte). They are reported as custom metrics of the
// Attacker (see Observe), in milliseconds; a request on a connection reused
// from the pool has no lookup, connection or handshake to observe. Off by
// default.
func WithTimingMetrics(enable bool) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		h.timingMetrics = enable
	}
}

// WithTransferMetrics switches on, or off, the counting of the bytes of the
// request and response bodies (HTTPMetricBytesSent and
// HTTPMetricBytesReceived), reported as custom counters of the Attacker
// (see Count). Off by default.
func WithTransferMetrics(enable bool) HTTPAttackerOption {
	return func(h *HTTPAttacker) {
		h.transferMetrics = enable
	}
}

// httpTiming collects the moments of one request from its httptrace hooks.
// The hooks of a dial may run on another goroutine, and even after the
// request returned, hence the lock. A nil *httpTiming does nothing.
type httpTiming struct {
	mu                                       sync.Mutex
	done                                     bool
	begin                                    time.Time
	dnsStart, connectStart, tlsStart         time.Time
	dns, connect, tlsHandshake, firstByte    time.Duration
	hasDNS, hasConnect, hasTLS, hasFirstByte bool
}

func (t *httpTiming) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart:     func(httptrace.DNSStartInfo) { t.mark(&t.dnsStart) },
		DNSDone:      func(httptrace.DNSDoneInfo) { t.since(&t.dnsStart, &t.dns, &t.hasDNS) },
		ConnectStart: func(string, string) { t.mark(&t.connectStart) },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				t.since(&t.connectStart, &t.connect, &t.hasConnect)
			}
		},
		TLSHandshakeStart: func() { t.mark(&t.tlsStart) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				t.since(&t.tlsStart, &t.tlsHandshake, &t.hasTLS)
			}
		},
		GotFirstResponseByte: func() { t.since(&t.begin, &t.firstByte, &t.hasFirstByte) },
	}
}

func (t *httpTiming) start() {
	if t != nil {
		t.mark(&t.begin)
	}
}

func (t *httpTiming) mark(at *time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	*at = time.Now()
}

// since sets *d to the time elapsed since from, unless the request already
// returned or from was never marked.
func (t *httpTiming) since(from *time.Time, d *time.Duration, ok *bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || from.IsZero() {
		return
	}
	*d, *ok = time.Since(*from), true
}

// report observes what happened before the request returned; hooks that
// run later are ignored.
func (t *httpTiming) report(ctx context.Context) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.done = true
	t.mu.Unlock()
	for _, m := range []struct {
		name string
		d    time.Duration
		ok   bool
	}{
		{HTTPMetricDNS, t.dns, t.hasDNS},
		{HTTPMetricConnect, t.connect, t.hasConnect},
		{HTTPMetricTLSHandshake, t.tlsHandshake, t.hasTLS},
		{HTTPMetricFirstByte, t.firstByte, t.hasFirstByte},
	} {
		if m.ok {
			Observe(ctx, m.name, float64(m.d)/float64(time.Millisecond))
		}
	}
}

// countingReader counts the bytes read through it.
type countingReader struct {
	io.ReadCloser
	n atomic.Int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.n.Add(int64(n))
	return n, err
}

// CheckHTTPStatusCode 检查状态码是否>=400, 如果是则视为请求失败
func CheckHTTPStatusCode(_ context.Context, res *http.Response, body []byte) error {
	if res.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("bad status code: %d", res.StatusCode)
	}
	return nil
}
