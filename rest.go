package ultron

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// This file holds the HTTP interface of the resident Controller: the REST
// interface under /api/v1/, the Prometheus metrics and the mount point of
// the Web interface. api/openapi.json describes the REST interface; a test
// keeps the two in step.

//go:embed api/openapi.json
var openAPIDocument []byte

// restRoute is one operation of the REST interface.
type restRoute struct {
	method, path string
	handle       http.HandlerFunc
}

// routes lists the operations of the REST interface and /metrics.
func (c *Controller) routes() []restRoute {
	return []restRoute{
		{http.MethodGet, "/api/v1/run", c.getRun},
		{http.MethodPost, "/api/v1/run", c.postRun},
		{http.MethodPost, "/api/v1/run/stop", c.stopRun},
		{http.MethodGet, "/api/v1/events", c.getEvents},
		{http.MethodGet, "/api/v1/report", c.getReport},
		{http.MethodGet, "/api/v1/defaults", c.getDefaults},
		{http.MethodGet, "/api/v1/workers", c.getWorkers},
		{http.MethodGet, "/api/v1/openapi.json", getOpenAPI},
		{http.MethodGet, "/metrics", c.prom.ServeHTTP},
	}
}

func (c *Controller) newHandler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range c.routes() {
		mux.HandleFunc(r.method+" "+r.path, c.whileServing(r.handle))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, fmt.Errorf("no operation %s %s", r.Method, r.URL.Path))
	})
	mux.Handle("/", webUI())
	return mux
}

// whileServing refuses requests before Serve was called.
func (c *Controller) whileServing(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !c.serving.Load() {
			writeError(w, http.StatusServiceUnavailable, errors.New("the Controller is not serving"))
			return
		}
		h(w, r)
	}
}

var errNotServing = errors.New("the Controller stopped")

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("ultron: writing a response", "error", err)
	}
}

// errorDoc is the body of every error response.
type errorDoc struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, errorDoc{Error: err.Error()})
}

func (c *Controller) getRun(w http.ResponseWriter, _ *http.Request) {
	c.ctl.mu.Lock()
	d := c.ctl.stateDocLocked(nil, time.Now())
	c.ctl.mu.Unlock()
	writeJSON(w, http.StatusOK, d)
}

// submission is the body of POST /api/v1/run.
type submission struct {
	Plan json.RawMessage `json:"plan"`
	// ExpectedWorkers, when positive, is how many Workers the Run waits
	// for before it starts, instead of the Controller's setting.
	ExpectedWorkers int `json:"expectedWorkers"`
}

// maxSubmission bounds the body of a submission.
const maxSubmission = 1 << 20

func (c *Controller) postRun(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSubmission))
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("reading the request: %w", err))
		return
	}
	var sub submission
	if err := strictUnmarshal(b, &sub); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("ultron: the request: %w", err))
		return
	}
	if len(sub.Plan) == 0 || string(sub.Plan) == "null" {
		writeError(w, http.StatusBadRequest, errors.New("ultron: the request has no plan"))
		return
	}
	if sub.ExpectedWorkers < 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("ultron: expectedWorkers must not be negative, got %d", sub.ExpectedWorkers))
		return
	}
	plan, err := decodePlan(sub.Plan)
	if err == nil {
		err = plan.validate()
	}
	if err == nil {
		err = c.cfg.check(plan)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	switch err := c.start(plan, sub.ExpectedWorkers); {
	case err == nil:
		c.getRunStatus(w, http.StatusCreated)
	case errors.Is(err, errRunInProgress), errors.Is(err, errOutputsBusy), errors.Is(err, errStopped):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, ErrTooFewWorkers), errors.Is(err, ErrWorkerWaitTimeout), errors.Is(err, errControllerStopped):
		writeError(w, http.StatusServiceUnavailable, err)
	default:
		// The Plan does not fit the Mix of the Workers.
		writeError(w, http.StatusBadRequest, err)
	}
}

func (c *Controller) getRunStatus(w http.ResponseWriter, status int) {
	c.ctl.mu.Lock()
	d := c.ctl.stateDocLocked(nil, time.Now())
	c.ctl.mu.Unlock()
	writeJSON(w, status, d)
}

func (c *Controller) stopRun(w http.ResponseWriter, _ *http.Request) {
	var stopped bool
	if !c.ctl.call(func() { stopped = c.ctl.stop() }) {
		writeError(w, http.StatusServiceUnavailable, errNotServing)
		return
	}
	if !stopped {
		writeError(w, http.StatusConflict, errors.New("no Run is in progress"))
		return
	}
	c.getRunStatus(w, http.StatusAccepted)
}

func (c *Controller) getReport(w http.ResponseWriter, _ *http.Request) {
	rep := c.ctl.snapshot()
	if rep == nil {
		writeError(w, http.StatusNotFound, errors.New("no Run yet"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="report.json"`)
	if err := EncodeReport(w, rep); err != nil {
		slog.Debug("ultron: writing a response", "error", err)
	}
}

// mixEntryDoc is an Attacker of the Mix and its weight.
type mixEntryDoc struct {
	Name   string
	Weight uint32
}

// defaultsDoc is what a new Run starts from.
type defaultsDoc struct {
	// Plan is the default Plan; null if there is none.
	Plan *planJSON `json:"plan"`
	// Mix is the Mix of the Runs: the Controller's, else that of the
	// Workers online; empty while there is neither.
	Mix []mixEntryDoc `json:"mix"`
	// ExpectedWorkers is how many Workers a Run waits for by default; 0
	// means it does not wait.
	ExpectedWorkers int `json:"expectedWorkers"`
}

func (c *Controller) getDefaults(w http.ResponseWriter, _ *http.Request) {
	d := defaultsDoc{Plan: encodePlan(c.defaultPlan), Mix: []mixEntryDoc{}, ExpectedWorkers: c.cfg.expectedWorkers}
	if m := c.cfg.mix; m != nil {
		for _, e := range m.entries {
			d.Mix = append(d.Mix, mixEntryDoc{Name: e.name, Weight: e.weight})
		}
	} else if !c.ctl.call(func() {
		for _, i := range c.ctl.onlineIndexes() {
			for _, a := range c.ctl.sessions[i].reg.attackers {
				d.Mix = append(d.Mix, mixEntryDoc{Name: a.name, Weight: a.weight})
			}
			return
		}
	}) {
		writeError(w, http.StatusServiceUnavailable, errNotServing)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (c *Controller) getWorkers(w http.ResponseWriter, _ *http.Request) {
	var d workersDoc
	if !c.ctl.call(func() {
		c.ctl.mu.Lock()
		defer c.ctl.mu.Unlock()
		d = c.ctl.workersDocLocked()
	}) {
		writeError(w, http.StatusServiceUnavailable, errNotServing)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// ssePing is how often the event stream sends a comment, so that idle
// connections are not closed by proxies.
const ssePing = 15 * time.Second

func (c *Controller) getEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errors.New("the connection cannot stream"))
		return
	}
	ch, ok := c.ctl.subscribe()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, errNotServing)
		return
	}
	defer c.ctl.unsubscribe(ch)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 1000\n\n")
	flusher.Flush()
	ping := time.NewTicker(ssePing)
	defer ping.Stop()
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				return // the Controller stopped, or the client fell behind
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.name, m.data); err != nil {
				return
			}
			if len(ch) == 0 {
				flusher.Flush()
			}
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func getOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPIDocument)
}
