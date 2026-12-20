package ultron_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacexh/ultron/v3"
)

// The shop scenario feeds the built-in outputs: two Attackers, Steps, a
// Failure category, custom metrics and two Stages, the first with a Ramp.
//
// checkout: Step "browse" 100ms, Step "pay" 200ms; every 4th call fails with
// "card declined". It counts 2 "items" and observes a "cart" of 30.
// login: 50ms, always succeeds.
func shopMix() *ultron.Mix {
	var calls atomic.Int64
	checkout := newAttacker("checkout", func(ctx context.Context) error {
		n := calls.Add(1)
		_ = ultron.Step(ctx, "browse", func(context.Context) error { time.Sleep(100 * time.Millisecond); return nil })
		err := ultron.Step(ctx, "pay", func(context.Context) error {
			time.Sleep(200 * time.Millisecond)
			if n%4 == 0 {
				return errors.New("card declined")
			}
			return nil
		})
		ultron.Count(ctx, "items", 2)
		ultron.Observe(ctx, "cart", 30)
		return err
	})
	return mixOf(checkout, newAttacker("login", sleeping(50*time.Millisecond)))
}

// shopPlan: Stage 0 ramps to 2 Virtual Users over 1s and ends at 3s; Stage 1
// holds 1 Virtual User for 2s.
func shopPlan() *ultron.Plan {
	plan := ultron.NewPlan("shop")
	plan.AddStages(
		ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, Ramp: time.Second}, Exit: ultron.ExitAfter(3 * time.Second)},
		ultron.Stage{Load: ultron.ClosedModel{Concurrency: 1}, Exit: ultron.ExitAfter(2 * time.Second)},
	)
	return plan
}

func TestJSONFileOutputWritesTheFinalReportWithItsFormatVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	synctest.Test(t, func(t *testing.T) {
		report := runLocal(t, shopPlan(), shopMix(),
			ultron.WithOutput(ultron.NewJSONFileOutput(path)),
			ultron.WithQuantiles(0.5, 0.75),
			ultron.WithLabels(map[string]string{"env": "staging"}))

		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("report file mode = %v, %v; want -rw-r--r--", info.Mode(), err)
		}

		// The document is versioned, and readable without ultron: enums are
		// words, Load Models say which they are, distributions carry the
		// configured quantiles.
		var doc struct {
			FormatVersion int `json:"formatVersion"`
			Report        struct {
				Plan   string
				Labels map[string]string
				Stages []struct {
					Load   map[string]any
					Exit   struct{ Duration, Attacks int64 }
					Steady struct{ Phase string }
				}
				Attackers []struct {
					Name        string
					ServiceTime struct {
						Count     uint64
						Max       int64
						Quantiles []struct {
							Quantile float64
							Value    int64
						}
					}
				}
			} `json:"report"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("not JSON: %v", err)
		}
		if doc.FormatVersion != ultron.ReportFormatVersion || ultron.ReportFormatVersion != 1 {
			t.Errorf("formatVersion = %d, want %d (= 1)", doc.FormatVersion, ultron.ReportFormatVersion)
		}
		r := doc.Report
		if r.Plan != "shop" || r.Labels["env"] != "staging" {
			t.Errorf("plan, labels = %q, %v", r.Plan, r.Labels)
		}
		if l := r.Stages[0].Load; l["Model"] != "closed" || l["Concurrency"] != float64(2) || l["Ramp"] != float64(time.Second) {
			t.Errorf("stage 0 Load = %v", l)
		}
		if e := r.Stages[1].Exit; e.Duration != int64(2*time.Second) || e.Attacks != 0 {
			t.Errorf("stage 1 Exit = %+v", e)
		}
		if r.Stages[0].Steady.Phase != "steady" {
			t.Errorf("Steady.Phase = %q, want \"steady\"", r.Stages[0].Steady.Phase)
		}
		st := r.Attackers[1].ServiceTime
		if r.Attackers[1].Name != "login" || st.Max != int64(50*time.Millisecond) || len(st.Quantiles) != 2 || st.Quantiles[1].Quantile != 0.75 {
			t.Errorf("login ServiceTime = %+v, want max 50ms and quantiles 0.5, 0.75", st)
		}
		assertNear(t, "login p75", time.Duration(st.Quantiles[1].Value), 50*time.Millisecond, 0.01)

		// Decoding gives the Report back.
		got, err := ultron.DecodeReport(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("DecodeReport: %v", err)
		}
		if got.Total != report.Total || !got.StartTime.Equal(report.StartTime) || !got.EndTime.Equal(report.EndTime) || got.EndReason != report.EndReason {
			t.Errorf("decoded run = %+v, want %+v", got.Total, report.Total)
		}
		if got.Stages[0].Load != report.Stages[0].Load || got.Stages[1].Exit != report.Stages[1].Exit || got.Stages[0].Ramp.Phase != ultron.PhaseRamp {
			t.Errorf("decoded stages = %+v", got.Stages)
		}
		want := segmentRow(t, report.Stages[0].Steady, "checkout")
		row := segmentRow(t, got.Stages[0].Steady, "checkout")
		if row.Attacks != want.Attacks || row.Failures != want.Failures || len(row.Steps) != 2 || row.Steps[1].Name != "pay" ||
			row.FailureCategories[0] != want.FailureCategories[0] || row.Metrics[0].Name != "cart" || row.Metrics[1].Total != want.Metrics[1].Total {
			t.Errorf("decoded checkout row = %+v\nwant %+v", row, want)
		}
		for _, q := range []float64{0, 0.3, 0.5, 0.99, 1} {
			if a, b := row.ServiceTime.Quantile(q), want.ServiceTime.Quantile(q); a != b {
				t.Errorf("decoded ServiceTime q%v = %v, want %v", q, a, b)
			}
			if a, b := row.Steps[1].FailureServiceTime.Quantile(q), want.Steps[1].FailureServiceTime.Quantile(q); a != b {
				t.Errorf("decoded pay failure q%v = %v, want %v", q, a, b)
			}
			if a, b := row.Metrics[0].Values.Quantile(q), want.Metrics[0].Values.Quantile(q); a != b {
				t.Errorf("decoded cart q%v = %v, want %v", q, a, b)
			}
		}
		if len(got.TimeSeries) != len(report.TimeSeries) || got.TimeSeries[2].Attackers[0].Quantiles[0] != report.TimeSeries[2].Attackers[0].Quantiles[0] {
			t.Errorf("decoded time series differs")
		}

		// Encoding the decoded Report gives the same document.
		var again bytes.Buffer
		if err := ultron.EncodeReport(&again, got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(again.Bytes(), raw) {
			t.Errorf("re-encoding the decoded Report changed it")
		}
	})
}

func TestDecodeReportRejectsAnotherFormatVersion(t *testing.T) {
	_, err := ultron.DecodeReport(bytes.NewReader([]byte(`{"formatVersion":99,"report":{}}`)))
	if err == nil {
		t.Fatal("DecodeReport accepted format version 99")
	}
}

// sample is one line of a Prometheus exposition.
type sample struct {
	name   string
	labels map[string]string
	value  float64
}

// scrape gets the exposition of h and parses its samples; it fails the test
// on a line it cannot parse or a sample without a TYPE line.
func scrape(t *testing.T, h http.Handler) []sample {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("scrape: status %d, content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	typed := map[string]string{}
	var out []sample
	for _, line := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n") {
		if f := strings.Fields(line); len(f) == 4 && f[0] == "#" && f[1] == "TYPE" {
			typed[f[2]] = f[3]
			continue
		}
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		s := sample{labels: map[string]string{}}
		rest := line
		if i := strings.IndexByte(line, '{'); i >= 0 {
			s.name = line[:i]
			j := strings.LastIndexByte(line, '}')
			for _, kv := range splitLabels(line[i+1 : j]) {
				k, v, _ := strings.Cut(kv, "=")
				uq, err := strconv.Unquote(v)
				if err != nil {
					t.Fatalf("label %q in %q: %v", kv, line, err)
				}
				s.labels[k] = uq
			}
			rest = line[j+1:]
		} else {
			s.name, rest, _ = strings.Cut(line, " ")
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
		if err != nil {
			t.Fatalf("value of %q: %v", line, err)
		}
		s.value = v
		if typed[s.name] == "" {
			t.Errorf("%s has no TYPE line before it", s.name)
		}
		out = append(out, s)
	}
	return out
}

// splitLabels splits `a="x",b="y,z"` at the commas outside quotes.
func splitLabels(s string) []string {
	var out []string
	inQuote, start := false, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// find returns the samples named name whose labels include want.
func find(samples []sample, name string, want map[string]string) []sample {
	var out []sample
	for _, s := range samples {
		if s.name != name {
			continue
		}
		ok := true
		for k, v := range want {
			if s.labels[k] != v {
				ok = false
			}
		}
		if ok {
			out = append(out, s)
		}
	}
	return out
}

// one returns the single sample named name with labels including want.
func one(t *testing.T, samples []sample, name string, want map[string]string) float64 {
	t.Helper()
	got := find(samples, name, want)
	if len(got) != 1 {
		t.Fatalf("%s%v: %d samples, want 1", name, want, len(got))
	}
	return got[0].value
}

func TestTimePointsSayWhichStageWasRunningAndHowManyWorkersWereOnline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Stage 0 runs 0–3s, Stage 1 3–5s.
		report := runLocal(t, shopPlan(), shopMix())
		for i, want := range map[int]int{0: 0, 1: 0, 3: 1} {
			if p := report.TimeSeries[i]; p.Stage != want || p.Workers != 1 {
				t.Errorf("point %d at %v: Stage %d, Workers %d; want %d, 1", i, p.Time.Sub(report.StartTime), p.Stage, p.Workers, want)
			}
		}
	})
}

func TestPrometheusOutputExposesCountersQuantilesAndCurrentLevels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prom := ultron.NewPrometheusOutput()
		labels := map[string]string{"env": `stag"ing`, "team-name": "pay", "stage": "canary"}
		var query func() *ultron.Report
		result := runAsync(t, shopPlan(), ultron.WithMix(shopMix()), ultron.WithOutput(prom), ultron.WithLabels(labels),
			ultron.WithSnapshot(func(q func() *ultron.Report) { query = q }))

		// Gauges show the last time point, in Stage 1, one per quantile.
		time.Sleep(4500 * time.Millisecond)
		synctest.Wait()
		samples := scrape(t, prom)
		series := query().TimeSeries
		last := series[len(series)-1]
		cur := map[string]string{"attacker": "login", "stage": "1"}
		for _, q := range last.Attackers[1].Quantiles {
			cur := map[string]string{"attacker": "login", "stage": "1", "quantile": strconv.FormatFloat(q.Quantile, 'g', -1, 64)}
			if got := one(t, samples, "ultron_response_time_seconds", cur); got != q.Value.Seconds() || got == 0 {
				t.Errorf("login %v = %v, want %v", cur["quantile"], got, q.Value.Seconds())
			}
		}
		if n := len(find(samples, "ultron_response_time_seconds", map[string]string{"attacker": "login"})); n != 5 {
			t.Errorf("%d login quantile series, want the 5 default quantiles of Stage 1 only", n)
		}
		assertNear(t, "browse p50", one(t, samples, "ultron_step_service_time_seconds", map[string]string{"attacker": "checkout", "step": "browse", "stage": "1", "quantile": "0.5"}), 0.1, 0.01)
		if got := one(t, samples, "ultron_throughput", cur); got != last.Attackers[1].Throughput {
			t.Errorf("throughput = %v, want %v", got, last.Attackers[1].Throughput)
		}
		if got := one(t, samples, "ultron_target_concurrency", map[string]string{"stage": "1"}); got != 1 {
			t.Errorf("target concurrency = %v, want 1", got)
		}
		if got := one(t, samples, "ultron_workers_online", nil); got != 1 {
			t.Errorf("workers online = %v, want 1", got)
		}

		report, err := result()
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		synctest.Wait()
		samples = scrape(t, prom)
		// Once the Run is over, the gauges no longer show its last values.
		for _, name := range []string{"ultron_response_time_seconds", "ultron_step_service_time_seconds", "ultron_throughput",
			"ultron_target_concurrency", "ultron_start_lag_max_seconds", "ultron_workers_online"} {
			if got := find(samples, name, nil); len(got) != 0 {
				t.Errorf("%s after the Run = %v, want no series", name, got)
			}
		}

		// Every series carries the Run's labels, made valid: a name taken
		// by ultron's own labels gets a "run_" prefix.
		for _, s := range samples {
			if s.labels["env"] != `stag"ing` || s.labels["team_name"] != "pay" || s.labels["run_stage"] != "canary" {
				t.Fatalf("%s%v lacks the Run's labels", s.name, s.labels)
			}
		}

		// Counters by Attacker and Stage add up to the Report.
		for _, name := range []string{"checkout", "login"} {
			row := attackerRow(t, report, name)
			var attacks, failures float64
			for _, s := range find(samples, "ultron_attacks_total", map[string]string{"attacker": name}) {
				attacks += s.value
				failures += one(t, samples, "ultron_failures_total", map[string]string{"attacker": name, "stage": s.labels["stage"]})
			}
			if attacks != float64(row.Attacks) || failures != float64(row.Failures) {
				t.Errorf("%s: attacks, failures = %v, %v; want %d, %d", name, attacks, failures, row.Attacks, row.Failures)
			}
		}
		// Stage 0 counts what completed during the time points cut while it
		// ran.
		var stage0 uint64
		for _, p := range report.TimeSeries {
			if p.Stage == 0 {
				stage0 += p.Attackers[1].Attacks
			}
		}
		if got := one(t, samples, "ultron_attacks_total", map[string]string{"attacker": "login", "stage": "0"}); got != float64(stage0) || stage0 == 0 {
			t.Errorf("login stage 0 attacks = %v, want %d", got, stage0)
		}
		checkout := attackerRow(t, report, "checkout")
		var pays, payFailures float64
		for _, s := range find(samples, "ultron_step_executions_total", map[string]string{"attacker": "checkout", "step": "pay"}) {
			pays += s.value
			payFailures += one(t, samples, "ultron_step_failures_total", map[string]string{"attacker": "checkout", "step": "pay", "stage": s.labels["stage"]})
		}
		if pay := checkout.Steps[1]; pays != float64(pay.Count) || payFailures != float64(pay.Failures) || payFailures == 0 {
			t.Errorf("pay executions, failures = %v, %v; want %d, %d", pays, payFailures, pay.Count, pay.Failures)
		}
		if got := one(t, samples, "ultron_dropped_total", map[string]string{"stage": "1"}); got != 0 {
			t.Errorf("dropped = %v, want 0 under the Closed Model", got)
		}

	})
}

// section returns the lines of out from the first line containing from, up
// to the next line containing until (or the end).
func section(t *testing.T, out, from, until string) []string {
	t.Helper()
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if !strings.Contains(l, from) {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if until != "" && strings.Contains(lines[j], until) {
				return lines[i:j]
			}
		}
		return lines[i:]
	}
	t.Fatalf("no line containing %q in:\n%s", from, out)
	return nil
}

// fieldsOf returns the fields of the first line whose first field is name.
func fieldsOf(t *testing.T, lines []string, name string) []string {
	t.Helper()
	for _, l := range lines {
		if f := strings.Fields(l); len(f) > 0 && f[0] == name {
			return f
		}
	}
	t.Fatalf("no row %q in:\n%s", name, strings.Join(lines, "\n"))
	return nil
}

func TestConsoleOutputPrintsTheStatusPeriodicallyAndASummaryByStage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		report := runLocal(t, shopPlan(), shopMix(),
			ultron.WithOutput(ultron.NewConsoleOutput(&out, ultron.ConsoleEvery(2*time.Second))),
			ultron.WithQuantiles(0.5, 0.99),
			ultron.WithStepLimit(1))
		text := out.String()

		// The status every 2s of time points: at 2s in Stage 0, at 4s in
		// Stage 1, with the Attacks so far and the current figures.
		status := section(t, text, "[2s]", "[4s]")
		if !strings.Contains(status[0], "Stage 0") {
			t.Errorf("status at 2s: %q, want Stage 0", status[0])
		}
		var login2s uint64
		for _, p := range report.TimeSeries[:2] {
			login2s += p.Attackers[1].Attacks
		}
		if f := fieldsOf(t, status, "login"); f[1] != strconv.FormatUint(login2s, 10) {
			t.Errorf("login at 2s: %v, want %d Attacks", f, login2s)
		}
		if !strings.Contains(section(t, text, "[4s]", "")[0], "Stage 1") {
			t.Errorf("no status at 4s in Stage 1")
		}
		if got := regexp.MustCompile(`(?m)^\[\w+\] Stage`).FindAllString(text, -1); len(got) != 2 {
			t.Errorf("status printed %d times, want at 2s and 4s:\n%s", len(got), text)
		}

		// Warnings as they happen.
		if !strings.Contains(text, "warning: ") || !strings.Contains(text, "(other)") {
			t.Errorf("no warning about the Step limit in:\n%s", text)
		}

		// The summary: each Stage, its segments, a row per Attacker and
		// Step with the configured quantiles, and the Failure categories.
		summary := section(t, text, "Run \"shop\" completed", "")
		stage0 := section(t, strings.Join(summary, "\n"), "Stage 0", "Stage 1")
		if !strings.Contains(stage0[0], "Closed Model") || !strings.Contains(stage0[0], "Concurrency 2") {
			t.Errorf("stage 0 header %q", stage0[0])
		}
		steady := section(t, strings.Join(stage0, "\n"), "Steady", "")
		header := fieldsOf(t, steady, "ATTACKER")
		if !slices.Contains(header, "P50") || !slices.Contains(header, "P99") || slices.Contains(header, "P90") {
			t.Errorf("header %v, want the configured quantiles", header)
		}
		want := segmentRow(t, report.Stages[0].Steady, "checkout")
		row := fieldsOf(t, steady, "checkout")
		if row[1] != strconv.FormatUint(want.Attacks, 10) || row[2] != strconv.FormatUint(want.Failures, 10) {
			t.Errorf("checkout row %v, want %d Attacks, %d Failures", row, want.Attacks, want.Failures)
		}
		if pay := fieldsOf(t, steady, "(other)"); pay[1] != strconv.FormatUint(want.Steps[1].Count, 10) {
			t.Errorf("Step row %v, want %d", pay, want.Steps[1].Count)
		}
		if !slices.ContainsFunc(steady, func(l string) bool {
			return strings.Contains(l, "card declined") && strings.Contains(l, strconv.FormatUint(want.FailureCategories[0].Count, 10))
		}) {
			t.Errorf("no Failure category in:\n%s", strings.Join(steady, "\n"))
		}
		if len(section(t, strings.Join(summary, "\n"), "Stage 1", "")) == 0 {
			t.Error("no Stage 1")
		}
		total := fieldsOf(t, summary, "Total:")
		if total[1] != strconv.FormatUint(report.Total.Attacks, 10) {
			t.Errorf("total line %v, want %d Attacks", total, report.Total.Attacks)
		}
	})
}

func TestPrometheusCountsDroppedAttacksAsTheyHappen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1 Attack per second, at most 2 busy Virtual Users, each Attack
		// 2.5s: some planned Attacks find none free and are Dropped, long
		// before the segment is finalized.
		prom := ultron.NewPrometheusOutput()
		plan := planOf(ultron.Stage{Load: ultron.OpenModel{ArrivalRate: 1, MaxVirtualUsers: 2}, Exit: ultron.ExitAfter(15 * time.Second)})
		var query func() *ultron.Report
		result := runAsync(t, plan, ultron.WithMix(mixOf(newAttacker("slow", sleeping(2500*time.Millisecond)))), ultron.WithOutput(prom),
			ultron.WithSnapshot(func(q func() *ultron.Report) { query = q }))
		time.Sleep(10*time.Second + 500*time.Millisecond)
		synctest.Wait()
		var dropped uint64
		for _, p := range query().TimeSeries {
			dropped += p.Dropped
		}
		if dropped == 0 {
			t.Fatal("no time point counts Dropped Attacks")
		}
		samples := scrape(t, prom)
		if got := one(t, samples, "ultron_dropped_total", map[string]string{"stage": "0"}); got != float64(dropped) {
			t.Errorf("dropped mid-Stage = %v, want %d", got, dropped)
		}
		// The target level is an Arrival Rate.
		if got := one(t, samples, "ultron_target_arrival_rate", map[string]string{"stage": "0"}); got != 1 {
			t.Errorf("target arrival rate = %v, want 1", got)
		}
		if len(find(samples, "ultron_target_concurrency", nil)) != 0 {
			t.Error("target concurrency exposed under the Open Model")
		}
		if steady := query().Stages[0].Steady; steady.Dropped == nil || steady.Dropped.Total != dropped {
			t.Errorf("Steady Dropped = %+v, want %d", steady.Dropped, dropped)
		}
		if _, err := result(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
}

func TestBuiltInOutputsShowTheOpenModelDroppedAndResponseTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	synctest.Test(t, func(t *testing.T) {
		// 1 Attack per second, at most 2 busy Virtual Users, each Attack
		// 2.5s: some planned Attacks find none free and are Dropped.
		mix := mixOf(newAttacker("slow", sleeping(2500*time.Millisecond)))
		load := ultron.OpenModel{ArrivalRate: 1, MaxVirtualUsers: 2}
		plan := planOf(ultron.Stage{Load: load, Exit: ultron.ExitAfter(9900 * time.Millisecond)})
		var console bytes.Buffer
		prom := ultron.NewPrometheusOutput()
		report := runLocal(t, plan, mix,
			ultron.WithOutput(ultron.NewJSONFileOutput(path)),
			ultron.WithOutput(ultron.NewConsoleOutput(&console)),
			ultron.WithOutput(prom))
		seg := report.Stages[0].Steady
		if seg.Dropped == nil || seg.Dropped.NoVirtualUser == 0 {
			t.Fatalf("Dropped = %+v, want some", seg.Dropped)
		}

		// JSON: the Load Model, Dropped and the Response Time come back.
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"Model": "open"`) {
			t.Errorf("no open Load Model in the JSON")
		}
		got, err := ultron.DecodeReport(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		var droppedPoints uint64
		for _, p := range got.TimeSeries {
			droppedPoints += p.Dropped
		}
		if droppedPoints != seg.Dropped.Total {
			t.Errorf("decoded time points count %d Dropped, want %d", droppedPoints, seg.Dropped.Total)
		}
		gotSeg := got.Stages[0].Steady
		if got.Stages[0].Load != load || *gotSeg.Dropped != *seg.Dropped {
			t.Errorf("decoded Load, Dropped = %+v, %+v; want %+v, %+v", got.Stages[0].Load, gotSeg.Dropped, load, seg.Dropped)
		}
		want := segmentRow(t, seg, "slow")
		if rt := gotSeg.Attackers[0].ResponseTime; rt == nil || rt.Quantile(0.99) != want.ResponseTime.Quantile(0.99) {
			t.Errorf("decoded Response Time = %v, want p99 %v", rt, want.ResponseTime.Quantile(0.99))
		}

		// Console: Dropped by reason, and the Response Time as the main
		// duration.
		steady := section(t, console.String(), "Steady", "")
		if !slices.ContainsFunc(steady, func(l string) bool {
			return strings.Contains(l, "Dropped: "+strconv.FormatUint(seg.Dropped.Total, 10)) &&
				strings.Contains(l, "no Virtual User free: "+strconv.FormatUint(seg.Dropped.NoVirtualUser, 10))
		}) {
			t.Errorf("no Dropped line in:\n%s", strings.Join(steady, "\n"))
		}
		if !slices.ContainsFunc(steady, func(l string) bool { return strings.Contains(l, "Response Time") }) {
			t.Errorf("the table does not say it shows the Response Time:\n%s", strings.Join(steady, "\n"))
		}

		// Prometheus: Dropped by Stage.
		samples := scrape(t, prom)
		if got := one(t, samples, "ultron_dropped_total", map[string]string{"stage": "0"}); got != float64(seg.Dropped.Total) {
			t.Errorf("dropped = %v, want %d", got, seg.Dropped.Total)
		}
	})
}
