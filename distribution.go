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
// The count, minimum, maximum and mean are exact.
//
// The zero value is not usable; Distributions come from a Report.
type Distribution struct {
	// sketch holds values in microseconds.
	sketch   *ddsketch.DDSketch
	count    uint64
	sum      time.Duration
	min, max time.Duration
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
	d.sum += v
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
	return d.sum / time.Duration(d.count)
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
