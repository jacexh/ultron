package ultron

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// PrometheusOutput is a built-in Output that exposes the Run to Prometheus,
// which scrapes it: it is an http.Handler serving the text exposition format.
// Mount it where the Controller's process serves HTTP, for example at
// /metrics.
//
// Metrics:
//
//   - ultron_attacks_total, ultron_failures_total: counters of completed
//     Attacks and Failures by attacker and stage.
//   - ultron_step_executions_total, ultron_step_failures_total: the same
//     for Steps, by attacker, step and stage.
//   - ultron_dropped_total: a counter of Dropped Attacks by stage, counted
//     when a segment is finalized.
//   - ultron_attack_duration_seconds, ultron_step_duration_seconds: gauges
//     with the quantiles of the most recent time point, one series per
//     quantile, of the successful Attacks or Steps; NaN when none succeeded
//     in it. They are the Response Time under the Open Model.
//   - ultron_throughput: a gauge of Attacks per second in the most recent
//     time point, by attacker.
//   - ultron_target_concurrency or ultron_target_arrival_rate: a gauge of
//     the target level of the running Stage along its Ramp (TimePoint.Level).
//   - ultron_start_lag_max_seconds, ultron_start_lag_mean_seconds: gauges
//     of the Start Lag in the most recent time point.
//   - ultron_workers_online: a gauge of the Workers online.
//
// The stage label is the index of the Stage that was running when the time
// point was cut. The gauges have series for that Stage only. Every series
// also carries the labels of the Run (see WithLabels); characters not valid
// in a label name become "_", and a name that ultron's own labels use gets a
// "run_" prefix. A new Run starts the metrics over.
type PrometheusOutput struct {
	NopOutput

	mu       sync.Mutex
	stages   []Stage
	labels   []promLabel // of the Run
	attacks  map[promKey]*attackCount
	steps    map[promKey]*attackCount
	dropped  map[int]uint64
	last     *TimePoint
	attacker map[string]int // Mix order, for a stable exposition
}

type promKey struct {
	stage          int
	attacker, step string
}

type attackCount struct{ n, failures uint64 }

type promLabel struct{ name, value string }

// NewPrometheusOutput returns a PrometheusOutput with no data until a Run
// starts.
func NewPrometheusOutput() *PrometheusOutput {
	o := &PrometheusOutput{}
	o.reset(RunInfo{})
	return o
}

func (o *PrometheusOutput) reset(info RunInfo) {
	o.stages = info.Stages
	o.labels = promRunLabels(info.Labels)
	o.attacks = map[promKey]*attackCount{}
	o.steps = map[promKey]*attackCount{}
	o.dropped = map[int]uint64{}
	o.attacker = map[string]int{}
	o.last = nil
}

// OnRunStart starts the metrics over for the Run.
func (o *PrometheusOutput) OnRunStart(_ context.Context, info RunInfo) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reset(info)
	return nil
}

// OnTimePoint adds the time point to the counters and makes it the current
// one.
func (o *PrometheusOutput) OnTimePoint(_ context.Context, p TimePoint) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	add := func(m map[promKey]*attackCount, k promKey, n, failures uint64) {
		c := m[k]
		if c == nil {
			c = &attackCount{}
			m[k] = c
		}
		c.n += n
		c.failures += failures
	}
	for i, a := range p.Attackers {
		o.attacker[a.Name] = i
		add(o.attacks, promKey{stage: p.Stage, attacker: a.Name}, a.Attacks, a.Failures)
		for _, s := range a.Steps {
			add(o.steps, promKey{stage: p.Stage, attacker: a.Name, step: s.Name}, s.Count, s.Failures)
		}
	}
	if _, ok := o.dropped[p.Stage]; !ok {
		o.dropped[p.Stage] = 0
	}
	o.last = &p
	return nil
}

// OnEvent adds the Dropped Attacks of every segment finalized.
func (o *PrometheusOutput) OnEvent(_ context.Context, e Event) error {
	if e.Kind != EventSegmentFinalized || e.Segment == nil || e.Segment.Dropped == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dropped[e.Segment.Stage] += e.Segment.Dropped.Total
	return nil
}

// ServeHTTP serves the metrics in the Prometheus text exposition format.
func (o *PrometheusOutput) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	var b bytes.Buffer
	o.write(&b)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write(b.Bytes())
}

func (o *PrometheusOutput) write(b *bytes.Buffer) {
	o.mu.Lock()
	defer o.mu.Unlock()

	family := func(name, typ, help string) {
		fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	sample := func(name string, v float64, labels ...promLabel) {
		b.WriteString(name)
		b.WriteByte('{')
		for i, l := range append(labels, o.labels...) {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(l.name)
			b.WriteString(`="`)
			b.WriteString(promEscape(l.value))
			b.WriteByte('"')
		}
		b.WriteString("} ")
		b.WriteString(promFloat(v))
		b.WriteByte('\n')
	}
	stageLabel := func(i int) promLabel { return promLabel{"stage", strconv.Itoa(i)} }
	attackerLabel := func(n string) promLabel { return promLabel{"attacker", n} }
	stepLabel := func(n string) promLabel { return promLabel{"step", n} }

	attacks, steps := o.sortedKeys(o.attacks), o.sortedKeys(o.steps)
	family("ultron_attacks_total", "counter", "Completed Attacks, successful or not.")
	for _, k := range attacks {
		sample("ultron_attacks_total", float64(o.attacks[k].n), attackerLabel(k.attacker), stageLabel(k.stage))
	}
	family("ultron_failures_total", "counter", "Attacks that returned an error.")
	for _, k := range attacks {
		sample("ultron_failures_total", float64(o.attacks[k].failures), attackerLabel(k.attacker), stageLabel(k.stage))
	}
	family("ultron_step_executions_total", "counter", "Completed executions of a Step.")
	for _, k := range steps {
		sample("ultron_step_executions_total", float64(o.steps[k].n), attackerLabel(k.attacker), stepLabel(k.step), stageLabel(k.stage))
	}
	family("ultron_step_failures_total", "counter", "Executions of a Step whose function returned an error.")
	for _, k := range steps {
		sample("ultron_step_failures_total", float64(o.steps[k].failures), attackerLabel(k.attacker), stepLabel(k.step), stageLabel(k.stage))
	}
	family("ultron_dropped_total", "counter", "Open Model Attacks planned but not started.")
	for _, stage := range slices.Sorted(maps.Keys(o.dropped)) {
		sample("ultron_dropped_total", float64(o.dropped[stage]), stageLabel(stage))
	}

	p := o.last
	if p == nil {
		return
	}
	stage := stageLabel(p.Stage)
	quantile := func(q float64) promLabel { return promLabel{"quantile", strconv.FormatFloat(q, 'g', -1, 64)} }
	family("ultron_attack_duration_seconds", "gauge", "Quantiles of the duration of the successful Attacks in the most recent time point.")
	for _, a := range p.Attackers {
		for _, q := range a.Quantiles {
			sample("ultron_attack_duration_seconds", promSeconds(q, a.Attacks-a.Failures), attackerLabel(a.Name), stage, quantile(q.Quantile))
		}
	}
	family("ultron_step_duration_seconds", "gauge", "Quantiles of the Service Time of the successful Step executions in the most recent time point.")
	for _, a := range p.Attackers {
		for _, s := range a.Steps {
			for _, q := range s.Quantiles {
				sample("ultron_step_duration_seconds", promSeconds(q, s.Count-s.Failures), attackerLabel(a.Name), stepLabel(s.Name), stage, quantile(q.Quantile))
			}
		}
	}
	family("ultron_throughput", "gauge", "Completed Attacks per second in the most recent time point.")
	for _, a := range p.Attackers {
		sample("ultron_throughput", a.Throughput, attackerLabel(a.Name), stage)
	}
	if p.Stage < len(o.stages) {
		switch o.stages[p.Stage].Load.(type) {
		case ClosedModel:
			family("ultron_target_concurrency", "gauge", "Target Concurrency of the running Stage, following its Ramp.")
			sample("ultron_target_concurrency", p.Level, stage)
		case OpenModel:
			family("ultron_target_arrival_rate", "gauge", "Target Arrival Rate of the running Stage, following its Ramp, in Attacks per second.")
			sample("ultron_target_arrival_rate", p.Level, stage)
		}
	}
	family("ultron_start_lag_max_seconds", "gauge", "Longest Start Lag of the Open Model Attacks in the most recent time point.")
	sample("ultron_start_lag_max_seconds", p.StartLag.Max.Seconds())
	family("ultron_start_lag_mean_seconds", "gauge", "Mean Start Lag of the Open Model Attacks in the most recent time point.")
	sample("ultron_start_lag_mean_seconds", p.StartLag.Mean.Seconds())
	family("ultron_workers_online", "gauge", "Workers online.")
	sample("ultron_workers_online", float64(p.Workers))
}

// sortedKeys orders series by stage, Attacker in Mix order, then Step.
func (o *PrometheusOutput) sortedKeys(m map[promKey]*attackCount) []promKey {
	keys := slices.Collect(maps.Keys(m))
	slices.SortFunc(keys, func(a, b promKey) int {
		return cmp.Or(cmp.Compare(a.stage, b.stage), cmp.Compare(o.attacker[a.attacker], o.attacker[b.attacker]),
			cmp.Compare(a.attacker, b.attacker), cmp.Compare(a.step, b.step))
	})
	return keys
}

// promSeconds is a quantile in seconds, or NaN when nothing succeeded.
func promSeconds(q QuantileValue, successes uint64) float64 {
	if successes == 0 {
		return math.NaN()
	}
	return q.Value.Seconds()
}

// promReserved are the label names ultron's metrics use.
var promReserved = map[string]bool{"attacker": true, "step": true, "stage": true, "quantile": true}

// promRunLabels makes the labels of a Run valid Prometheus labels that do
// not collide with ultron's, sorted by name.
func promRunLabels(labels map[string]string) []promLabel {
	out := make([]promLabel, 0, len(labels))
	seen := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		name := promLabelName(k)
		if promReserved[name] || strings.HasPrefix(name, "__") {
			name = "run_" + name
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, promLabel{name, labels[k]})
	}
	slices.SortFunc(out, func(a, b promLabel) int { return cmp.Compare(a.name, b.name) })
	return out
}

// promLabelName replaces the characters a label name cannot have with "_".
func promLabelName(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z':
		case '0' <= r && r <= '9' && i > 0:
		default:
			r = '_'
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

var promEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func promEscape(s string) string { return promEscaper.Replace(s) }

func promFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
