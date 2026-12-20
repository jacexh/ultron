package ultron_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
