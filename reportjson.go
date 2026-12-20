package ultron

// This file holds the JSON encoding of a Report: the format of the JSON file
// output and of the Report the REST interface serves. The document is
// {"formatVersion": N, "report": {...}}; the report object has the fields of
// Report under their Go names, so it follows Report as it grows. Durations
// are integer nanoseconds and times RFC 3339. Enums are words. A Load Model
// says which one it is in "Model". A distribution gives its count, minimum,
// maximum, mean and configured quantiles, plus "Sketch", the lossless binary
// encoding of the whole distribution (base64) that DecodeReport restores.

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
	"github.com/DataDog/sketches-go/ddsketch/store"
)

// ReportFormatVersion is the version of the JSON encoding of a Report that
// EncodeReport writes. It changes only when a change would break existing
// readers; adding fields does not change it.
const ReportFormatVersion = 1

type reportDocument struct {
	FormatVersion int     `json:"formatVersion"`
	Report        *Report `json:"report"`
}

// EncodeReport writes r to w as a versioned JSON document (see
// ReportFormatVersion).
func EncodeReport(w io.Writer, r *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(reportDocument{FormatVersion: ReportFormatVersion, Report: r})
}

// DecodeReport reads a Report that EncodeReport wrote. It rejects documents
// of another format version.
func DecodeReport(r io.Reader) (*Report, error) {
	var doc struct {
		FormatVersion int             `json:"formatVersion"`
		Report        json.RawMessage `json:"report"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("ultron: decoding a Report: %w", err)
	}
	if doc.FormatVersion != ReportFormatVersion {
		return nil, fmt.Errorf("ultron: Report format version %d is not supported, want %d", doc.FormatVersion, ReportFormatVersion)
	}
	rep := new(Report)
	if err := json.Unmarshal(doc.Report, rep); err != nil {
		return nil, fmt.Errorf("ultron: decoding a Report: %w", err)
	}
	return rep, nil
}

// MarshalText makes a Phase a word in JSON.
func (p Phase) MarshalText() ([]byte, error) { return []byte(p.String()), nil }

// UnmarshalText reads what MarshalText wrote.
func (p *Phase) UnmarshalText(b []byte) error {
	return unmarshalEnum(b, p, "Phase", PhaseRamp, PhaseSteady)
}

// MarshalText makes an EventKind a word in JSON.
func (k EventKind) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// UnmarshalText reads what MarshalText wrote.
func (k *EventKind) UnmarshalText(b []byte) error {
	return unmarshalEnum(b, k, "EventKind", EventWarning, EventSegmentFinalized, EventWorkerJoined, EventWorkerLeft, EventRebalanced)
}

// MarshalText makes a MetricKind a word in JSON.
func (k MetricKind) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// UnmarshalText reads what MarshalText wrote.
func (k *MetricKind) UnmarshalText(b []byte) error {
	return unmarshalEnum(b, k, "MetricKind", MetricCount, MetricObserve)
}

func unmarshalEnum[T interface {
	comparable
	String() string
}](b []byte, dst *T, what string, values ...T) error {
	for _, v := range values {
		if v.String() == string(b) {
			*dst = v
			return nil
		}
	}
	return fmt.Errorf("ultron: unknown %s %q", what, b)
}

type exitConditionJSON struct {
	Duration time.Duration
	Attacks  uint64
}

// MarshalJSON gives the duration and the number of Attacks of the
// condition; zero means not set.
func (e ExitCondition) MarshalJSON() ([]byte, error) {
	return json.Marshal(exitConditionJSON{Duration: e.duration, Attacks: e.attacks})
}

// UnmarshalJSON reads what MarshalJSON wrote.
func (e *ExitCondition) UnmarshalJSON(b []byte) error {
	var v exitConditionJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*e = ExitCondition{duration: v.Duration, attacks: v.Attacks}
	return nil
}

// The name of each Load Model in JSON.
const (
	modelClosed = "closed"
	modelOpen   = "open"
)

// MarshalJSON gives the fields of the model and "Model": "closed".
func (m ClosedModel) MarshalJSON() ([]byte, error) {
	type plain ClosedModel
	return json.Marshal(struct {
		Model string
		plain
	}{modelClosed, plain(m)})
}

// MarshalJSON gives the fields of the model and "Model": "open".
func (m OpenModel) MarshalJSON() ([]byte, error) {
	type plain OpenModel
	return json.Marshal(struct {
		Model string
		plain
	}{modelOpen, plain(m)})
}

// UnmarshalJSON reads a StageReport, Load Model included.
func (s *StageReport) UnmarshalJSON(b []byte) error {
	type plain StageReport
	var v struct {
		plain
		Load json.RawMessage
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	load, err := decodeLoad(v.Load, json.Unmarshal)
	if err != nil {
		return fmt.Errorf("ultron: %w", err)
	}
	*s = StageReport(v.plain)
	s.Load = load
	return nil
}

type distributionJSON[V any] struct {
	Count uint64
	// Sum is a float for durations too, in nanoseconds: see
	// Distribution.sum.
	Sum       float64
	Min, Max  V
	Mean      V
	Quantiles []quantileJSON[V]
	// Sketch is the binary encoding of the DDSketch.
	Sketch []byte
}

type quantileJSON[V any] struct {
	Quantile float64
	Value    V
}

func encodeSketch(s *ddsketch.DDSketch) []byte {
	var b []byte
	s.Encode(&b, true)
	return b
}

func decodeSketch(b []byte) (*ddsketch.DDSketch, error) {
	if len(b) == 0 {
		return ddsketch.NewDDSketchFromStoreProvider(durationMapping, store.DefaultProvider), nil
	}
	s, err := ddsketch.DecodeDDSketch(b, store.DefaultProvider, durationMapping)
	if err != nil {
		return nil, fmt.Errorf("ultron: decoding a distribution: %w", err)
	}
	return s, nil
}

// marshalDistribution writes a distribution: its count, sum, minimum, maximum
// and mean, its value at each of qs (at gives it), and its sketch.
func marshalDistribution[V any](count uint64, sum float64, min, max, mean V, sketch *ddsketch.DDSketch, qs []float64, at func(float64) V) ([]byte, error) {
	v := distributionJSON[V]{Count: count, Sum: sum, Min: min, Max: max, Mean: mean, Sketch: encodeSketch(sketch)}
	for _, q := range qs {
		v.Quantiles = append(v.Quantiles, quantileJSON[V]{q, at(q)})
	}
	return json.Marshal(v)
}

// unmarshalDistribution reads what marshalDistribution wrote, returning the
// decoded sketch and the quantiles listed.
func unmarshalDistribution[V any](b []byte) (v distributionJSON[V], sketch *ddsketch.DDSketch, qs []float64, err error) {
	if err := json.Unmarshal(b, &v); err != nil {
		return v, nil, nil, err
	}
	if sketch, err = decodeSketch(v.Sketch); err != nil {
		return v, nil, nil, err
	}
	for _, q := range v.Quantiles {
		qs = append(qs, q.Quantile)
	}
	return v, sketch, qs, nil
}

// MarshalJSON gives the count, sum, minimum, maximum and mean of the
// durations, their value at the quantiles the Run was configured with, and
// the whole distribution in "Sketch".
func (d *Distribution) MarshalJSON() ([]byte, error) {
	return marshalDistribution(d.count, d.sum, d.min, d.max, d.Mean(), d.sketch, d.reportQuantiles(), d.Quantile)
}

// UnmarshalJSON reads what MarshalJSON wrote.
func (d *Distribution) UnmarshalJSON(b []byte) error {
	v, s, qs, err := unmarshalDistribution[time.Duration](b)
	if err != nil {
		return err
	}
	*d = Distribution{sketch: s, count: v.Count, sum: v.Sum, min: v.Min, max: v.Max, quantiles: qs}
	return nil
}

// MarshalJSON gives the count, sum, minimum, maximum and mean of the
// values, their value at the quantiles the Run was configured with, and the
// whole distribution in "Sketch".
func (d *ValueDistribution) MarshalJSON() ([]byte, error) {
	return marshalDistribution(d.count, d.sum, d.min, d.max, d.Mean(), d.sketch, d.reportQuantiles(), d.Quantile)
}

// UnmarshalJSON reads what MarshalJSON wrote.
func (d *ValueDistribution) UnmarshalJSON(b []byte) error {
	v, s, qs, err := unmarshalDistribution[float64](b)
	if err != nil {
		return err
	}
	*d = ValueDistribution{sketch: s, count: v.Count, sum: v.Sum, min: v.Min, max: v.Max, quantiles: qs}
	return nil
}
