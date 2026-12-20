// Package influxdbv1 is an ultron Output that writes the time series of a
// Run to InfluxDB 1.x over its HTTP API.
//
// Every time point becomes one line per Attacker in the measurement (default
// "ultron"), timestamped with the time point, tagged with the Attacker, the
// Plan, the index of the running Stage and the labels of the Run. A label
// whose key is taken, by one of those three or by another label, gets the
// prefix "run_". What the line protocol cannot carry in a name is replaced:
// a backslash by a slash, a control character by a space. Its fields
// are attacks, failures and skipped (integers), throughput (Attacks per
// second), failure_ratio, and, when some Attack succeeded during the period,
// max_ms and one field per configured quantile, such as p99_ms or p99.9_ms,
// in milliseconds: the Response Time under the Open Model, the Service Time
// under the Closed Model.
package influxdbv1

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jacexh/ultron/v3"
)

// Output writes every time point of a Run to InfluxDB 1.x.
type Output struct {
	ultron.NopOutput

	write       *url.URL
	client      *http.Client
	measurement string
	user, pass  string
	auth        bool

	mu   sync.Mutex
	tags []tag // of the Run, sorted by key
}

// Option configures an Output.
type Option func(*Output)

// WithDatabase sets the database to write to. The default is "ultron".
func WithDatabase(db string) Option {
	return func(o *Output) { setQuery(o.write, "db", db) }
}

// WithRetentionPolicy sets the retention policy to write to. The default is
// the database's.
func WithRetentionPolicy(rp string) Option {
	return func(o *Output) { setQuery(o.write, "rp", rp) }
}

// WithMeasurement sets the measurement of the lines. The default is
// "ultron". New refuses a name that is empty or starts with "#", which
// InfluxDB reads as a comment.
func WithMeasurement(name string) Option {
	return func(o *Output) { o.measurement = name }
}

// WithCredentials authenticates the writes with HTTP basic authentication.
func WithCredentials(user, password string) Option {
	return func(o *Output) { o.user, o.pass, o.auth = user, password, true }
}

// WithHTTPClient sets the HTTP client that writes. The default is a client
// with a ten-second timeout.
func WithHTTPClient(c *http.Client) Option {
	return func(o *Output) {
		if c != nil {
			o.client = c
		}
	}
}

// New returns an Output that writes to the InfluxDB at addr, such as
// "http://localhost:8086".
func New(addr string, opts ...Option) (*Output, error) {
	u, err := url.Parse(addr)
	if err != nil {
		return nil, fmt.Errorf("influxdbv1: address %q: %w", addr, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("influxdbv1: address %q: want an http or https URL", addr)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("influxdbv1: address %q: no host", addr)
	}
	u = u.JoinPath("write")
	u.RawQuery = url.Values{"db": {"ultron"}, "precision": {"ns"}}.Encode()
	o := &Output{write: u, client: &http.Client{Timeout: 10 * time.Second}, measurement: "ultron"}
	for _, opt := range opts {
		opt(o)
	}
	o.measurement = sanitize(o.measurement)
	if strings.TrimSpace(o.measurement) == "" || strings.HasPrefix(o.measurement, "#") {
		return nil, fmt.Errorf("influxdbv1: measurement %q: want a name that is not empty and does not start with #", o.measurement)
	}
	return o, nil
}

func setQuery(u *url.URL, k, v string) {
	q := u.Query()
	q.Set(k, v)
	u.RawQuery = q.Encode()
}

type tag struct{ key, value string }

// OnRunStart takes the Plan name and the labels of the Run as tags.
func (o *Output) OnRunStart(_ context.Context, info ultron.RunInfo) error {
	tags := []tag{{"plan", sanitize(info.Plan)}}
	taken := map[string]bool{"attacker": true, "plan": true, "stage": true}
	for _, k := range slices.Sorted(maps.Keys(info.Labels)) {
		key := sanitize(k)
		if key == "" {
			continue
		}
		// InfluxDB refuses a line with the same tag key twice.
		for taken[key] {
			key = "run_" + key
		}
		taken[key] = true
		tags = append(tags, tag{key, sanitize(info.Labels[k])})
	}
	o.mu.Lock()
	o.tags = tags
	o.mu.Unlock()
	return nil
}

// OnTimePoint writes one line per Attacker.
func (o *Output) OnTimePoint(ctx context.Context, p ultron.TimePoint) error {
	o.mu.Lock()
	runTags := o.tags
	o.mu.Unlock()

	var body bytes.Buffer
	for _, a := range p.Attackers {
		tags := append([]tag{{"attacker", sanitize(a.Name)}, {"stage", strconv.Itoa(p.Stage)}}, runTags...)
		slices.SortStableFunc(tags, func(x, y tag) int { return strings.Compare(x.key, y.key) })
		body.WriteString(escape(o.measurement, measurementEscaper))
		for _, t := range tags {
			if t.key == "" || t.value == "" {
				continue // InfluxDB rejects empty tags
			}
			fmt.Fprintf(&body, ",%s=%s", escape(t.key, tagEscaper), escape(t.value, tagEscaper))
		}
		ratio := 0.0
		if a.Attacks > 0 {
			ratio = float64(a.Failures) / float64(a.Attacks)
		}
		fmt.Fprintf(&body, " attacks=%di,failures=%di,skipped=%di,throughput=%s,failure_ratio=%s",
			a.Attacks, a.Failures, a.Skipped, floatText(a.Throughput), floatText(ratio))
		if a.Attacks > a.Failures {
			fmt.Fprintf(&body, ",max_ms=%s", millis(a.Max))
			for _, q := range a.Quantiles {
				name := "p" + strconv.FormatFloat(q.Quantile*100, 'f', -1, 64) + "_ms"
				fmt.Fprintf(&body, ",%s=%s", escape(name, tagEscaper), millis(q.Value))
			}
		}
		fmt.Fprintf(&body, " %d\n", p.Time.UnixNano())
	}
	if body.Len() == 0 {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.write.String(), &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	if o.auth {
		req.SetBasicAuth(o.user, o.pass)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return fmt.Errorf("influxdbv1: write: %w", err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	// Read the rest, so that the connection serves the next write.
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("influxdbv1: write: %s: %s", resp.Status, bytes.TrimSpace(msg))
	}
	return nil
}

var (
	measurementEscaper = strings.NewReplacer(`,`, `\,`, ` `, `\ `)
	tagEscaper         = strings.NewReplacer(`,`, `\,`, `=`, `\=`, ` `, `\ `)
)

// sanitize replaces in a measurement, a tag key or a tag value what the line
// protocol has no way to write. A backslash cannot be escaped: before a
// comma, a space or an equals sign, or at the end, it would join the name to
// what follows it. It becomes a slash. A control character, such as a line
// break that would end the line, becomes a space.
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\\':
			return '/'
		case r < ' ' || r == 0x7f:
			return ' '
		}
		return r
	}, s)
}

func escape(s string, r *strings.Replacer) string { return r.Replace(s) }

// floatText is v as a field value; NaN and infinities, which InfluxDB refuses,
// become 0.
func floatText(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func millis(d time.Duration) string {
	return floatText(float64(d) / float64(time.Millisecond))
}
