package registries

import (
	"context"
	"time"

	"github.com/hushkey-app/guard/internal/changes"
	"github.com/hushkey-app/guard/internal/retention"
	"github.com/mirairoad/howl-go/core/jobs"
	"github.com/mirairoad/howl-go/core/state"
)

// Timeout is how long one registry may take: a few hundred images to read and a
// few dozen to delete, each a request to somebody else's API. The queue's
// visibility timeout has to be above it, or a slow sweep is handed out twice.
const Timeout = 10 * time.Minute

// SweepData names the policy and nothing about it. The payload is the job's
// identity on howl's queue, so asking for the same registry twice is one job —
// and a policy edited while its job waits is read as it is when the job runs.
type SweepData struct {
	PolicyID int64 `json:"policy_id"`
}

// Sweep brings one registry under its limit.
var Sweep = jobs.Define(jobs.Spec[SweepData]{
	Name:     "registry.sweep",
	Queue:    "registries",
	Attempts: 3,
	Timeout:  Timeout,
	Handler: func(c *jobs.Context[SweepData]) error {
		// Said however it went: a sweep that failed half way still removed the
		// first half. The deploys page is told too, because a deploy whose image
		// is gone is no longer something to go back to.
		defer changes.Touch("registries", "deploy")
		return state.Get[*retention.Sweeper](c.Context()).Sweep(c.Context(), c.Data.PolicyID, c.RetryCount == 0)
	},
})

// SweepSoon asks for one, from the hourly tick and from the button alike. A
// provider that is not answering is given a minute, then two, then four.
func SweepSoon(ctx context.Context, queue jobs.AsyncEmitter, policyID int64) (string, error) {
	return Sweep.EmitAsync(ctx, queue, SweepData{PolicyID: policyID},
		jobs.EmitOptions{Attempts: 3, RetryDelay: time.Minute, RetryBackoff: jobs.Exponential})
}
