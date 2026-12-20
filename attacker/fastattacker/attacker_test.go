package fastattacker_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacexh/ultron/attacker/fastattacker/v3"
	"github.com/jacexh/ultron/v3"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttputil"
)

// serve runs handler on an in-memory listener and returns a client that
// reaches it whatever the host of the request.
func serve(t *testing.T, handler fasthttp.RequestHandler) *fasthttp.Client {
	t.Helper()
	ln := fasthttputil.NewInmemoryListener()
	go fasthttp.Serve(ln, handler)
	t.Cleanup(func() { ln.Close() })
	return &fasthttp.Client{Dial: func(string) (net.Conn, error) { return ln.Dial() }}
}

func get(path string) fastattacker.FastHTTPAttackerOption {
	return fastattacker.WithPrepareFunc(func(_ context.Context, r *fasthttp.Request) error {
		r.SetRequestURI("http://test" + path)
		r.Header.SetMethod(fasthttp.MethodGet)
		return nil
	})
}

func TestFastHTTPAttackerChecksTheResponse(t *testing.T) {
	client := serve(t, func(ctx *fasthttp.RequestCtx) {
		if string(ctx.Path()) == "/missing" {
			ctx.SetStatusCode(fasthttp.StatusNotFound)
		}
	})
	for path, wantErr := range map[string]bool{"/ok": false, "/missing": true} {
		attacker := fastattacker.NewFastHTTPAttacker("get")
		attacker.Apply(fastattacker.WithClient(client), get(path), fastattacker.WithCheckFunc(fastattacker.CheckHTTPStatusCode))
		if err := attacker.Fire(context.Background()); (err != nil) != wantErr {
			t.Errorf("GET %s: err = %v, want error: %v", path, err, wantErr)
		}
	}
}

func TestFastHTTPAttackerDoesNotSendWhenCancelled(t *testing.T) {
	sent := false
	client := serve(t, func(*fasthttp.RequestCtx) { sent = true })
	attacker := fastattacker.NewFastHTTPAttacker("get")
	attacker.Apply(fastattacker.WithClient(client), get("/"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := attacker.Fire(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if sent {
		t.Error("the request was sent")
	}
}

func TestFastHTTPAttackerInARun(t *testing.T) {
	client := serve(t, func(*fasthttp.RequestCtx) {})
	attacker := fastattacker.NewFastHTTPAttacker("get")
	attacker.Apply(fastattacker.WithClient(client), get("/"), fastattacker.WithCheckFunc(fastattacker.CheckHTTPStatusCode))

	mix := ultron.NewMix()
	mix.Add(attacker, 1)
	plan := ultron.NewPlan("fasthttp")
	plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfterAttacks(10)})
	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix), ultron.WithReportInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if row := report.Stages[0].Steady.Attackers[0]; row.Name != "get" || row.Attacks < 10 || row.Failures != 0 {
		t.Errorf("row %q: %d Attacks, %d Failures; want at least 10, all successful", row.Name, row.Attacks, row.Failures)
	}
}

func TestFastHTTPAttackerTimeoutDoesNotChangeOtherAttackers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go fasthttp.Serve(ln, func(*fasthttp.RequestCtx) { time.Sleep(100 * time.Millisecond) })
	defer ln.Close()
	url := fastattacker.WithPrepareFunc(func(_ context.Context, r *fasthttp.Request) error {
		r.SetRequestURI("http://" + ln.Addr().String() + "/")
		return nil
	})

	impatient := fastattacker.NewFastHTTPAttacker("impatient")
	impatient.Apply(url, fastattacker.WithTimeout(10*time.Millisecond))
	patient := fastattacker.NewFastHTTPAttacker("patient")
	patient.Apply(url)
	if err := impatient.Fire(t.Context()); err == nil {
		t.Error("the Attacker with a 10ms timeout did not time out")
	}
	if err := patient.Fire(t.Context()); err != nil {
		t.Errorf("the timeout of another Attacker applied: %v", err)
	}
}

// listen serves handler on a loopback TCP port and returns its URL.
func listen(t *testing.T, handler fasthttp.RequestHandler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go fasthttp.Serve(ln, handler)
	t.Cleanup(func() { ln.Close() })
	return "http://" + ln.Addr().String() + "/"
}

func call(method, url string) fastattacker.FastHTTPAttackerOption {
	return fastattacker.WithPrepareFunc(func(_ context.Context, r *fasthttp.Request) error {
		r.SetRequestURI(url)
		r.Header.SetMethod(method)
		return nil
	})
}

// One Attack is one request on the wire, even when it fails in a way
// fasthttp would retry by default: the server hanging up, or timing out.
func TestFastHTTPAttackerSendsEachRequestOnce(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var requests atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { // read the request, then hang up without a reply
				conn.Read(make([]byte, 4096))
				requests.Add(1)
				conn.Close()
			}()
		}
	}()
	url := "http://" + ln.Addr().String() + "/"

	clients := map[string]fastattacker.FastHTTPAttackerOption{
		"the default client":           func(*fastattacker.FastHTTPAttacker) {},
		"a client with no retry count": fastattacker.WithClient(&fasthttp.Client{}),
	}
	for name, client := range clients {
		for _, method := range []string{fasthttp.MethodGet, fasthttp.MethodPut} {
			requests.Store(0)
			attacker := fastattacker.NewFastHTTPAttacker("once")
			attacker.Apply(client, call(method, url))
			if err := attacker.Fire(t.Context()); err == nil {
				t.Errorf("%s, %s: Fire succeeded against a server that hangs up", name, method)
			}
			if n := requests.Load(); n != 1 {
				t.Errorf("%s, %s: the server saw %d requests for one Attack, want 1", name, method, n)
			}
		}
	}

	requests.Store(0)
	slow := listen(t, func(*fasthttp.RequestCtx) {
		requests.Add(1)
		time.Sleep(300 * time.Millisecond)
	})
	attacker := fastattacker.NewFastHTTPAttacker("timeout")
	attacker.Apply(call(fasthttp.MethodGet, slow), fastattacker.WithTimeout(50*time.Millisecond))
	start := time.Now()
	if err := attacker.Fire(t.Context()); !errors.Is(err, fasthttp.ErrTimeout) {
		t.Errorf("err = %v, want fasthttp.ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Errorf("a 50ms timeout took %v: the request was sent again", elapsed)
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("the server saw %d requests for one timed-out Attack, want 1", n)
	}
}

// The deadline of ctx bounds the Attack: a reply that comes after it is a
// Failure, not a slow success.
func TestFastHTTPAttackerObeysTheDeadlineOfCtx(t *testing.T) {
	url := listen(t, func(*fasthttp.RequestCtx) { time.Sleep(500 * time.Millisecond) })
	attacker := fastattacker.NewFastHTTPAttacker("slow")
	attacker.Apply(call(fasthttp.MethodPost, url))

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := attacker.Fire(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Errorf("Fire took %v with a 50ms deadline", elapsed)
	}
}

// With Plan.SetAttackTimeout, the slow Attacks are Failures of category
// "timeout".
func TestFastHTTPAttackerTimesOutInARun(t *testing.T) {
	url := listen(t, func(*fasthttp.RequestCtx) { time.Sleep(300 * time.Millisecond) })
	attacker := fastattacker.NewFastHTTPAttacker("slow")
	attacker.Apply(call(fasthttp.MethodGet, url))

	mix := ultron.NewMix()
	mix.Add(attacker, 1)
	plan := ultron.NewPlan("fasthttp")
	plan.SetAttackTimeout(30 * time.Millisecond)
	plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfterAttacks(4)})
	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix), ultron.WithReportInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	row := report.Attackers[0]
	if row.Attacks < 4 || row.Failures != row.Attacks {
		t.Errorf("%d Attacks, %d Failures; want every Attack to fail", row.Attacks, row.Failures)
	}
	for _, f := range row.FailureCategories {
		if f.Name != ultron.CategoryTimeout {
			t.Errorf("Failure category %q, want %q", f.Name, ultron.CategoryTimeout)
		}
	}
}

// The default client does not fail Attacks on the generator's side: every
// Attack in progress gets a connection, however many there are.
func TestFastHTTPAttackerHasNoConnectionLimit(t *testing.T) {
	const concurrent = 1100 // more than the 1000 the default client allowed
	release := make(chan struct{})
	var arrived atomic.Int32
	url := listen(t, func(*fasthttp.RequestCtx) {
		arrived.Add(1)
		<-release
	})
	attacker := fastattacker.NewFastHTTPAttacker("many")
	attacker.Apply(call(fasthttp.MethodGet, url))

	errs := make(chan error, concurrent)
	for range concurrent {
		go func() { errs <- attacker.Fire(t.Context()) }()
	}
	for deadline := time.Now().Add(10 * time.Second); arrived.Load() < concurrent && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := arrived.Load(); n != concurrent {
		t.Errorf("%d of %d concurrent requests reached the server", n, concurrent)
	}
	close(release)
	for range concurrent {
		if err := <-errs; err != nil {
			t.Fatalf("Fire: %v", err)
		}
	}
}

func TestFastHTTPAttackerIgnoresANilClient(t *testing.T) {
	url := listen(t, func(*fasthttp.RequestCtx) {})
	attacker := fastattacker.NewFastHTTPAttacker("get")
	attacker.Apply(fastattacker.WithClient(nil), call(fasthttp.MethodGet, url))
	if err := attacker.Fire(t.Context()); err != nil {
		t.Errorf("Fire: %v", err)
	}
}
