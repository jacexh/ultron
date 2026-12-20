package ultron

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// ConsoleOutput is a built-in Output that prints the Run for a person to
// read: the current status at regular intervals while it runs, warnings as
// they happen, and a summary by Stage at the end.
type ConsoleOutput struct {
	NopOutput
	w     io.Writer
	every time.Duration

	mu        sync.Mutex
	info      RunInfo
	lastPrint time.Time
	totals    map[string]*attackCount // by Attacker, so far
}

// ConsoleOption configures a ConsoleOutput.
type ConsoleOption func(*ConsoleOutput)

// ConsoleEvery sets how often the status is printed while the Run is in
// progress, measured on the time points: at most once per d. The default is
// five seconds. Non-positive values are ignored.
func ConsoleEvery(d time.Duration) ConsoleOption {
	return func(o *ConsoleOutput) {
		if d > 0 {
			o.every = d
		}
	}
}

// NewConsoleOutput returns an Output that prints to w, typically os.Stdout.
func NewConsoleOutput(w io.Writer, opts ...ConsoleOption) *ConsoleOutput {
	o := &ConsoleOutput{w: w, every: 5 * time.Second}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// OnRunStart prints what is about to run.
func (o *ConsoleOutput) OnRunStart(_ context.Context, info RunInfo) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.info, o.lastPrint, o.totals = info, info.StartTime, map[string]*attackCount{}
	_, err := fmt.Fprintf(o.w, "Run %q started: %d Stage(s)%s\n", info.Plan, len(info.Stages), labelsText(info.Labels))
	return err
}

// OnTimePoint prints the status when it is due.
func (o *ConsoleOutput) OnTimePoint(_ context.Context, p TimePoint) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, a := range p.Attackers {
		c := o.totals[a.Name]
		if c == nil {
			c = &attackCount{}
			o.totals[a.Name] = c
		}
		c.n += a.Attacks
		c.failures += a.Failures
	}
	if p.Time.Sub(o.lastPrint) < o.every {
		return nil
	}
	o.lastPrint = p.Time

	var b strings.Builder
	fmt.Fprintf(&b, "[%v] Stage %d", p.Time.Sub(o.info.StartTime).Round(time.Second), p.Stage)
	if p.Stage < len(o.info.Stages) {
		fmt.Fprintf(&b, " · %s", loadText(o.info.Stages[p.Stage].Load))
	}
	if p.StartLag.Max > 0 {
		fmt.Fprintf(&b, " · Start Lag max %s, mean %s", durationText(p.StartLag.Max), durationText(p.StartLag.Mean))
	}
	if p.Dropped > 0 {
		fmt.Fprintf(&b, " · Dropped: %s", countText(p.Dropped))
	}
	fmt.Fprintf(&b, " · Workers online: %d\n", p.Workers)
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	header := []string{"  ATTACKER", "ATTACKS", "FAILURES", "THROUGHPUT"}
	if len(p.Attackers) > 0 {
		for _, q := range p.Attackers[0].Quantiles {
			header = append(header, quantileName(q.Quantile))
		}
	}
	tabRow(tw, append(header, "MAX")...)
	for _, a := range p.Attackers {
		c := o.totals[a.Name]
		row := []string{"  " + a.Name, countText(c.n), countText(c.failures), rateText(a.Throughput)}
		for _, q := range a.Quantiles {
			row = append(row, durationText(q.Value))
		}
		tabRow(tw, append(row, durationText(a.Max))...)
	}
	tw.Flush()
	_, err := io.WriteString(o.w, b.String())
	return err
}

// OnEvent prints warnings.
func (o *ConsoleOutput) OnEvent(_ context.Context, e Event) error {
	if e.Kind != EventWarning {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err := fmt.Fprintf(o.w, "warning: %s\n", e.Message)
	return err
}

// OnRunEnd prints the summary of the Report.
func (o *ConsoleOutput) OnRunEnd(_ context.Context, r *Report) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err := io.WriteString(o.w, SummaryText(r))
	return err
}

// SummaryText renders a Report as the summary the console output prints at
// the end of a Run: the Run, then every Stage with a table per segment.
func SummaryText(r *Report) string {
	var b strings.Builder
	reason := string(r.EndReason)
	if reason == "" {
		reason = "in progress"
	}
	end := r.EndTime
	if end.IsZero() && len(r.TimeSeries) > 0 {
		end = r.TimeSeries[len(r.TimeSeries)-1].Time
	}
	verdict := ""
	if r.Verdict != "" && r.Verdict != VerdictUndecided {
		verdict = ": " + verdictText(r.Verdict)
	}
	fmt.Fprintf(&b, "\nRun %q %s after %v%s%s\n", r.Plan, reason, end.Sub(r.StartTime).Round(time.Millisecond), labelsText(r.Labels), verdict)
	if r.EndDetail != "" {
		fmt.Fprintf(&b, "%s\n", r.EndDetail)
	}
	writeTotal(&b, "", r.Total)
	for i, s := range r.Stages {
		writeStage(&b, i, s)
	}
	var warnings []Event
	for _, e := range r.Events {
		if e.Kind == EventWarning {
			warnings = append(warnings, e)
		}
	}
	if len(warnings) > 0 {
		b.WriteString("\nWarnings\n")
		for _, e := range warnings {
			fmt.Fprintf(&b, "  [%v] %s\n", e.Time.Sub(r.StartTime).Round(time.Millisecond), e.Message)
		}
	}
	return b.String()
}

func writeTotal(b *strings.Builder, indent string, t TotalReport) {
	fmt.Fprintf(b, "%sTotal: %d Attacks, %d Failures (%s), %s/s", indent, t.Attacks, t.Failures, percent(t.FailureRatio), rateText(t.Throughput))
	if t.Skipped > 0 {
		fmt.Fprintf(b, ", %d skipped", t.Skipped)
	}
	if t.Cancelled > 0 {
		fmt.Fprintf(b, ", %d cancelled", t.Cancelled)
	}
	b.WriteString("\n")
}

func writeStage(b *strings.Builder, i int, s StageReport) {
	fmt.Fprintf(b, "\nStage %d · %s · %s\n", i, loadText(s.Load), exitText(s.Exit))
	if s.StartTime.IsZero() {
		b.WriteString("  not started\n")
	}
	for _, seg := range []*SegmentReport{s.Ramp, s.Steady} {
		if seg != nil {
			writeSegment(b, s.StartTime, seg)
		}
	}
	if len(s.Thresholds) > 0 {
		b.WriteString("  Thresholds\n")
		tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		for _, t := range s.Thresholds {
			fmt.Fprintf(tw, "    %s\t%s", verdictText(t.Verdict), t.Threshold)
			if o := observedWords(t); o != "" {
				fmt.Fprintf(tw, "\tobserved %s", o)
			}
			fmt.Fprintln(tw)
		}
		tw.Flush()
	}
}

// verdictText spells a failure out loud.
func verdictText(v Verdict) string {
	if v == VerdictFailed {
		return "FAILED"
	}
	return string(v)
}

func writeSegment(b *strings.Builder, stageStart time.Time, seg *SegmentReport) {
	name := "Ramp"
	if seg.Phase == PhaseSteady {
		name = "Steady"
	}
	span := fmt.Sprintf("from %v", seg.StartTime.Sub(stageStart).Round(time.Millisecond))
	if !seg.EndTime.IsZero() {
		span += fmt.Sprintf(" to %v", seg.EndTime.Sub(stageStart).Round(time.Millisecond))
	}
	state := ""
	if !seg.Final {
		state = ", not final"
	}
	fmt.Fprintf(b, "  %s (%s%s)\n", name, span, state)
	writeTotal(b, "    ", seg.Total)

	// Under the Open Model the Attackers' main durations are the Response
	// Time; Steps only have a Service Time.
	primary := func(a AttackerReport) *Distribution { return a.ServiceTime }
	for _, a := range seg.Attackers {
		if a.ResponseTime != nil {
			primary = func(a AttackerReport) *Distribution { return a.ResponseTime }
			b.WriteString("    Durations: Response Time for Attackers, Service Time for Steps\n")
			break
		}
	}
	var quantiles []float64
	for _, a := range seg.Attackers {
		if d := primary(a); d != nil {
			quantiles = d.reportQuantiles()
			break
		}
	}
	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	header := []string{"    ATTACKER", "ATTACKS", "FAILURES", "FAILURE%", "THROUGHPUT", "MEAN"}
	for _, q := range quantiles {
		header = append(header, quantileName(q))
	}
	tabRow(tw, append(header, "MAX")...)
	durations := func(d *Distribution) []string {
		var out []string
		if d == nil || d.Count() == 0 {
			for range len(quantiles) + 2 {
				out = append(out, "-")
			}
			return out
		}
		out = append(out, durationText(d.Mean()))
		for _, q := range quantiles {
			out = append(out, durationText(d.Quantile(q)))
		}
		return append(out, durationText(d.Max()))
	}
	for _, a := range seg.Attackers {
		tabRow(tw, append([]string{"    " + a.Name, countText(a.Attacks), countText(a.Failures), percent(a.FailureRatio), rateText(a.Throughput)}, durations(primary(a))...)...)
		for _, s := range a.Steps {
			tabRow(tw, append([]string{"      " + s.Name, countText(s.Count), countText(s.Failures), "-", "-"}, durations(s.ServiceTime)...)...)
		}
	}
	tw.Flush()

	for _, a := range seg.Attackers {
		if len(a.FailureCategories) > 0 {
			var cats []string
			for _, c := range a.FailureCategories {
				cats = append(cats, fmt.Sprintf("%q × %d", c.Name, c.Count))
			}
			fmt.Fprintf(b, "    %s failures: %s\n", a.Name, strings.Join(cats, ", "))
		}
		for _, m := range a.Metrics {
			switch m.Kind {
			case MetricCount:
				fmt.Fprintf(b, "    %s %s: %d (%s/s)\n", a.Name, m.Name, m.Total, rateText(m.Rate))
			case MetricObserve:
				if v := m.Values; v != nil {
					fmt.Fprintf(b, "    %s %s: %d values, mean %s, max %s\n", a.Name, m.Name, v.Count(), numberText(v.Mean()), numberText(v.Max()))
				}
			}
		}
		if a.Skipped > 0 {
			fmt.Fprintf(b, "    %s skipped: %d\n", a.Name, a.Skipped)
		}
		if a.Cancelled > 0 {
			fmt.Fprintf(b, "    %s cancelled: %d\n", a.Name, a.Cancelled)
		}
	}
	if d := seg.Dropped; d != nil {
		fmt.Fprintf(b, "    Dropped: %d of %d planned (%s); no Virtual User free: %d, too late: %d\n",
			d.Total, d.Planned, percent(d.Ratio), d.NoVirtualUser, d.Late)
	}
}

func tabRow(tw *tabwriter.Writer, cells ...string) {
	fmt.Fprintln(tw, strings.Join(cells, "\t"))
}

func loadText(m LoadModel) string {
	switch m := m.(type) {
	case ClosedModel:
		s := fmt.Sprintf("Closed Model, Concurrency %d", m.Concurrency)
		if m.Ramp > 0 {
			s += fmt.Sprintf(", Ramp %v", m.Ramp)
		}
		if m.ThinkTime > 0 {
			s += fmt.Sprintf(", Think Time %v", m.ThinkTime)
		}
		return s
	case OpenModel:
		s := "Open Model, Arrival Rate " + strconv.FormatFloat(m.ArrivalRate, 'g', -1, 64) + "/s"
		if m.Ramp > 0 {
			s += fmt.Sprintf(", Ramp %v", m.Ramp)
		}
		if m.MaxVirtualUsers > 0 {
			s += fmt.Sprintf(", at most %d Virtual Users", m.MaxVirtualUsers)
		}
		return s
	}
	return fmt.Sprintf("%T", m)
}

func exitText(e ExitCondition) string {
	var parts []string
	if e.duration > 0 {
		parts = append(parts, fmt.Sprintf("after %v", e.duration))
	}
	if e.attacks > 0 {
		parts = append(parts, fmt.Sprintf("after %d Attacks", e.attacks))
	}
	if len(parts) == 0 {
		return "until stopped"
	}
	return "exits " + strings.Join(parts, " or ")
}

func labelsText(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		parts = append(parts, k+"="+labels[k])
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// quantileName is "P99" for 0.99, "P99.9" for 0.999.
func quantileName(q float64) string {
	return "P" + strconv.FormatFloat(q*100, 'f', -1, 64)
}

// durationText rounds d to three significant digits.
func durationText(d time.Duration) string {
	for unit := time.Duration(1); unit < time.Hour; unit *= 10 {
		if d < 1000*unit {
			return d.Round(unit).String()
		}
	}
	return d.Round(time.Second).String()
}

// countText is a count of Attacks, executions or values.
func countText(n uint64) string { return strconv.FormatUint(n, 10) }

// rateText is a rate per second, without the unit: 12.50.
func rateText(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }

// percent is a ratio as a percentage: 0.89%.
func percent(v float64) string { return strconv.FormatFloat(v*100, 'f', 2, 64) + "%" }

// numberText is the value of a custom metric, to four significant digits.
func numberText(v float64) string { return strconv.FormatFloat(v, 'g', 4, 64) }
