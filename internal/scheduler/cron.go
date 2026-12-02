// Package scheduler runs user-defined cron schedules (restart / RCON command /
// backup) for servers, never waking a sleeping server.
package scheduler

import (
	"errors"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
)

// ErrInvalidCron wraps a cron parse failure.
var ErrInvalidCron = errors.New("invalid cron expression")

// ValidateCron reports whether expr is a valid standard cron expression
// (5-field "min hour dom mon dow" or a @descriptor like @daily/@hourly).
func ValidateCron(expr string) error {
	if _, err := cron.ParseStandard(expr); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCron, err)
	}
	return nil
}

// NextRun returns the next fire time strictly after `after` for expr (UTC in,
// UTC out). The caller passes UTC times.
func NextRun(expr string, after time.Time) (time.Time, error) {
	sched, err := cron.ParseStandard(expr)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %v", ErrInvalidCron, err)
	}
	return sched.Next(after.UTC()).UTC(), nil
}
