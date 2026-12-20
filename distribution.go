package ultron

import (
	"math"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
	"github.com/DataDog/sketches-go/ddsketch/mapping"
	"github.com/DataDog/sketches-go/ddsketch/store"
)

// relativeAccuracy is the relative error of every quantile a Distribution
// returns.
const relativeAccuracy = 0.01

// Distribution is a distribution of durations. Quantiles are accurate to
// within 1% of the true value; durations below one microsecond count as zero.
// The count, minimum and maximum are exact, and so is the mean up to the
// precision of a float64.
//
// The zero value is not usable; Distributions come from a Report.
type Distribution struct {
	// sketch holds values in microseconds.
	sketch *ddsketch.DDSketch
	count  uint64
	// sum is in nanoseconds; a float, because the durations of a long Run
	// at a high Throughput add up to more than an int64 holds.
	sum      float64
	min, max time.Duration
	// quantiles are those the Run was configured with: the ones its JSON
	// encoding and the built-in outputs give.
	quantiles []float64
}

var durationMapping = func() mapping.IndexMapping {
	m, err := mapping.NewLogarithmicMapping(relativeAccuracy)
	if err != nil {
		panic(err)
	}
	return m
}()

func newDistribution() *Distribution {
	return &Distribution{sketch: ddsketch.NewDDSketchFromStoreProvider(durationMapping, store.DefaultProvider)}
}

func (d *Distribution) add(v time.Duration) {
	micros := float64(v) / float64(time.Microsecond)
	if micros < 1 {
		micros = 0
	}
	// The value is finite, non-negative and far below the sketch's upper
	// bound, so Add cannot fail.
	_ = d.sketch.Add(micros)
	if d.count == 0 || v < d.min {
		d.min = v
	}
	if d.count == 0 || v > d.max {
		d.max = v
	}
	d.count++
	d.sum += float64(v)
}

func (d *Distribution) merge(o *Distribution) {
	if o.count == 0 {
		return
	}
	// Both sketches share durationMapping, so merging cannot fail and is
	// lossless.
	_ = d.sketch.MergeWith(o.sketch)
	if d.count == 0 || o.min < d.min {
		d.min = o.min
	}
	if d.count == 0 || o.max > d.max {
		d.max = o.max
	}
	d.count += o.count
	d.sum += o.sum
}

func (d *Distribution) clone() *Distribution {
	c := *d
	c.sketch = d.sketch.Copy()
	return &c
}

// Count returns the number of recorded durations.
func (d *Distribution) Count() uint64 { return d.count }

// Min returns the smallest recorded duration, or 0 if there is none.
func (d *Distribution) Min() time.Duration { return d.min }

// Max returns the largest recorded duration, or 0 if there is none.
func (d *Distribution) Max() time.Duration { return d.max }

// Mean returns the average duration, or 0 if there is none.
func (d *Distribution) Mean() time.Duration {
	if d.count == 0 {
		return 0
	}
	return time.Duration(math.Round(d.sum / float64(d.count)))
}

// Quantile returns the duration at quantile q, where q is in [0, 1]; for
// example 0.99 is p99. It returns 0 if nothing was recorded.
func (d *Distribution) Quantile(q float64) time.Duration {
	if d.count == 0 {
		return 0
	}
	q = min(max(q, 0), 1)
	micros, err := d.sketch.GetValueAtQuantile(q)
	if err != nil {
		return 0
	}
	return time.Duration(math.Round(micros * float64(time.Microsecond)))
}

// ValueDistribution is a distribution of the values of a custom metric (see
// Observe). Quantiles are accurate to within 1% of the true value; the
// count, minimum, maximum and mean are exact.
//
// The zero value is not usable; ValueDistributions come from a Report.
type ValueDistribution struct {
	sketch   *ddsketch.DDSketch
	count    uint64
	sum      float64
	min, max float64
	// quantiles: see Distribution.
	quantiles []float64
}

func newValueDistribution() *ValueDistribution {
	return &ValueDistribution{sketch: ddsketch.NewDDSketchFromStoreProvider(durationMapping, store.DefaultProvider)}
}

// add records v; NaN and infinite values, and values beyond what the sketch
// can hold, are ignored.
func (d *ValueDistribution) add(v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) || d.sketch.Add(v) != nil {
		return
	}
	if d.count == 0 || v < d.min {
		d.min = v
	}
	if d.count == 0 || v > d.max {
		d.max = v
	}
	d.count++
	d.sum += v
}

func (d *ValueDistribution) merge(o *ValueDistribution) {
	if o.count == 0 {
		return
	}
	_ = d.sketch.MergeWith(o.sketch)
	if d.count == 0 || o.min < d.min {
		d.min = o.min
	}
	if d.count == 0 || o.max > d.max {
		d.max = o.max
	}
	d.count += o.count
	d.sum += o.sum
}

func (d *ValueDistribution) clone() *ValueDistribution {
	c := *d
	c.sketch = d.sketch.Copy()
	return &c
}

// Count returns the number of recorded values.
func (d *ValueDistribution) Count() uint64 { return d.count }

// Sum returns the sum of the recorded values.
func (d *ValueDistribution) Sum() float64 { return d.sum }

// Min returns the smallest recorded value, or 0 if there is none.
func (d *ValueDistribution) Min() float64 { return d.min }

// Max returns the largest recorded value, or 0 if there is none.
func (d *ValueDistribution) Max() float64 { return d.max }

// Mean returns the average value, or 0 if there is none.
func (d *ValueDistribution) Mean() float64 {
	if d.count == 0 {
		return 0
	}
	return d.sum / float64(d.count)
}

// Quantile returns the value at quantile q, where q is in [0, 1]. It returns
// 0 if nothing was recorded.
func (d *ValueDistribution) Quantile(q float64) float64 {
	if d.count == 0 {
		return 0
	}
	v, err := d.sketch.GetValueAtQuantile(min(max(q, 0), 1))
	if err != nil {
		return 0
	}
	return v
}

// reportQuantiles returns the quantiles to give for d: those of the Run, or
// the default ones.
func (d *Distribution) reportQuantiles() []float64 {
	if d.quantiles != nil {
		return d.quantiles
	}
	return defaultQuantiles
}

// reportQuantiles: see Distribution.reportQuantiles.
func (d *ValueDistribution) reportQuantiles() []float64 {
	if d.quantiles != nil {
		return d.quantiles
	}
	return defaultQuantiles
}
