package ultron

import "context"

// Attacker performs one kind of load-testing action. Each call of Fire is one
// Attack; a non-nil error makes that Attack a Failure.
type Attacker interface {
	Name() string
	Fire(ctx context.Context) error
}
