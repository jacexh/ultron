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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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

// getJSON is call for a GET that must succeed, decoding the body into v.
func getJSON(t *testing.T, srv *httptest.Server, path string, v any) {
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
		Status      string
		LeaveReason string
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
	getJSON(t, srv, "/api/v1/run", &st)
	if st.State != "idle" || st.Plan != nil || st.Report != nil {
		t.Errorf("state = %+v, want idle without Plan or Report", st)
	}
	if time.Since(st.Time).Abs() > time.Minute {
		t.Errorf("state time = %v, want the server's clock", st.Time)
	}

	var d defaultsDoc
	getJSON(t, srv, "/api/v1/defaults", &d)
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
		getJSON(t, srv, "/api/v1/workers", &ws)
		return len(ws.Online) == 1 && ws.Online[0].Name == "local" && ws.Online[0].Status == "ready" && len(ws.Left) == 0
	})
}

func TestResidentControllerWithoutDefaultPlanOffersNone(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	var d defaultsDoc
	getJSON(t, srv, "/api/v1/defaults", &d)
	if d.Plan != nil {
		t.Errorf("default Plan = %+v, want none", d.Plan)
	}
}

// sseEvent is one event of the stream.
type sseEvent struct {
	name string
	data []byte
}

// subscribe opens the event stream of srv. The stream closes when the test
// ends.
func subscribe(t *testing.T, srv *httptest.Server) *eventStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/events: %v", err)
	}
	checkResponse(t, http.MethodGet, "/api/v1/events", resp, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("GET /api/v1/events: status %d, Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	s := &eventStream{ch: make(chan sseEvent, 4096)}
	var wg sync.WaitGroup
	wg.Go(func() {
		defer close(s.ch)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		var e sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if e.name != "" {
					s.ch <- e
				}
				e = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				e.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				e.data = append(e.data, strings.TrimPrefix(line, "data: ")...)
			}
		}
	})
	t.Cleanup(func() {
		cancel()
		resp.Body.Close()
		wg.Wait()
	})
	return s
}

type eventStream struct {
	ch chan sseEvent
}

// until collects events until one satisfies stop, which it includes, for at
// most five seconds. Every event is checked against the OpenAPI document.
func (s *eventStream) until(t *testing.T, what string, stop func(e sseEvent) bool) []sseEvent {
	t.Helper()
	timeout := time.After(5 * time.Second)
	var got []sseEvent
	for {
		select {
		case e, ok := <-s.ch:
			if !ok {
				t.Fatalf("the stream ended while waiting for %s; got %s", what, names(got))
			}
			checkEvent(t, e.name, e.data)
			got = append(got, e)
			if stop(e) {
				return got
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s; got %s", what, names(got))
		}
	}
}

func names(es []sseEvent) string {
	var out []string
	for _, e := range es {
		out = append(out, e.name)
	}
	return strings.Join(out, " ")
}

// decode decodes the data of e into a new T.
func decode[T any](t *testing.T, e sseEvent) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(e.data, &v); err != nil {
		t.Fatalf("event %s: %v: %s", e.name, err, e.data)
	}
	return v
}

// isState matches a state event in the given state.
func isState(state string) func(sseEvent) bool {
	return func(e sseEvent) bool {
		if e.name != "state" {
			return false
		}
		var st struct{ State string }
		_ = json.Unmarshal(e.data, &st)
		return st.State == state
	}
}

// localWorkerOnline waits on the stream until the in-process Worker is
// online.
func localWorkerOnline(t *testing.T, s *eventStream) {
	t.Helper()
	s.until(t, "the local Worker", func(e sseEvent) bool {
		if e.name != "workers" {
			return false
		}
		var ws workersDoc
		_ = json.Unmarshal(e.data, &ws)
		return len(ws.Online) == 1
	})
}

// twoStagePlan is a short Plan: a Closed Model Stage with a Ramp, then an
// Open Model Stage, with a Threshold on the Plan and one on the second
// Stage.
func twoStagePlan() map[string]any {
	return map[string]any{
		"Name":       "two stages",
		"Thresholds": []any{map[string]any{"Kind": "failure_ratio", "Value": 0.5}},
		"Stages": []any{
			map[string]any{
				"Load": map[string]any{"Model": "closed", "Concurrency": 3, "Ramp": 60 * time.Millisecond},
				"Exit": map[string]any{"Duration": 200 * time.Millisecond},
			},
			map[string]any{
				"Load":       map[string]any{"Model": "open", "ArrivalRate": 100},
				"Exit":       map[string]any{"Duration": 200 * time.Millisecond},
				"Thresholds": []any{map[string]any{"Attacker": "login", "Kind": "quantile", "Quantile": 0.99, "Duration": time.Second}},
			},
		},
	}
}

func TestSubmittedPlanRunsToItsEndWhileTheStreamFollowsIt(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	stream := subscribe(t, srv)
	first := stream.until(t, "the first state", func(e sseEvent) bool { return e.name == "state" })
	if st := decode[runState](t, first[len(first)-1]); st.State != "idle" || st.Report != nil {
		t.Fatalf("first state = %+v, want idle", st)
	}
	localWorkerOnline(t, stream)

	status, body := call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": twoStagePlan()})
	if status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run: status %d: %s", status, body)
	}
	var started runState
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatal(err)
	}
	if started.State != "running" || started.Plan == nil || started.Plan.Name != "two stages" || len(started.Plan.Stages) != 2 || started.Report == nil {
		t.Fatalf("started = %+v", started)
	}

	// One Run at a time.
	status, body = call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": twoStagePlan()})
	if status != http.StatusConflict || !strings.Contains(string(body), "in progress") {
		t.Errorf("POST /api/v1/run during a Run: status %d: %s; want 409, in progress", status, body)
	}

	events := stream.until(t, "the end of the Run", isState("finished"))
	var (
		states   []runState
		points   []ultron.TimePoint
		segments []struct {
			Segment    ultron.SegmentReport
			Thresholds []ultron.ThresholdResult
		}
	)
	for _, e := range events {
		switch e.name {
		case "state":
			states = append(states, decode[runState](t, e))
		case "timepoint":
			if len(states) == 0 {
				t.Errorf("a time point came before the Run's state")
			}
			points = append(points, decode[ultron.TimePoint](t, e))
		case "segment":
			segments = append(segments, decode[struct {
				Segment    ultron.SegmentReport
				Thresholds []ultron.ThresholdResult
			}](t, e))
		}
	}
	// A state when each Stage starts, then the end.
	var got []string
	for _, st := range states {
		stage := -1
		for i, s := range st.Report.Stages {
			if !s.StartTime.IsZero() {
				stage = i
			}
		}
		got = append(got, st.State+" "+strconv.Itoa(stage))
	}
	if want := []string{"running 0", "running 1", "finished 1"}; !slices.Equal(got, want) {
		t.Errorf("states = %v, want %v", got, want)
	}
	if len(points) < 5 || points[0].Stage != 0 || points[len(points)-1].Stage != 1 {
		t.Errorf("got %d time points from stage %d to %d; want at least 5 from 0 to 1", len(points), points[0].Stage, points[len(points)-1].Stage)
	}
	var segs []string
	for _, s := range segments {
		segs = append(segs, fmt.Sprintf("%d %s", s.Segment.Stage, s.Segment.Phase))
		if !s.Segment.Final {
			t.Errorf("segment %d %s pushed before it is final", s.Segment.Stage, s.Segment.Phase)
		}
		if s.Segment.Phase == ultron.PhaseSteady {
			for _, v := range s.Thresholds {
				if v.Verdict != ultron.VerdictPassed {
					t.Errorf("stage %d: %s is %s, want passed", s.Segment.Stage, v.Threshold, v.Verdict)
				}
			}
			if want := s.Segment.Stage + 1; len(s.Thresholds) != want {
				t.Errorf("stage %d: %d verdicts, want %d", s.Segment.Stage, len(s.Thresholds), want)
			}
		}
	}
	if want := []string{"0 ramp", "0 steady", "1 steady"}; !slices.Equal(segs, want) {
		t.Errorf("finalized segments = %v, want %v", segs, want)
	}
	final := states[len(states)-1].Report
	if final.EndReason != ultron.EndCompleted || final.Verdict != ultron.VerdictPassed || final.Total.Attacks == 0 {
		t.Errorf("final Report: %s, %s, %d Attacks; want completed, passed, some Attacks", final.EndReason, final.Verdict, final.Total.Attacks)
	}

	var st runState
	getJSON(t, srv, "/api/v1/run", &st)
	if st.State != "finished" || st.Report.Total.Attacks != final.Total.Attacks || !st.Report.EndTime.Equal(final.EndTime) {
		t.Errorf("GET /api/v1/run after the end = %s, %d Attacks; want finished, %d", st.State, st.Report.Total.Attacks, final.Total.Attacks)
	}

	// The Report, as the JSON file output writes it.
	resp, err := srv.Client().Get(srv.URL + "/api/v1/report")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	checkResponse(t, http.MethodGet, "/api/v1/report", resp, b)
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Errorf("Content-Disposition = %q, want an attachment", cd)
	}
	rep, err := ultron.DecodeReport(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("DecodeReport: %v", err)
	}
	if rep.Plan != "two stages" || rep.Verdict != ultron.VerdictPassed || rep.Total.Attacks != final.Total.Attacks {
		t.Errorf("downloaded Report: %q, %s, %d Attacks", rep.Plan, rep.Verdict, rep.Total.Attacks)
	}

	// Once the Run is over, another can start.
	status, body = call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": twoStagePlan()})
	if status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run after the end: status %d: %s", status, body)
	}
	stream.until(t, "the end of the second Run", isState("finished"))
}

func TestInvalidSubmissionsAreRefusedWithTheirReason(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	stage := func(load map[string]any, exit time.Duration) map[string]any {
		return map[string]any{"Load": load, "Exit": map[string]any{"Duration": exit}}
	}
	closed := map[string]any{"Model": "closed", "Concurrency": 1}
	plan := func(mod func(p map[string]any)) map[string]any {
		p := map[string]any{"Name": "p", "Stages": []any{stage(closed, time.Second)}}
		mod(p)
		return map[string]any{"plan": p}
	}
	for _, tc := range []struct {
		name string
		body any
		want []string // in the error
	}{
		{"not JSON", "{", []string{"unexpected EOF"}},
		{"no plan", map[string]any{}, []string{"no plan"}},
		{"unknown field of the request", map[string]any{"plan": map[string]any{}, "workers": 2}, []string{`unknown field "workers"`}},
		{"unknown field of the Plan", plan(func(p map[string]any) { p["Stagez"] = 1 }), []string{`unknown field "Stagez"`}},
		{"no Stage", plan(func(p map[string]any) { p["Stages"] = []any{} }), []string{"no Stage"}},
		{"unknown Load Model", plan(func(p map[string]any) { p["Stages"] = []any{stage(map[string]any{"Model": "spiky"}, time.Second)} }),
			[]string{"stage 0", `unknown Load Model "spiky"`}},
		{"field of the other Load Model", plan(func(p map[string]any) {
			p["Stages"] = []any{stage(map[string]any{"Model": "closed", "ArrivalRate": 5}, time.Second)}
		}), []string{"stage 0", `unknown field "ArrivalRate"`}},
		{"Ramp as long as the Stage", plan(func(p map[string]any) {
			p["Stages"] = []any{stage(closed, time.Second), stage(map[string]any{"Model": "closed", "Concurrency": 2, "Ramp": time.Second}, time.Second)}
		}), []string{"stage 1", "no Steady segment"}},
		{"custom Threshold", plan(func(p map[string]any) { p["Thresholds"] = []any{map[string]any{"Kind": "custom", "Name": "mine"}} }),
			[]string{`"mine"`, "only be built in Go code"}},
		{"unknown Threshold kind", plan(func(p map[string]any) { p["Thresholds"] = []any{map[string]any{"Kind": "p99"}} }),
			[]string{`unknown Threshold kind "p99"`}},
		{"Threshold out of range", plan(func(p map[string]any) {
			p["Stages"] = []any{map[string]any{"Load": closed, "Exit": map[string]any{"Duration": time.Second},
				"Thresholds": []any{map[string]any{"Kind": "failure_ratio", "Value": 2}}}}
		}), []string{"stage 0", "ratio in [0, 1]"}},
		{"Threshold on an Attacker outside the Mix", plan(func(p map[string]any) {
			p["Thresholds"] = []any{map[string]any{"Attacker": "checkout", "Kind": "throughput", "Value": 1}}
		}), []string{`no Attacker named "checkout"`}},
		{"negative expected Workers", map[string]any{"plan": plan(func(map[string]any) {})["plan"], "expectedWorkers": -1}, []string{"expectedWorkers"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := call(t, srv, http.MethodPost, "/api/v1/run", tc.body)
			var e errorDoc
			_ = json.Unmarshal(body, &e)
			if status != http.StatusBadRequest {
				t.Errorf("status %d: %s; want 400", status, body)
			}
			for _, w := range tc.want {
				if !strings.Contains(e.Error, w) {
					t.Errorf("error %q does not say %q", e.Error, w)
				}
			}
		})
	}
	var st runState
	getJSON(t, srv, "/api/v1/run", &st)
	if st.State != "idle" {
		t.Errorf("state after refused submissions = %s, want idle", st.State)
	}
}

func TestDefaultPlanSubmittedAsServedIsThePlanThatRuns(t *testing.T) {
	plan := ultron.NewPlan("round trip")
	plan.SetAttackTimeout(time.Second)
	plan.AddStages(
		ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, Ramp: 20 * time.Millisecond, ThinkTime: time.Millisecond}, Exit: ultron.ExitAfter(100 * time.Millisecond).Or(ultron.ExitAfterAttacks(1000)),
			Thresholds: []ultron.Threshold{ultron.ForAll().Throughput().AtLeast(1)}},
		ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 50, Ramp: 20 * time.Millisecond, MaxVirtualUsers: 7}, Exit: ultron.ExitAfter(100 * time.Millisecond)},
	)
	plan.Threshold(ultron.ForAll().DroppedRatio().AtMost(0.5).AbortOnFail(), ultron.NoWarnings())
	srv := residentServer(t, plan, ultron.WithMix(restMix()))

	// The default Plan, submitted as served, is the Plan that runs.
	_, defaults := call(t, srv, http.MethodGet, "/api/v1/defaults", nil)
	var d struct{ Plan json.RawMessage }
	if err := json.Unmarshal(defaults, &d); err != nil {
		t.Fatal(err)
	}
	status, body := call(t, srv, http.MethodPost, "/api/v1/run", `{"plan":`+string(d.Plan)+`}`)
	if status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run: status %d: %s", status, body)
	}
	var st struct{ Plan json.RawMessage }
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(st.Plan, d.Plan) {
		t.Errorf("Plan of the Run = %s\nwant the default Plan %s", st.Plan, d.Plan)
	}
}

func TestStoppingAbortsTheRunInProgress(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	stream := subscribe(t, srv)
	localWorkerOnline(t, stream)

	status, body := call(t, srv, http.MethodPost, "/api/v1/run/stop", nil)
	if status != http.StatusConflict {
		t.Errorf("stopping without a Run: status %d: %s; want 409", status, body)
	}

	// The last Stage runs until stopped.
	endless := map[string]any{"Name": "endless", "Stages": []any{map[string]any{"Load": map[string]any{"Model": "closed", "Concurrency": 2}}}}
	if status, body := call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": endless}); status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run: status %d: %s", status, body)
	}
	stream.until(t, "a time point", func(e sseEvent) bool { return e.name == "timepoint" })

	status, body = call(t, srv, http.MethodPost, "/api/v1/run/stop", nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST /api/v1/run/stop: status %d: %s", status, body)
	}
	events := stream.until(t, "the end of the Run", isState("finished"))
	final := decode[runState](t, events[len(events)-1]).Report
	if final.EndReason != ultron.EndAborted || final.Verdict != ultron.VerdictFailed || final.EndTime.IsZero() {
		t.Errorf("stopped Run: %s, %s, ended %v; want aborted, failed", final.EndReason, final.Verdict, final.EndTime)
	}
	if status, body := call(t, srv, http.MethodPost, "/api/v1/run/stop", nil); status != http.StatusConflict {
		t.Errorf("stopping a finished Run: status %d: %s; want 409", status, body)
	}
}

func TestWorkerListShowsWhoIsOnlineAndWhoLeftTheRun(t *testing.T) {
	cluster := ultron.NewCluster()
	srv := residentServer(t, nil, cluster.Controller(), ultron.WithWorkerWaitTimeout(100*time.Millisecond))
	endless := map[string]any{"Name": "endless", "Stages": []any{map[string]any{"Load": map[string]any{"Model": "closed", "Concurrency": 4}}}}

	// No Worker: no Mix yet, and no Run.
	var d defaultsDoc
	getJSON(t, srv, "/api/v1/defaults", &d)
	if len(d.Mix) != 0 {
		t.Errorf("Mix without Workers = %+v, want none", d.Mix)
	}
	// Nothing asks the Run to wait for Workers: it is refused at once.
	started := time.Now()
	status, body := call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": endless})
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "fewer Workers online than the minimum") {
		t.Errorf("POST /api/v1/run without Workers: status %d: %s; want 503, too few Workers", status, body)
	}
	if waited := time.Since(started); waited >= 100*time.Millisecond {
		t.Errorf("refused after %v, want at once", waited)
	}
	// Asked to wait, it waits for the Workers it expects.
	status, body = call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": endless, "expectedWorkers": 1})
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "timed out waiting") {
		t.Errorf("POST /api/v1/run expecting a Worker: status %d: %s; want 503, timed out", status, body)
	}

	stream := subscribe(t, srv)
	mix := restMix()
	startWorker(t, cluster, mix, "w1")
	stopW2, _ := startWorker(t, cluster, mix, "w2")
	workers := func() workersDoc {
		var ws workersDoc
		getJSON(t, srv, "/api/v1/workers", &ws)
		return ws
	}
	eventually(t, "two ready Workers", func() bool {
		ws := workers()
		return len(ws.Online) == 2 && ws.Online[0].Status == "ready" && ws.Online[1].Status == "ready"
	})
	getJSON(t, srv, "/api/v1/defaults", &d)
	if len(d.Mix) != 2 || d.Mix[0].Name != "login" || d.Mix[1].Weight != 3 {
		t.Errorf("Mix of the Workers = %+v, want login×1, browse×3", d.Mix)
	}

	if status, body := call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": endless, "expectedWorkers": 2}); status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run: status %d: %s", status, body)
	}
	eventually(t, "both Workers running two Virtual Users each", func() bool {
		ws := workers()
		return len(ws.Online) == 2 && ws.Online[0].Status == "running" && ws.Online[0].VirtualUsers == 2 &&
			ws.Online[1].Status == "running" && ws.Online[1].VirtualUsers == 2
	})

	stopW2()
	events := stream.until(t, "w2 leaving", func(e sseEvent) bool {
		return e.name == "event" && decode[ultron.Event](t, e).Kind == ultron.EventWorkerLeft
	})
	if e := decode[ultron.Event](t, events[len(events)-1]); e.Worker == nil || e.Worker.Name != "w2" {
		t.Errorf("worker left event = %+v, want w2", e)
	}
	eventually(t, "w2 to have left", func() bool { return len(workers().Left) == 1 })
	ws := workers()
	if len(ws.Online) != 1 || ws.Online[0].Name != "w1" || ws.Online[0].Status != "running" {
		t.Errorf("online = %+v, want w1 running", ws.Online)
	}
	left := ws.Left[0]
	if left.Name != "w2" || left.Index == ws.Online[0].Index || left.Status != "left" || left.LeaveTime.IsZero() || left.LeaveReason != "disconnected" {
		t.Errorf("left = %+v, want w2, left at some time, disconnected", left)
	}

	if status, body := call(t, srv, http.MethodPost, "/api/v1/run/stop", nil); status != http.StatusAccepted {
		t.Fatalf("POST /api/v1/run/stop: status %d: %s", status, body)
	}
	eventually(t, "the end of the Run", func() bool {
		var st runState
		getJSON(t, srv, "/api/v1/run", &st)
		return st.State == "finished"
	})
	ws = workers()
	if len(ws.Online) != 1 || ws.Online[0].Status != "ready" || ws.Online[0].VirtualUsers != 0 || len(ws.Left) != 1 {
		t.Errorf("after the Run: online %+v, left %+v; want w1 ready, w2 still listed as left", ws.Online, ws.Left)
	}
}

func TestControllerServesMetricsAndMountsTheWebInterfaceAtTheRoot(t *testing.T) {
	srv := residentServer(t, nil, ultron.WithMix(restMix()))
	stream := subscribe(t, srv)
	localWorkerOnline(t, stream)
	if status, body := call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": twoStagePlan()}); status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run: status %d: %s", status, body)
	}
	stream.until(t, "the end of the Run", isState("finished"))

	// The Prometheus Output has its own queue: it catches up shortly.
	eventually(t, "the metrics of the second Stage", func() bool {
		status, body := call(t, srv, http.MethodGet, "/metrics", nil)
		return status == http.StatusOK && strings.Contains(string(body), `ultron_attacks_total{attacker="login",stage="1"}`)
	})

	resp, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("GET /: status %d, %s; want the Web interface", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, err = srv.Client().Get(srv.URL + "/api/v1/nothing")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("GET /api/v1/nothing: status %d, %s; want a JSON 404", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestControllerRefusesRequestsUntilItServes(t *testing.T) {
	ctl, err := ultron.NewController(nil, ultron.WithMix(restMix()))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(ctl)
	defer srv.Close()
	if status, body := call(t, srv, http.MethodGet, "/api/v1/run", nil); status != http.StatusServiceUnavailable {
		t.Errorf("GET /api/v1/run before Serve: status %d: %s; want 503", status, body)
	}
}

// slowEnd is an Output that takes its time over the final Report.
type slowEnd struct {
	ultron.NopOutput
	d time.Duration
}

func (o slowEnd) OnRunEnd(ctx context.Context, _ *ultron.Report) error {
	select {
	case <-time.After(o.d):
	case <-ctx.Done():
	}
	return nil
}

func TestWorkersStayConnectedWhileTheOutputsFinishARun(t *testing.T) {
	// The Outputs take ten loss timeouts over the end of the Run; the
	// Controller keeps talking to its Workers meanwhile.
	srv := residentServer(t, nil, ultron.WithMix(restMix()), ultron.WithLossTimeout(50*time.Millisecond),
		ultron.WithOutput(slowEnd{d: 500 * time.Millisecond}))
	stream := subscribe(t, srv)
	localWorkerOnline(t, stream)
	if status, body := call(t, srv, http.MethodPost, "/api/v1/run", map[string]any{"plan": twoStagePlan()}); status != http.StatusCreated {
		t.Fatalf("POST /api/v1/run: status %d: %s", status, body)
	}
	stream.until(t, "the end of the Run", isState("finished"))
	time.Sleep(600 * time.Millisecond)

	var ws workersDoc
	getJSON(t, srv, "/api/v1/workers", &ws)
	if len(ws.Online) != 1 || ws.Online[0].Index != 0 {
		t.Errorf("online = %+v, want the local Worker still connected as Worker 0", ws.Online)
	}
}
