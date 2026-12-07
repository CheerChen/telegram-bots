// Package suppress implements aggregation and exponential-backoff suppression
// for alert events sharing the same fingerprint.
//
// Backoff schedule: 5m → 15m → 30m → 60m → 60m … (cap 60m).
// On resolved, a recovery notification is sent immediately and state is cleared.
package suppress

import (
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/schema"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// backoffSteps defines the wait duration before the next push for each
// consecutive firing event count. After the last entry, the cap repeats.
var backoffSteps = []time.Duration{
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
	60 * time.Minute,
}

// Decision tells the caller whether to push now and what state to persist.
type Decision struct {
	Push       bool           // true = send notification now
	Event      schema.Event   // event to push
	NewState   store.AlertStateRow // state to persist after this decision
}

// Evaluate inspects an incoming event against existing state and decides
// whether a notification should be sent now.
func Evaluate(e *schema.Event, existing *store.AlertStateRow, now time.Time) Decision {
	if e.Status == schema.StatusResolved {
		// Recovery: always push if there was an active firing, then clear state.
		if existing != nil && existing.Status == schema.StatusFiring {
			return Decision{
				Push:  true,
				Event: *e,
				NewState: store.AlertStateRow{
					Fingerprint:  e.Fingerprint,
					Source:       e.Source,
					EventID:      e.EventID,
					Severity:     e.Severity,
					Status:       schema.StatusResolved,
					Message:      e.Message,
					BackoffCount: 0,
					LastPushAt:   &now,
					FirstFiredAt: existing.FirstFiredAt,
				},
			}
		}
		// Resolved without prior firing — ignore (nothing to recover from).
		return Decision{Push: false}
	}

	// Firing event.
	if existing == nil || existing.Status == schema.StatusResolved {
		// New firing — push immediately, start backoff at 0.
		firstFired := e.Timestamp
		if firstFired.IsZero() {
			firstFired = now
		}
		return Decision{
			Push:  true,
			Event: *e,
			NewState: store.AlertStateRow{
				Fingerprint:  e.Fingerprint,
				Source:       e.Source,
				EventID:      e.EventID,
				Severity:     e.Severity,
				Status:       schema.StatusFiring,
				Message:      e.Message,
				BackoffCount: 0,
				LastPushAt:   &now,
				FirstFiredAt: firstFired,
			},
		}
	}

	// Ongoing firing — check backoff.
	count := existing.BackoffCount
	wait := backoffFor(count)
	nextPush := existing.FirstFiredAt
	if existing.LastPushAt != nil {
		nextPush = *existing.LastPushAt
	}
	if now.Sub(nextPush) >= wait {
		// Enough time elapsed — push and advance backoff.
		newCount := count + 1
		return Decision{
			Push:  true,
			Event: *e,
			NewState: store.AlertStateRow{
				Fingerprint:  e.Fingerprint,
				Source:       e.Source,
				EventID:      e.EventID,
				Severity:     e.Severity,
				Status:       schema.StatusFiring,
				Message:      e.Message,
				BackoffCount: newCount,
				LastPushAt:   &now,
				FirstFiredAt: existing.FirstFiredAt,
			},
		}
	}

	// Suppressed — update message/context in state but don't push.
	return Decision{
		Push:  false,
		Event: *e,
		NewState: store.AlertStateRow{
			Fingerprint:  e.Fingerprint,
			Source:       e.Source,
			EventID:      e.EventID,
			Severity:     e.Severity,
			Status:       schema.StatusFiring,
			Message:      e.Message,
			BackoffCount: count,
			LastPushAt:   existing.LastPushAt,
			FirstFiredAt: existing.FirstFiredAt,
		},
	}
}

// backoffFor returns the wait duration for a given backoff count.
// After the last defined step, the cap (last entry) repeats indefinitely.
func backoffFor(count int) time.Duration {
	if count < 0 {
		count = 0
	}
	if count >= len(backoffSteps) {
		return backoffSteps[len(backoffSteps)-1]
	}
	return backoffSteps[count]
}
