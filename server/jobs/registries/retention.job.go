// Package registries holds the jobs that look after container registries.
//
// Two of them, in the shape howl's queue wants: a tick that is cheap and emits,
// and a job per registry that does the work, with its own retries. What a sweep
// decides and does is internal/retention, which knows nothing about queues.
package registries

import (
	"github.com/hushkey-app/guard/internal/retention"
	"github.com/mirairoad/howl-go/core/jobs"
	"github.com/mirairoad/howl-go/core/state"
)

// Retention is the hourly look: one sweep for each registry whose clean-up is on.
//
// Hourly because a registry fills by a push at a time, and because the look is
// one request while there is room. Not on the hour, which is when everybody
// else's cron asks the same provider something.
var Retention = jobs.Define(jobs.Spec[jobs.None]{
	Name:   "registry.retention",
	Queue:  "registries",
	Repeat: jobs.Cron("17 * * * *"),
	Handler: func(c *jobs.Context[jobs.None]) error {
		due, err := state.Get[*retention.Sweeper](c.Context()).Due()
		if err != nil {
			return err
		}
		for _, id := range due {
			if _, err := SweepSoon(c.Context(), c, id); err != nil {
				return err
			}
		}
		return nil
	},
})
