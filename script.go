package ultron

// This file holds what a script author uses inside Fire: Steps, waits that
// do not count, per-Virtual-User state, the indexes for spreading test data,
// skipping an Attack, custom metrics and Failure categories.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Step runs fn as a Step named name of the Attack ctx belongs to, and returns
// fn's error unchanged. Each Step name gets its own row of statistics under
// the Attacker: how many times it ran, how many times fn returned an error,
// and the distribution of its Service Time. A failing Step does not stop the
// Attack and does not make it a Failure: only what Fire returns decides that.
//
// Steps can be nested; each is counted on its own, by name, with no
// hierarchy, and an outer Step's time includes the inner ones. Time spent in
// Sleep is not counted; time spent in time.Sleep is. A Sleep counts against
// the Steps it is called in, through the ctx their fn was given, and against
// no other: goroutines Fire starts may run Steps side by side. Sleeps that
// overlap inside one Step are each left out in full, so keep them out of
// Steps whose time matters.
//
// An Attacker has at most 100 Step names by default (see WithStepLimit);
// further names are counted as "(other)", with one warning.
//
// Outside an Attack, Step just calls fn.
func Step(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	sc := scopeOf(ctx)
	if sc == nil {
		return fn(ctx)
	}
	frame := &stepFrame{parent: frameOf(ctx)}
	start := time.Now()
	err := fn(context.WithValue(ctx, stepFrameKey{}, frame))
	sc.addStep(name, max(time.Since(start)-time.Duration(frame.excluded.Load()), 0), err != nil)
	return err
}

// stepFrame is the time to leave out of one Step in progress: what Sleep
// waited, and what State spent creating a state, under the Step's ctx. It
// is kept per Step, not per Attack, so that what one goroutine of an Attack
// waits is not taken out of the Steps of another.
type stepFrame struct {
	excluded atomic.Int64 // nanoseconds
	parent   *stepFrame   // the Step this one is nested in
}

type stepFrameKey struct{}

func frameOf(ctx context.Context) *stepFrame {
	f, _ := ctx.Value(stepFrameKey{}).(*stepFrame)
	return f
}

// excludeFrom leaves d out of the Attack of sc and of every Step in progress
// under ctx.
func excludeFrom(ctx context.Context, sc *attackScope, d time.Duration) {
	for f := frameOf(ctx); f != nil; f = f.parent {
		f.excluded.Add(int64(d))
	}
	sc.exclude(d)
}

// Sleep waits d, or until ctx ends, in which case it returns the cause. The
// time it waits counts neither towards the Attack's Service Time nor towards
// the Steps it is in. Use it rather than time.Sleep for waits that are part
// of a user journey but not of what is being measured.
//
// Sleep follows how the Run stops. When a Stage ends or the load goes down,
// Sleep runs its course and the Attack completes and counts. When the Run is
// aborted, or the Attack is cancelled because its segment's finalization
// wait ran out, Sleep returns at once with an error matching
// context.Canceled.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	start := time.Now()
	t := time.NewTimer(d)
	defer t.Stop()
	var err error
	select {
	case <-t.C:
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	if sc := scopeOf(ctx); sc != nil {
		excludeFrom(ctx, sc, time.Since(start))
	}
	return err
}

// State returns the state of type T of the Virtual User running the Attack
// ctx belongs to. The first call calls init to create it; later calls, in
// any Attack and any Stage of the Run, return the same value. A Virtual User
// runs its Attacks one after another, so the state needs no lock.
//
// If init returns an error, State returns it and the next call tries again.
// The time init takes does not count towards the Attack; wrap the work in
// init in a Step to measure it.
//
// If the state has a method Close() error, it is called when the Virtual
// User is discarded: at the end of the Run, when the Worker loses the
// Controller, and when the Worker shuts down. Cleaning up is best effort:
// the Worker waits for all Close calls together at most 10 seconds by
// default (see WithCleanupTimeout), and what they record is not counted.
//
// State keeps one value per type: use distinct types for distinct states.
func State[T any](ctx context.Context, init func(ctx context.Context) (T, error)) (T, error) {
	var zero T
	vu := virtualUserOf(ctx)
	if vu == nil {
		return zero, errors.New("ultron: State called outside an Attack")
	}
	key := reflect.TypeFor[T]()
	if v, ok := vu.state(key); ok {
		return v.(T), nil
	}

	// init runs in a frame of its own, to tell the waits it made through
	// Sleep, which are already left out, from the rest of its time.
	frame := &stepFrame{parent: frameOf(ctx)}
	start := time.Now()
	v, err := init(context.WithValue(ctx, stepFrameKey{}, frame))
	excludeFrom(ctx, &vu.scope, max(time.Since(start)-time.Duration(frame.excluded.Load()), 0))
	if err != nil {
		return zero, err
	}
	return vu.setState(key, v).(T), nil
}

// ErrSkip, returned by Fire, skips the Attack: it is neither a success nor a
// Failure and is counted nowhere but in the Report's number of skipped
// Attacks. Under the Closed Model the Think Time follows as usual.
var ErrSkip = errors.New("ultron: attack skipped")

// FailureCategorizer can be implemented by the errors Fire returns to name
// the category of the Failure. Without it, the category is the error text,
// cut to 200 characters. The categories "panic" and "timeout" are taken by
// the framework.
type FailureCategorizer interface {
	FailureCategory() string
}

const (
	// CategoryPanic is the category of an Attack whose Fire panicked.
	CategoryPanic = "panic"
	// CategoryTimeout is the category of an Attack that failed after its
	// timeout passed (see Plan.SetAttackTimeout).
	CategoryTimeout = "timeout"
	// OtherName is the Step name and Failure category that the names beyond
	// an Attacker's limit are counted under.
	OtherName = "(other)"

	maxCategoryLength = 200
)

// failureCategory names the category of a Failure that returned err.
func failureCategory(err error) string {
	var c FailureCategorizer
	if errors.As(err, &c) {
		if name := c.FailureCategory(); name != "" {
			return name
		}
	}
	return truncate(err.Error(), maxCategoryLength)
}

// truncate cuts s to at most n characters.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i, count := 0, 0
	for i = range s {
		if count == n {
			break
		}
		count++
	}
	return s[:i]
}

// Count adds n to the custom counter named name of the Attacker whose Attack
// ctx belongs to. The Report gives its total and rate per second, split by
// segment like everything else, and the time series carries it.
//
// An Attacker has at most 20 custom metric names by default (see
// WithMetricLimit); further names are dropped, with one warning. Outside an
// Attack, and in Attacks that are skipped or cancelled, Count does nothing.
func Count(ctx context.Context, name string, n int64) {
	if sc := scopeOf(ctx); sc != nil {
		sc.addSample(metricSample{name: name, n: n})
	}
}

// Observe records v into the custom distribution named name of the Attacker
// whose Attack ctx belongs to. The Report gives the same quantiles as for
// durations. The limits of Count apply.
func Observe(ctx context.Context, name string, v float64) {
	if sc := scopeOf(ctx); sc != nil {
		sc.addSample(metricSample{name: name, observe: true, v: v})
	}
}

// WorkerIndex returns the index of the Worker running the Attack ctx belongs
// to. Workers are numbered from 0 in the order they register with the
// Controller, and a Worker that reconnects gets a new, larger index: leave
// room for that when splitting data by index.
func WorkerIndex(ctx context.Context) (int, bool) {
	vu := virtualUserOf(ctx)
	if vu == nil {
		return 0, false
	}
	return vu.workerIndex, true
}

// VirtualUserIndex returns the index of the Virtual User running the Attack
// ctx belongs to, counted from 0 within its Worker.
func VirtualUserIndex(ctx context.Context) (int, bool) {
	vu := virtualUserOf(ctx)
	if vu == nil {
		return 0, false
	}
	return vu.index, true
}

// vuKey is the context key of the Virtual User running an Attack.
type vuKey struct{}

func virtualUserOf(ctx context.Context) *virtualUser {
	vu, _ := ctx.Value(vuKey{}).(*virtualUser)
	return vu
}

func scopeOf(ctx context.Context) *attackScope {
	if vu := virtualUserOf(ctx); vu != nil {
		return &vu.scope
	}
	return nil
}

// attackScope collects what one Attack records besides its own Result: its
// Steps, its custom metrics and the time to leave out of its Service Time.
// Each Virtual User has one and reuses it from Attack to Attack. What is
// recorded while no Attack is open (between Attacks, while cleaning up) is
// dropped. Its methods may be called from goroutines Fire starts.
type attackScope struct {
	limits *limits // set before the Virtual User first runs

	mu       sync.Mutex
	open     bool
	attacker string
	excluded time.Duration
	steps    []stepResult
	samples  []metricSample

	// The outcome of the Attack, set once it is closed.
	elapsed  time.Duration
	skipped  bool
	failed   bool
	category string
}

type stepResult struct {
	name   string
	d      time.Duration
	failed bool
}

type metricSample struct {
	name    string
	observe bool
	n       int64
	v       float64
}

// begin opens the scope for an Attack of attacker.
func (sc *attackScope) begin(attacker string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.open = true
	sc.attacker = attacker
	sc.excluded = 0
	sc.steps = sc.steps[:0]
	sc.samples = sc.samples[:0]
}

// end closes the scope: nothing more is recorded into it.
func (sc *attackScope) end() {
	sc.mu.Lock()
	sc.open = false
	sc.mu.Unlock()
}

func (sc *attackScope) exclude(d time.Duration) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.open {
		sc.excluded += d
	}
}

func (sc *attackScope) addStep(name string, d time.Duration, failed bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if !sc.open {
		return
	}
	if !sc.limits.steps.admit(sc.attacker, name) {
		name = OtherName
	}
	sc.steps = append(sc.steps, stepResult{name: name, d: d, failed: failed})
}

func (sc *attackScope) addSample(s metricSample) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if !sc.open || !sc.limits.metrics.admit(sc.attacker, s.name) {
		return
	}
	sc.samples = append(sc.samples, s)
}

// setOutcome records the Result of the closed Attack. Service Time leaves
// out the excluded time.
func (sc *attackScope) setOutcome(elapsed time.Duration, err error, category string) {
	sc.elapsed = max(elapsed-sc.excluded, 0)
	sc.skipped = errors.Is(err, ErrSkip)
	sc.failed = err != nil && !sc.skipped
	sc.category = ""
	if sc.failed {
		if category == "" {
			category = failureCategory(err)
		}
		if !sc.limits.categories.admit(sc.attacker, category) {
			category = OtherName
		}
		sc.category = category
	}
}

// flush adds the closed Attack to sh under segment seg.
func (sc *attackScope) flush(sh *statsShard, seg segmentKey) {
	st := sh.rowOf(statKey{segment: seg, attacker: sc.attacker})
	if sc.skipped {
		st.skipped++
		return
	}
	st.record(sc.elapsed, sc.failed)
	if sc.failed {
		st.addCategory(sc.category, 1)
	}
	for _, s := range sc.samples {
		if s.observe {
			st.observedOf(s.name).add(s.v)
		} else {
			st.addCount(s.name, s.n)
		}
	}
	for _, s := range sc.steps {
		sh.set.get(statKey{segment: seg, attacker: sc.attacker, step: s.name}).record(s.d, s.failed)
	}
}

// limits caps, per Attacker, the number of Step names, Failure categories and
// custom metric names.
type limits struct {
	steps, categories, metrics *nameLimiter
}

const (
	defaultStepLimit     = 100
	defaultCategoryLimit = 50
	defaultMetricLimit   = 20
)

func newLimits(steps, categories, metrics int, warn func(msg string)) *limits {
	return &limits{
		steps:      newNameLimiter("Step names", steps, "further ones are counted as "+OtherName, warn),
		categories: newNameLimiter("Failure categories", categories, "further ones are counted as "+OtherName, warn),
		metrics:    newNameLimiter("custom metric names", metrics, "further ones are dropped", warn),
	}
}

// nameLimiter admits at most limit distinct names per Attacker and warns the
// first time an Attacker goes over. OtherName is always admitted.
type nameLimiter struct {
	what, then string
	limit      int
	warn       func(msg string)

	mu    sync.RWMutex
	names map[string]map[string]bool // Attacker → admitted names
	over  map[string]bool            // Attackers that went over
}

func newNameLimiter(what string, limit int, then string, warn func(string)) *nameLimiter {
	return &nameLimiter{what: what, then: then, limit: limit, warn: warn, names: map[string]map[string]bool{}, over: map[string]bool{}}
}

func (l *nameLimiter) admit(attacker, name string) bool {
	if name == OtherName {
		return true
	}
	l.mu.RLock()
	ok := l.names[attacker][name]
	l.mu.RUnlock()
	if ok {
		return true
	}

	l.mu.Lock()
	names := l.names[attacker]
	if names == nil {
		names = map[string]bool{}
		l.names[attacker] = names
	}
	if names[name] || len(names) < l.limit {
		names[name] = true
		l.mu.Unlock()
		return true
	}
	first := !l.over[attacker]
	l.over[attacker] = true
	l.mu.Unlock()
	if first {
		l.warn(l.message(attacker))
	}
	return false
}

// message is the warning about attacker going over the limit. Worker and
// Controller word it the same, so the Controller can tell repeats apart.
func (l *nameLimiter) message(attacker string) string {
	return fmt.Sprintf("attacker %q has more than %d %s; %s", attacker, l.limit, l.what, l.then)
}
