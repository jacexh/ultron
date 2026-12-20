package jsonrpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
