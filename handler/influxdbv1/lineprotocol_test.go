package influxdbv1_test

// These tests read the lines back with the parser of InfluxDB 1.x itself
// (the models package its server and client share), so that no name can
// break a line or be stored as something else than what was meant.

import (
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/influxdata/influxdb1-client/models"
	"github.com/jacexh/ultron/handler/influxdbv1/v3"
	"github.com/jacexh/ultron/v3"
)

// written returns the body the Output writes for one time point of one
// Attacker.
func written(t *testing.T, measurement, plan, attacker string, labels map[string]string) []byte {
	t.Helper()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	out, err := influxdbv1.New(srv.URL, influxdbv1.WithMeasurement(measurement))
	if err != nil {
		t.Fatalf("New with measurement %q: %v", measurement, err)
	}
	if err := out.OnRunStart(context.Background(), ultron.RunInfo{Plan: plan, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	point := ultron.TimePoint{Time: time.Unix(1700000000, 0), Attackers: []ultron.AttackerPoint{{Name: attacker, Attacks: 1}}}
	if err := out.OnTimePoint(context.Background(), point); err != nil {
		t.Fatal(err)
	}
	return body
}

// parsed is the measurement and the tags InfluxDB stores for body, which
// must be one valid line.
func parsed(t *testing.T, body []byte) (string, map[string]string) {
	t.Helper()
	points, err := models.ParsePointsWithPrecision(body, time.Now(), "ns")
	if err != nil {
		t.Fatalf("InfluxDB refuses %q: %v", body, err)
	}
	if len(points) != 1 {
		t.Fatalf("InfluxDB reads %d points in %q, want 1", len(points), body)
	}
	return string(points[0].Name()), points[0].Tags().Map()
}

// stored is the name InfluxDB should end up with for name: itself, but for
// what the line protocol cannot carry.
var stored = strings.NewReplacer(`\`, `/`, "\n", " ", "\r", " ", "\t", " ")

// names is every string of up to three of the characters that mean
// something in the line protocol.
func names() []string {
	alphabet := []string{"a", `\`, ",", " ", "=", "\n", "\r", "\t", `"`, "#"}
	all := []string{}
	level := []string{""}
	for range 3 {
		var next []string
		for _, prefix := range level {
			for _, c := range alphabet {
				next = append(next, prefix+c)
			}
		}
		all = append(all, next...)
		level = next
	}
	return append(all, `C:\dir\`, `a\,b`, `a\\,b`, `a\\`, "line\nbreak", "日本語 name")
}

func TestNoNameBreaksOrCorruptsALine(t *testing.T) {
	for _, name := range names() {
		want := map[string]string{"attacker": stored.Replace(name), "plan": stored.Replace(name), "stage": "0", "k": stored.Replace(name)}
		measurement, tags := parsed(t, written(t, "ultron", name, name, map[string]string{"k": name}))
		if measurement != "ultron" || !maps.Equal(tags, want) {
			t.Fatalf("name %q as Attacker, Plan and label value: InfluxDB reads measurement %q, tags %q; want ultron, %q", name, measurement, tags, want)
		}

		want = map[string]string{"attacker": "a", "plan": "p", "stage": "0", stored.Replace(name): "v"}
		measurement, tags = parsed(t, written(t, "ultron", "p", "a", map[string]string{name: "v"}))
		if measurement != "ultron" || !maps.Equal(tags, want) {
			t.Fatalf("name %q as label key: InfluxDB reads measurement %q, tags %q; want ultron, %q", name, measurement, tags, want)
		}

		if strings.TrimSpace(stored.Replace(name)) == "" || strings.HasPrefix(name, "#") {
			if _, err := influxdbv1.New("http://localhost:8086", influxdbv1.WithMeasurement(name)); err == nil {
				t.Fatalf("New accepted the measurement %q", name)
			}
			continue
		}
		want = map[string]string{"attacker": "a", "plan": "p", "stage": "0"}
		measurement, tags = parsed(t, written(t, name, "p", "a", nil))
		if measurement != stored.Replace(name) || !maps.Equal(tags, want) {
			t.Fatalf("name %q as measurement: InfluxDB reads measurement %q, tags %q; want %q, %q", name, measurement, tags, stored.Replace(name), want)
		}
	}
}

// A label may not take the key of another tag: InfluxDB refuses a line with
// the same tag key twice.
func TestLabelsNeverRepeatATagKey(t *testing.T) {
	labels := map[string]string{
		"attacker": "1", "plan": "2", "stage": "3", // the Output's own keys
		"run_plan": "4", "run_run_plan": "5", // the keys the labels above move to
		`a\b`: "6", "a/b": "7", // the same key once the backslash is replaced
	}
	_, tags := parsed(t, written(t, "ultron", "p", "a", labels))
	want := map[string]string{
		"attacker": "a", "plan": "p", "stage": "0",
		"run_attacker": "1", "run_stage": "3",
		"run_plan": "2", "run_run_plan": "4", "run_run_run_plan": "5",
		"a/b": "7", "run_a/b": "6",
	}
	if !maps.Equal(tags, want) {
		t.Errorf("tags %q, want %q", tags, want)
	}
}

func TestNewRejectsAnAddressWithoutHost(t *testing.T) {
	for _, addr := range []string{"http://", "http:///db", "https://"} {
		if _, err := influxdbv1.New(addr); err == nil {
			t.Errorf("New accepted %q", addr)
		}
	}
}

func TestNewRejectsAMeasurementInfluxDBCannotStore(t *testing.T) {
	for _, name := range []string{"", " ", "\n", "#comment"} {
		if _, err := influxdbv1.New("http://localhost:8086", influxdbv1.WithMeasurement(name)); err == nil {
			t.Errorf("New accepted the measurement %q", name)
		}
	}
}

// A failed write leaves the connection usable, however long the error
// message of the server.
func TestAFailedWriteKeepsTheConnection(t *testing.T) {
	connections := 0
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"`+strings.Repeat("unable to parse ", 4096)+`"}`)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections++
		}
	}
	srv.Start()
	defer srv.Close()
	out, err := influxdbv1.New(srv.URL, influxdbv1.WithHTTPClient(&http.Client{Transport: &http.Transport{}}))
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		point := ultron.TimePoint{Time: time.Now(), Attackers: []ultron.AttackerPoint{{Name: "a"}}}
		if err := out.OnTimePoint(context.Background(), point); err == nil {
			t.Fatal("a refused write returned no error")
		}
	}
	if connections != 1 {
		t.Errorf("10 refused writes opened %d connections, want 1", connections)
	}
}
