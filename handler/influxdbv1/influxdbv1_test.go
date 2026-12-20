package influxdbv1_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/handler/influxdbv1/v3"
	"github.com/jacexh/ultron/v3"
)

// influx is a fake InfluxDB 1.x that keeps every write it receives.
type influx struct {
	*httptest.Server
	mu     sync.Mutex
	writes []write
	status int
}

type write struct {
	query url
	user  string
	pass  string
	lines []string
}

type url = map[string]string

func newInflux(t *testing.T) *influx {
	f := &influx{status: http.StatusNoContent}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/write" {
			t.Errorf("request %s %s, want POST /write", r.Method, r.URL.Path)
		}
		q := url{}
		for k := range r.URL.Query() {
			q[k] = r.URL.Query().Get(k)
		}
		user, pass, _ := r.BasicAuth()
		f.writes = append(f.writes, write{query: q, user: user, pass: pass, lines: strings.Split(strings.TrimSpace(string(body)), "\n")})
		w.WriteHeader(f.status)
		if f.status >= 300 {
			_, _ = io.WriteString(w, `{"error":"database not found: \"ultron\""}`)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestWritesOneLinePerAttackerAndTimePointWithTheRunLabels(t *testing.T) {
	db := newInflux(t)
	out, err := influxdbv1.New(db.URL, influxdbv1.WithDatabase("perf"), influxdbv1.WithCredentials("u", "p"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	start := time.Unix(1700000000, 0)
	if err := out.OnRunStart(ctx, ultron.RunInfo{Plan: "shop plan", StartTime: start, Labels: map[string]string{"env": "stag ing", "attacker": "x", "empty": ""}}); err != nil {
		t.Fatal(err)
	}
	point := ultron.TimePoint{
		Time: start.Add(time.Second), Interval: time.Second, Stage: 1, Workers: 2,
		Attackers: []ultron.AttackerPoint{
			{Name: "check,out", Attacks: 10, Failures: 2, Skipped: 1, Throughput: 10, Max: 300 * time.Millisecond,
				Quantiles: []ultron.QuantileValue{{Quantile: 0.5, Value: 250 * time.Millisecond}, {Quantile: 0.999, Value: 1500 * time.Microsecond}}},
			{Name: "login", Quantiles: []ultron.QuantileValue{{Quantile: 0.5}}},
		},
	}
	if err := out.OnTimePoint(ctx, point); err != nil {
		t.Fatal(err)
	}

	if len(db.writes) != 1 {
		t.Fatalf("%d writes, want 1 per time point", len(db.writes))
	}
	w := db.writes[0]
	if w.query["db"] != "perf" || w.query["precision"] != "ns" || w.user != "u" || w.pass != "p" {
		t.Errorf("write query %v, auth %q:%q", w.query, w.user, w.pass)
	}
	want := []string{
		`ultron,attacker=check\,out,env=stag\ ing,plan=shop\ plan,run_attacker=x,stage=1 attacks=10i,failures=2i,skipped=1i,throughput=10,failure_ratio=0.2,max_ms=300,p50_ms=250,p99.9_ms=1.5 1700000001000000000`,
		// No successful Attack: no durations.
		`ultron,attacker=login,env=stag\ ing,plan=shop\ plan,run_attacker=x,stage=1 attacks=0i,failures=0i,skipped=0i,throughput=0,failure_ratio=0 1700000001000000000`,
	}
	if !slices.Equal(w.lines, want) {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(w.lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestAFailedWriteIsAnError(t *testing.T) {
	db := newInflux(t)
	db.status = http.StatusNotFound
	out, err := influxdbv1.New(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	err = out.OnTimePoint(context.Background(), ultron.TimePoint{Attackers: []ultron.AttackerPoint{{Name: "a"}}})
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "database not found") {
		t.Errorf("err = %v, want the status and the server's message", err)
	}
	if db.writes[0].query["db"] != "ultron" {
		t.Errorf("default database %q, want ultron", db.writes[0].query["db"])
	}
}

func TestNewRejectsAnInvalidAddress(t *testing.T) {
	if _, err := influxdbv1.New("://nowhere"); err == nil {
		t.Error("New accepted an invalid address")
	}
}

func TestEveryTimePointOfARunIsWritten(t *testing.T) {
	db := newInflux(t)
	synctest.Test(t, func(t *testing.T) {
		out, err := influxdbv1.New(db.URL, influxdbv1.WithHTTPClient(&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}))
		if err != nil {
			t.Fatal(err)
		}
		mix := ultron.NewMix()
		mix.Add(attacker("a"), 1)
		mix.Add(attacker("b"), 1)
		plan := ultron.NewPlan("p")
		plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2}, Exit: ultron.ExitAfter(3 * time.Second)})
		report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix), ultron.WithOutput(out), ultron.WithLabels(map[string]string{"run": "42"}))
		if err != nil {
			t.Fatal(err)
		}
		db.mu.Lock()
		defer db.mu.Unlock()
		if len(db.writes) != len(report.TimeSeries) {
			t.Fatalf("%d writes, want one per time point (%d)", len(db.writes), len(report.TimeSeries))
		}
		for i, w := range db.writes {
			if len(w.lines) != 2 || !strings.HasPrefix(w.lines[0], "ultron,attacker=a,plan=p,run=42,stage=0 ") || !strings.HasPrefix(w.lines[1], "ultron,attacker=b,") {
				t.Errorf("write %d: %q", i, w.lines)
			}
		}
	})
}

type namedAttacker string

func (a namedAttacker) Name() string { return string(a) }
func (a namedAttacker) Fire(context.Context) error {
	time.Sleep(100 * time.Millisecond)
	return nil
}

func attacker(name string) ultron.Attacker { return namedAttacker(name) }
