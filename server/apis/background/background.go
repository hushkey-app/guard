// Package background holds the job queue and the work behind it, for the
// endpoints that ask for a job.
//
// A leaf, for the reason server/apis/deployer is: the generated table imports
// every endpoint package, so an endpoint importing its way back up is a cycle.
package background

import (
	"context"
	"errors"

	"github.com/hushkey-app/guard/internal/retention"
	"github.com/hushkey-app/guard/server/jobs/registries"
	"github.com/mirairoad/howl-go/core/jobs"
)

var (
	queue   jobs.AsyncEmitter
	sweeper *retention.Sweeper
)

// Use wires both in. main.go calls it once, before api.Register.
func Use(q jobs.AsyncEmitter, s *retention.Sweeper) { queue, sweeper = q, s }

// Sweeper answers what a clean-up would do. Nil where guard runs without one.
func Sweeper() *retention.Sweeper { return sweeper }

// SweepRegistry queues one registry's clean-up. It answers as soon as the job is
// in the queue; what came of it is in the registry's history.
func SweepRegistry(ctx context.Context, policyID int64) error {
	if queue == nil {
		return errors.New("this guard is running without its job queue")
	}
	_, err := registries.SweepSoon(ctx, queue, policyID)
	return err
}
