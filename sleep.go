package ultron

import (
	"context"
	"time"
)

// Sleep waits d inside an Attack, for the waits of a user journey. Unlike
// time.Sleep it follows how the Run stops: when the Stage ends or the load
// goes down, Sleep runs its course and the Attack completes and counts; when
// the Run is aborted (or the Attack's ctx ends otherwise), Sleep returns at
// once with ctx's error, which matches context.Canceled when the Attack was
// cancelled.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
