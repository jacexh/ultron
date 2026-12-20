// Benchmark measures how many Attacks per second a single Local Run drives,
// the way the v2 baseline was measured (jacexh/ultron#4): one Attacker that
// does nothing, optionally after a sleep, a Closed Model Stage at a fixed
// Concurrency, and the Attacks counted over a window after a warm-up.
//
//	go run ./benchmark -procs 16 -users 100
//	go run ./benchmark -procs 16 -users 100 -raw   # goroutines, no ultron
//	go run ./benchmark -procs 16 -users 20000 -sleep 100ms
//
// -counter says how Attacks are counted:
//
//   - report: Fire does nothing; the count is the Attacks of the Report's
//     time points cut during the window (the Throughput ultron reports).
//   - vu: Fire adds one to a counter of its own Virtual User.
//   - shared: Fire adds one to a counter shared by all, as the v2 baseline
//     did. Past a few million Attacks per second on several cores, that
//     counter is what limits the figure.
//
// With -raw, report counts like vu.
//
// It prints one line starting with RESULT. docs/perf/v3.md records the
// numbers and how they were taken.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"sync/atomic"
	"time"

	"github.com/jacexh/ultron/v3"
)

var (
	sleep   time.Duration
	counter string
	shared  atomic.Uint64
	perVU   []paddedCounter
)

// paddedCounter takes a cache line of its own.
type paddedCounter struct {
	n atomic.Uint64
	_ [56]byte
}

// fired returns how many times Fire was counted so far.
func fired() uint64 {
	if counter == "shared" {
		return shared.Load()
	}
	var n uint64
	for i := range perVU {
		n += perVU[i].n.Load()
	}
	return n
}

type benchmarkAttacker struct{}

func (benchmarkAttacker) Name() string { return "benchmark" }

func (benchmarkAttacker) Fire(ctx context.Context) error {
	if sleep > 0 {
		time.Sleep(sleep)
	}
	switch counter {
	case "shared":
		shared.Add(1)
	case "vu":
		i, _ := ultron.VirtualUserIndex(ctx)
		perVU[i].n.Add(1)
	}
	return nil
}

func main() {
	procs := flag.Int("procs", runtime.NumCPU(), "GOMAXPROCS")
	users := flag.Int("users", 100, "Concurrency: Virtual Users (goroutines with -raw)")
	warmup := flag.Duration("warmup", 4*time.Second, "time before the measurement window")
	window := flag.Duration("dur", 10*time.Second, "measurement window")
	raw := flag.Bool("raw", false, "call Fire from plain goroutines, without ultron")
	cpuProfile := flag.String("cpuprofile", "", "write a CPU profile of the window to this file")
	mutexProfile := flag.String("mutexprofile", "", "write a mutex profile of the window to this file")
	blockProfile := flag.String("blockprofile", "", "write a block profile of the window to this file")
	flag.DurationVar(&sleep, "sleep", 0, "how long each Fire sleeps")
	flag.StringVar(&counter, "counter", "report", "how Attacks are counted: report, vu or shared")
	flag.Parse()
	switch counter {
	case "report", "vu", "shared":
	default:
		fmt.Fprintln(os.Stderr, "-counter must be report, vu or shared")
		os.Exit(2)
	}
	if *raw && counter == "report" {
		counter = "vu"
	}
	runtime.GOMAXPROCS(*procs)
	perVU = make([]paddedCounter, *users)

	ctx, cancel := context.WithCancel(context.Background())
	var report *ultron.Report
	done := make(chan struct{})
	if *raw {
		close(done)
		for i := range *users {
			go func() {
				var a benchmarkAttacker
				for ctx.Err() == nil {
					start := time.Now()
					if counter == "vu" {
						perVU[i].n.Add(1)
					} else {
						_ = a.Fire(ctx)
					}
					_ = time.Since(start)
				}
			}()
		}
	} else {
		mix := ultron.NewMix()
		mix.Add(benchmarkAttacker{}, 1)
		plan := ultron.NewPlan("benchmark")
		plan.AddStages(ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: *users},
			Exit: ultron.ExitAfter(time.Hour),
		})
		go func() {
			defer close(done)
			var err error
			report, err = ultron.Run(ctx, plan, ultron.WithMix(mix))
			if err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(os.Stderr, "run:", err)
			}
		}()
	}

	time.Sleep(*warmup)
	// Every 10ms during the window, a goroutine measures how long it waits
	// for a CPU once woken by a timer (wakeLag) and once it yields
	// (yieldLag): how long ultron's own goroutines may wait to run.
	var wakeLag, yieldLag time.Duration
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		for end := time.Now().Add(*window); time.Now().Before(end); {
			start := time.Now()
			time.Sleep(10 * time.Millisecond)
			woke := time.Now()
			wakeLag = max(wakeLag, woke.Sub(start)-10*time.Millisecond)
			runtime.Gosched()
			yieldLag = max(yieldLag, time.Since(woke))
		}
	}()
	if *mutexProfile != "" {
		runtime.SetMutexProfileFraction(100)
	}
	if *blockProfile != "" {
		runtime.SetBlockProfileRate(int(time.Microsecond))
	}
	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			panic(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			panic(err)
		}
	}
	a, from := fired(), time.Now()
	time.Sleep(*window)
	b, to := fired(), time.Now()
	<-probed
	if *cpuProfile != "" {
		pprof.StopCPUProfile()
	}
	writeProfile("mutex", *mutexProfile)
	writeProfile("block", *blockProfile)
	goroutines := runtime.NumGoroutine()

	cancel()
	<-done
	tps := float64(b-a) / to.Sub(from).Seconds()
	var attacks uint64
	if report != nil {
		attacks = report.Total.Attacks
		if counter == "report" {
			tps = throughput(report, from, to)
		}
	}
	fmt.Printf("RESULT raw=%v counter=%s procs=%d users=%d sleep=%s tps=%.0f goroutines=%d report_attacks=%d wake_lag=%s yield_lag=%s\n",
		*raw, counter, *procs, *users, sleep, tps, goroutines, attacks, wakeLag.Round(time.Millisecond), yieldLag.Round(time.Millisecond))
}

// throughput is the Throughput of the time points of r cut between from and
// to.
func throughput(r *ultron.Report, from, to time.Time) float64 {
	var attacks uint64
	var span time.Duration
	for _, p := range r.TimeSeries {
		if p.Time.Add(-p.Interval).Before(from) || p.Time.After(to) {
			continue
		}
		span += p.Interval
		for _, a := range p.Attackers {
			attacks += a.Attacks
		}
	}
	if span == 0 {
		return 0
	}
	return float64(attacks) / span.Seconds()
}

func writeProfile(name, path string) {
	if path == "" {
		return
	}
	f, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := pprof.Lookup(name).WriteTo(f, 0); err != nil {
		panic(err)
	}
}
