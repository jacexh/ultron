package jsonrpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacexh/ultron/attacker/jsonrpc/v3"
	"github.com/jacexh/ultron/v3"
)

type rpcResult struct {
	Sn     string `json:"sn"`
	Amount int    `json:"amount"`
}

// testServer answers every call with result, or with rpcErr if it is set,
// and hands the requests it received to seen.
func testServer(t *testing.T, result string, rpcErr *jsonrpc.ErrorDetails, seen chan<- jsonrpc.Request) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req jsonrpc.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding the request: %v", err)
		}
		if seen != nil {
			seen <- req
		}
		res := &jsonrpc.Response{Version: "2.0", Result: json.RawMessage(result), Error: rpcErr}
		json.NewEncoder(rw).Encode(res)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func query(endpoint string, opts ...jsonrpc.Option) *jsonrpc.JSONRPCAttacker {
	return jsonrpc.NewJSONRPCAttacker(endpoint, "query", append([]jsonrpc.Option{
		jsonrpc.WithPrepareFunc(func(context.Context) interface{} { return []string{"w4414"} }),
		jsonrpc.WithUnmarshalFunc(func(b []byte) (interface{}, error) {
			ret := new(rpcResult)
			err := json.Unmarshal(b, ret)
			return ret, err
		}),
	}, opts...)...)
}

func amountIs(n int) jsonrpc.CheckFunc {
	return func(_ context.Context, i interface{}) error {
		if i.(*rpcResult).Amount != n {
			return errors.New("bad amount")
		}
		return nil
	}
}

func TestAttackerSendsTheCallAndChecksTheResult(t *testing.T) {
	seen := make(chan jsonrpc.Request, 1)
	ts := testServer(t, `{"sn": "1000", "amount": 2}`, nil, seen)

	if err := query(ts.URL, jsonrpc.WithCheckFuncs(amountIs(2))).Fire(context.Background()); err != nil {
		t.Errorf("Fire: %v", err)
	}
	if req := <-seen; req.Method != "query" || req.Version != "2.0" || req.ID == nil {
		t.Errorf("request = %+v, want a JSON-RPC 2.0 call of query with an ID", req)
	}
	if err := query(ts.URL, jsonrpc.WithCheckFuncs(amountIs(3))).Fire(context.Background()); err == nil {
		t.Error("a failed check did not fail the Attack")
	}
	<-seen
}

func TestAttackerFailsOnAnErrorReply(t *testing.T) {
	ts := testServer(t, "", &jsonrpc.ErrorDetails{Code: -32601, Message: "Method not found"}, nil)
	err := query(ts.URL).Fire(context.Background())
	var details *jsonrpc.ErrorDetails
	if !errors.As(err, &details) || details.Code != -32601 {
		t.Errorf("err = %v, want the error of the reply", err)
	}
}

func TestAttackerInARun(t *testing.T) {
	ts := testServer(t, `{"sn": "1000", "amount": 2}`, nil, nil)
	mix := ultron.NewMix()
	mix.Add(query(ts.URL, jsonrpc.WithCheckFuncs(amountIs(2))), 1)
	plan := ultron.NewPlan("jsonrpc")
	plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfterAttacks(10)})

	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix), ultron.WithReportInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if row := report.Stages[0].Steady.Attackers[0]; row.Name != "query" || row.Attacks < 10 || row.Failures != 0 {
		t.Errorf("row %q: %d Attacks, %d Failures; want at least 10, all successful", row.Name, row.Attacks, row.Failures)
	}
}

func TestAttackerTimeoutDoesNotChangeOtherAttackers(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		rw.Write([]byte(`{"jsonrpc": "2.0", "result": {}}`))
	}))
	defer ts.Close()

	if err := query(ts.URL, jsonrpc.WithTimeout(10*time.Millisecond)).Fire(t.Context()); err == nil {
		t.Error("the Attacker with a 10ms timeout did not time out")
	}
	if err := query(ts.URL).Fire(t.Context()); err != nil {
		t.Errorf("the timeout of another Attacker applied: %v", err)
	}
}

func ping(endpoint string, opts ...jsonrpc.Option) *jsonrpc.JSONRPCAttacker {
	return jsonrpc.NewJSONRPCAttacker(endpoint, "ping", append([]jsonrpc.Option{
		jsonrpc.WithPrepareFunc(func(context.Context) interface{} { return nil }),
	}, opts...)...)
}

// Whatever the shape of the reply, the connection serves the next call: an
// Attack does not pay for a new connection because of the previous reply.
func TestAttackerReusesTheConnection(t *testing.T) {
	replies := map[string]http.HandlerFunc{
		"short with a trailing newline": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Write([]byte(`{"jsonrpc":"2.0","result":1}` + "\n"))
		},
		"chunked, the newline in its own chunk": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Write([]byte(`{"jsonrpc":"2.0","result":1}`))
			rw.(http.Flusher).Flush()
			rw.Write([]byte("\n"))
		},
		"100KB result": func(rw http.ResponseWriter, _ *http.Request) {
			json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "result": strings.Repeat("x", 100<<10)})
		},
		"64KB of trailing whitespace": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Write([]byte(`{"jsonrpc":"2.0","result":1}` + strings.Repeat(" ", 64<<10)))
		},
		"a JSON-RPC error": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32000,"message":"` + strings.Repeat("x", 100<<10) + `"}}`))
		},
		"502 with an HTML page": func(rw http.ResponseWriter, _ *http.Request) {
			rw.WriteHeader(http.StatusBadGateway)
			rw.Write([]byte("<html>" + strings.Repeat("bad gateway ", 10000) + "</html>"))
		},
	}
	for name, reply := range replies {
		var connections atomic.Int32
		ts := httptest.NewUnstartedServer(reply)
		ts.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		}
		ts.Start()
		attacker := ping(ts.URL, jsonrpc.WithClient(&http.Client{Transport: &http.Transport{}}))
		for range 20 {
			attacker.Fire(t.Context())
		}
		if n := connections.Load(); n != 1 {
			t.Errorf("%s: 20 calls one after another opened %d connections, want 1", name, n)
		}
		ts.Close()
	}
}

func TestAttackerFailsOnAnHTTPErrorStatus(t *testing.T) {
	body := `{"message": "internal server error"}`
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusInternalServerError)
		rw.Write([]byte(body))
	}))
	defer ts.Close()

	err := ping(ts.URL).Fire(t.Context())
	var status *jsonrpc.StatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusInternalServerError {
		t.Errorf("err = %v, want the StatusError of a 500", err)
	}

	// The JSON-RPC error of the body tells more than the status.
	body = `{"jsonrpc": "2.0", "error": {"code": -32603, "message": "Internal error"}}`
	err = ping(ts.URL).Fire(t.Context())
	var details *jsonrpc.ErrorDetails
	if !errors.As(err, &details) || details.Code != -32603 {
		t.Errorf("err = %v, want the error of the reply", err)
	}
}

func TestAttackerFailsOnAReplyWithoutResult(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Write([]byte(`{"message": "not JSON-RPC"}`))
	}))
	defer ts.Close()
	if err := ping(ts.URL).Fire(t.Context()); err == nil {
		t.Error("a reply with neither result nor error did not fail the Attack")
	}
}

// Without an UnmarshalFunc, the checks still run, on the raw result.
func TestAttackerChecksTheRawResult(t *testing.T) {
	ts := testServer(t, `{"sn": "1000", "amount": 2}`, nil, nil)
	var got json.RawMessage
	failing := errors.New("bad result")
	check := func(_ context.Context, i interface{}) error {
		got = i.(json.RawMessage)
		return failing
	}
	if err := ping(ts.URL, jsonrpc.WithCheckFuncs(check)).Fire(t.Context()); !errors.Is(err, failing) {
		t.Errorf("err = %v, want the error of the check", err)
	}
	if !json.Valid(got) || !strings.Contains(string(got), `"amount"`) {
		t.Errorf("the check received %q, want the result of the reply", got)
	}
}

// The body handed to net/http is not used again by the next Attack, even
// when the server replies before it read the request (run with -race).
func TestAttackerDoesNotReuseTheRequestBody(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { // reply on the headers alone, leaving the body unread
				conn.Read(make([]byte, 512))
				conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 28\r\n\r\n" + `{"jsonrpc":"2.0","result":1}`))
			}()
		}
	}()
	big := strings.Repeat("x", 4<<20)
	attacker := jsonrpc.NewJSONRPCAttacker("http://"+ln.Addr().String(), "upload",
		jsonrpc.WithPrepareFunc(func(context.Context) interface{} { return big }))
	done := make(chan struct{})
	for range 4 {
		go func() {
			for range 5 {
				attacker.Fire(t.Context())
			}
			done <- struct{}{}
		}()
	}
	for range 4 {
		<-done
	}
}
