package fastattacker_test

import (
	"context"
	"errors"
	"net"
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
