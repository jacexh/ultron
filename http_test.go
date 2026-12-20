package ultron_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacexh/ultron/v3"
)

func TestHTTPAttackerFailsOnBadStatusCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for path, wantErr := range map[string]bool{"/ok": false, "/missing": true} {
		attacker := ultron.NewHTTPAttacker("http",
			ultron.WithClient(srv.Client()),
			ultron.WithPrepareFunc(func(context.Context) (*http.Request, error) {
				return http.NewRequest(http.MethodGet, srv.URL+path, nil)
			}),
			ultron.WithCheckFuncs(ultron.CheckHTTPStatusCode),
		)
		if err := attacker.Fire(context.Background()); (err != nil) != wantErr {
			t.Errorf("GET %s: err = %v, want error: %v", path, err, wantErr)
		}
	}
}

// failingBody is a response body whose reads fail; it records being closed.
type failingBody struct{ closed bool }

func (b *failingBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (b *failingBody) Close() error             { b.closed = true; return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPAttackerClosesTheBodyWhenReadingItFails(t *testing.T) {
	body := &failingBody{}
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: body, Request: r}, nil
	})}
	attacker := ultron.NewHTTPAttacker("http",
		ultron.WithClient(client),
		ultron.WithPrepareFunc(func(context.Context) (*http.Request, error) {
			return http.NewRequest(http.MethodGet, "http://example.invalid/", nil)
		}),
		ultron.WithCheckFuncs(ultron.CheckHTTPStatusCode),
	)
	if err := attacker.Fire(context.Background()); err == nil {
		t.Error("Fire succeeded, want the read error")
	}
	if !body.closed {
		t.Error("the response body was not closed")
	}
}

// runHTTP runs attacker in a short Local Run on real time, connecting anew
// for every Attack, and returns its row of the Steady segment.
func runHTTP(t *testing.T, attacker ultron.Attacker) ultron.AttackerReport {
	t.Helper()
	plan := planOf(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfterAttacks(5)})
	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mixOf(attacker)), ultron.WithReportInterval(10*time.Millisecond))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	row := report.Stages[0].Steady.Attackers[0]
	if row.Attacks < 5 || row.Failures != 0 {
		t.Fatalf("attacks = %d, failures = %d (%+v), want at least 5 successful", row.Attacks, row.Failures, row.FailureCategories)
	}
	return row
}

// freshConnections is a copy of srv's client that connects anew for every
// request, so every Attack dials and handshakes.
func freshConnections(srv *httptest.Server) *http.Client {
	c := *srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	c.Transport = tr
	return &c
}

func get(url string) ultron.HTTPAttackerOption {
	return ultron.WithPrepareFunc(func(ctx context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	})
}

func TestHTTPAttackerReportsNoProtocolMetricsByDefault(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello") }))
	defer srv.Close()

	row := runHTTP(t, ultron.NewHTTPAttacker("get", ultron.WithClient(freshConnections(srv)), get(srv.URL)))
	if len(row.Metrics) != 0 {
		t.Errorf("Metrics = %+v, want none", row.Metrics)
	}
}

func TestHTTPAttackerTimingMetrics(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond) // before the first byte
		io.WriteString(w, "hello")
	}))
	defer srv.Close()

	row := runHTTP(t, ultron.NewHTTPAttacker("get",
		ultron.WithClient(freshConnections(srv)), get(srv.URL), ultron.WithTimingMetrics(true)))

	for _, name := range []string{ultron.HTTPMetricConnect, ultron.HTTPMetricTLSHandshake, ultron.HTTPMetricFirstByte} {
		m := metricOf(t, row, name)
		if m.Kind != ultron.MetricObserve || m.Values.Count() != row.Attacks {
			t.Errorf("%s: kind %v, %d values; want observed once per Attack (%d)", name, m.Kind, m.Values.Count(), row.Attacks)
		}
	}
	// Milliseconds: the server waits 20ms before it answers.
	if ttfb := metricOf(t, row, ultron.HTTPMetricFirstByte).Values.Min(); ttfb < 20 || ttfb > 1000 {
		t.Errorf("time to first byte = %vms, want at least 20ms", ttfb)
	}
	// The URL holds an IP address: nothing to look up.
	for _, m := range row.Metrics {
		if m.Name == ultron.HTTPMetricDNS {
			t.Errorf("%s observed for an IP address", ultron.HTTPMetricDNS)
		}
	}
}

func TestHTTPAttackerTimingMetricsObserveTheLookupOfAHostName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	url := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	row := runHTTP(t, ultron.NewHTTPAttacker("get",
		ultron.WithClient(freshConnections(srv)), get(url), ultron.WithTimingMetrics(true)))
	if m := metricOf(t, row, ultron.HTTPMetricDNS); m.Values.Count() != row.Attacks {
		t.Errorf("%s observed %d times, want once per Attack (%d)", ultron.HTTPMetricDNS, m.Values.Count(), row.Attacks)
	}
}

func TestHTTPAttackerTransferMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "0123456789") // 10 bytes
	}))
	defer srv.Close()

	post := ultron.WithPrepareFunc(func(ctx context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("abc")) // 3 bytes
	})
	for name, checks := range map[string][]ultron.HTTPCheckFunc{
		"discarding the body": nil,
		"checking the body":   {ultron.CheckHTTPStatusCode},
	} {
		t.Run(name, func(t *testing.T) {
			row := runHTTP(t, ultron.NewHTTPAttacker("post", ultron.WithClient(srv.Client()), post,
				ultron.WithCheckFuncs(checks...), ultron.WithTransferMetrics(true)))
			if m := metricOf(t, row, ultron.HTTPMetricBytesSent); m.Kind != ultron.MetricCount || m.Total != 3*int64(row.Attacks) {
				t.Errorf("%s = %+v, want a counter of 3 bytes per Attack (%d)", ultron.HTTPMetricBytesSent, m, row.Attacks)
			}
			if m := metricOf(t, row, ultron.HTTPMetricBytesReceived); m.Kind != ultron.MetricCount || m.Total != 10*int64(row.Attacks) {
				t.Errorf("%s = %+v, want a counter of 10 bytes per Attack (%d)", ultron.HTTPMetricBytesReceived, m, row.Attacks)
			}
			for _, m := range row.Metrics {
				if m.Kind == ultron.MetricObserve {
					t.Errorf("timing metric %s reported with only the transfer metrics on", m.Name)
				}
			}
		})
	}
}

func TestHTTPAttackerOptionsDoNotChangeOtherAttackers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
	}))
	defer srv.Close()

	impatient := ultron.NewHTTPAttacker("impatient", get(srv.URL), ultron.WithTimeout(10*time.Millisecond))
	patient := ultron.NewHTTPAttacker("patient", get(srv.URL))
	if err := impatient.Fire(t.Context()); err == nil {
		t.Error("the Attacker with a 10ms timeout did not time out")
	}
	if err := patient.Fire(t.Context()); err != nil {
		t.Errorf("the timeout of another Attacker applied: %v", err)
	}
}

func TestHTTPAttackerTransportOptionsDoNotChangeOtherAttackers(t *testing.T) {
	var conns sync.Map // remote addresses seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conns.Store(r.RemoteAddr, true)
	}))
	defer srv.Close()

	ultron.NewHTTPAttacker("fresh", get(srv.URL), ultron.WithDisableKeepAlives(true))
	reusing := ultron.NewHTTPAttacker("reusing", get(srv.URL))
	for range 3 {
		if err := reusing.Fire(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	conns.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Errorf("3 requests used %d connections, want 1: keep-alives of another Attacker applied", n)
	}
}
