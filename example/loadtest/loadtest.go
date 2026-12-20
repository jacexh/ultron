// Package loadtest is the load test the examples run: the Mix and the Plan.
// A Controller and its Workers build the same Mix from the same code; every
// Worker of a Run must have the same Attacker names and weights.
package loadtest

import (
	"context"
	"net/http"
	"time"

	"github.com/jacexh/ultron/v3"
)

// Mix browses the home page twice as often as it searches.
func Mix(target string) *ultron.Mix {
	get := func(name, path string) ultron.Attacker {
		return ultron.NewHTTPAttacker(name,
			ultron.WithPrepareFunc(func(ctx context.Context) (*http.Request, error) {
				return http.NewRequestWithContext(ctx, http.MethodGet, target+path, nil)
			}),
			ultron.WithCheckFuncs(ultron.CheckHTTPStatusCode),
		)
	}
	mix := ultron.NewMix()
	mix.Add(get("home", "/"), 2)
	mix.Add(get("search", "/search?q=ultron"), 1)
	return mix
}

// Plan ramps up to 50 Virtual Users, holds them for a minute, then switches
// to 200 Attacks per second.
func Plan() *ultron.Plan {
	plan := ultron.NewPlan("example")
	plan.AddStages(
		ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 50, Ramp: 10 * time.Second, ThinkTime: 100 * time.Millisecond},
			Exit: ultron.ExitAfter(time.Minute),
		},
		ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 200, Ramp: 10 * time.Second},
			Exit: ultron.ExitAfter(time.Minute),
		},
	)
	plan.Threshold(ultron.ForAll().FailureRatio().AtMost(0.01))
	return plan
}
