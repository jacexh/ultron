package ultron_test

// The REST interface of a resident Controller, driven with httptest against
// a real Controller. These tests run on real time (the HTTP stack does not
// block durably, so it cannot live in a synctest bubble): Stages are short
// and the report interval is 20ms, and the tests wait for conditions rather
// than for fixed durations.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacexh/ultron/v3"
)

const restInterval = 20 * time.Millisecond

// residentServer starts a resident Controller with opts and serves its HTTP
// interface. Both stop when the test ends.
func residentServer(t *testing.T, plan *ultron.Plan, opts ...ultron.Option) *httptest.Server {
	t.Helper()
	opts = append([]ultron.Option{ultron.WithReportInterval(restInterval), ultron.WithThresholdGracePeriod(0)}, opts...)
	ctl, err := ultron.NewController(plan, opts...)
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- ctl.Serve(ctx) }()
	srv := httptest.NewServer(ctl)
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != context.Canceled {
			t.Errorf("Serve returned %v, want context.Canceled", err)
		}
		srv.Close()
	})
	return srv
}

// call sends a request with an optional JSON body and returns the status and
// the body of the response, after checking the response against the OpenAPI
// document.
func call(t *testing.T, srv *httptest.Server, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			r = strings.NewReader(s)
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, srv.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	checkResponse(t, method, path, resp, b)
	return resp.StatusCode, b
}

// get is call for a GET that must succeed, decoding the body into v.
func get(t *testing.T, srv *httptest.Server, path string, v any) {
	t.Helper()
	status, b := call(t, srv, http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", path, status, b)
	}
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, b)
		}
	}
}

// The JSON documents of the interface, as a client sees them.
type (
	runState struct {
		State  string
		Time   time.Time
		Plan   *planDoc
		Report *ultron.Report
	}
	planDoc struct {
		Name          string
		AttackTimeout time.Duration
		Thresholds    []ultron.ThresholdSpec
		Stages        []stageDoc
	}
	stageDoc struct {
		Load map[string]any
		Exit struct {
			Duration time.Duration
			Attacks  uint64
		}
		Thresholds []ultron.ThresholdSpec
	}
	defaultsDoc struct {
		Plan *planDoc
		Mix  []struct {
			Name   string
			Weight uint32
		}
		ExpectedWorkers int
	}
	workerDoc struct {
		ultron.WorkerStatus
		Status string
	}
	workersDoc struct {
		Online []workerDoc
		Left   []workerDoc
	}
	errorDoc struct{ Error string }
)

// eventually polls cond until it holds, for at most five seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func restMix() *ultron.Mix {
	mix := ultron.NewMix()
	mix.Add(newAttacker("login", sleeping(5*time.Millisecond)), 1)
	mix.Add(newAttacker("browse", sleeping(5*time.Millisecond)), 3)
	return mix
}

func TestResidentControllerStartsWithNoRunAndOffersItsDefaultPlanAndMix(t *testing.T) {
	plan := ultron.NewPlan("default")
	plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 10, Ramp: time.Second}, Exit: ultron.ExitAfter(5 * time.Second)})
	plan.Threshold(ultron.For("login").P99().AtMost(200 * time.Millisecond))
	srv := residentServer(t, plan, ultron.WithMix(restMix()), ultron.WithExpectedWorkers(1))

	var st runState
	get(t, srv, "/api/v1/run", &st)
	if st.State != "idle" || st.Plan != nil || st.Report != nil {
		t.Errorf("state = %+v, want idle without Plan or Report", st)
	}
	if time.Since(st.Time).Abs() > time.Minute {
		t.Errorf("state time = %v, want the server's clock", st.Time)
	}

	var d defaultsDoc
	get(t, srv, "/api/v1/defaults", &d)
	if d.Plan == nil || d.Plan.Name != "default" || len(d.Plan.Stages) != 1 {
		t.Fatalf("default Plan = %+v", d.Plan)
	}
	s := d.Plan.Stages[0]
	if s.Load["Model"] != "closed" || s.Load["Concurrency"] != 10.0 || s.Load["Ramp"] != float64(time.Second) || s.Exit.Duration != 5*time.Second {
		t.Errorf("default Stage = %+v", s)
	}
	if want := (ultron.ThresholdSpec{Attacker: "login", Kind: ultron.ThresholdQuantile, Quantile: 0.99, Duration: 200 * time.Millisecond}); len(d.Plan.Thresholds) != 1 || d.Plan.Thresholds[0] != want {
		t.Errorf("default Thresholds = %+v, want %+v", d.Plan.Thresholds, want)
	}
	if len(d.Mix) != 2 || d.Mix[0].Name != "login" || d.Mix[0].Weight != 1 || d.Mix[1].Name != "browse" || d.Mix[1].Weight != 3 {
		t.Errorf("Mix = %+v, want login×1, browse×3", d.Mix)
	}
	if d.ExpectedWorkers != 1 {
		t.Errorf("ExpectedWorkers = %d, want 1", d.ExpectedWorkers)
	}

	// Local: the in-process Worker is online and waits for a Run.
	eventually(t, "the local Worker", func() bool {
		var ws workersDoc
		get(t, srv, "/api/v1/workers", &ws)
		return len(ws.Online) == 1 && ws.Online[0].Name == "local" && ws.Online[0].Status == "ready" && len(ws.Left) == 0
	})
}

func TestResidentControllerWithoutDefaultPlanOffersNone(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	var d defaultsDoc
	get(t, srv, "/api/v1/defaults", &d)
	if d.Plan != nil {
		t.Errorf("default Plan = %+v, want none", d.Plan)
	}
}

// keep imports used while the file grows.
var _ = bufio.NewReader
var _ sync.Mutex
