package push

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/google/uuid"
)

type lease struct {
	ID         uuid.UUID
	Attempts   int
	Mode       Mode
	LeaseUntil time.Time
}

type preparedDelivery struct {
	Input                 fcmInput
	UserID, DeviceID      uuid.UUID
	LastSeenAt            time.Time
	SourceKind, SourceRef string
}

// Only a confirmed unregistration needs the exact target for a conditional
// removal. The store must never persist the address in the result or log it.
type deviceTarget struct {
	UserID, DeviceID           uuid.UUID
	LastSeenAt                 time.Time
	Platform, TokenKind, Token string
}

type deliveryResult struct {
	Status, ErrorCode string
	NextAttemptAt     time.Time
	Unregistered      *deviceTarget
}

// Claim leases one due row of this mode. Prepare rechecks the lease, mode,
// current owner, permission, account block and expiry immediately before
// sending. It closes ineligible rows and returns false for a lost lease.
// Finish must atomically ignore stale attempts and check the current owner
// and address again before acting on Unregistered.
type deliveryStore interface {
	Claim(context.Context, Mode) (lease, bool, error)
	Prepare(context.Context, lease, Mode) (preparedDelivery, bool, error)
	Finish(context.Context, lease, deliveryResult) (bool, error)
}

type worker struct {
	mode   Mode
	paused bool
	store  deliveryStore
	client *fcmClient
	jitter func(time.Duration) time.Duration
}

var errDeliveryStore = errors.New("push delivery store unavailable")

// Run drains one delivery at a time. Wait between empty polls or store
// failures. Cancellation stops new claims and in-flight transport.
func (w *worker) Run(ctx context.Context) {
	if w.paused || !w.mode.Writes() {
		return
	}
	for ctx.Err() == nil {
		if applied, err := w.step(ctx); applied && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// step returns true only for a result accepted under the original lease.
func (w *worker) step(ctx context.Context) (bool, error) {
	if ctx.Err() != nil || w.paused || !w.mode.Writes() {
		return false, ctx.Err()
	}
	l, ok, err := w.store.Claim(ctx, w.mode)
	if err != nil {
		return false, errDeliveryStore
	}
	if !ok || l.Mode != w.mode || l.Attempts < 1 || l.ID == uuid.Nil || ctx.Err() != nil {
		return false, ctx.Err()
	}
	left := l.LeaseUntil.Sub(w.client.now())
	if left <= 0 {
		return false, nil
	}
	attempt, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	d, ok, err := w.store.Prepare(attempt, l, w.mode)
	if err != nil {
		return false, errDeliveryStore
	}
	if !ok || attempt.Err() != nil || !w.client.now().Before(l.LeaseUntil) {
		return false, attempt.Err()
	}

	in := d.Input
	if in.Platform == "ios" && in.Type != "event.message" {
		in.EventID = eventThread(in.Link, d.SourceKind, d.SourceRef)
	}
	outcome, floor, err := w.client.send(attempt, w.mode, in, l.LeaseUntil)
	now := w.client.now()
	if !now.Before(l.LeaseUntil) {
		return false, nil
	}
	var result deliveryResult
	switch err {
	case nil:
		result = w.result(l, d, outcome, floor, now)
	case errFCMExpired:
		result.Status = "expired"
	case errFCMInput:
		result = deliveryResult{Status: "failed", ErrorCode: "invalid_input"}
	case errFCMTooLarge:
		result = deliveryResult{Status: "failed", ErrorCode: "payload_too_large"}
	default:
		// An interrupted attempt may have reached the phone. Let the lease
		// expire instead of marking an uncertain outcome successful.
		return false, err
	}

	// A definitive reply still counts if shutdown raced the response.
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), min(3*time.Second, l.LeaseUntil.Sub(now)))
	defer stop()
	applied, err := w.store.Finish(finish, l, result)
	if err != nil {
		return false, errDeliveryStore
	}
	return applied, nil
}

func (w *worker) result(l lease, d preparedDelivery, outcome fcmOutcome, floor time.Duration, now time.Time) deliveryResult {
	switch outcome {
	case fcmSent:
		return deliveryResult{Status: "sent"}
	case fcmValidated:
		return deliveryResult{Status: "validated"}
	case fcmRetry:
		next := retryAt(now, d.Input.ExpiresAt, l.Attempts, floor, w.jitter)
		if next.IsZero() {
			return deliveryResult{Status: "expired"}
		}
		return deliveryResult{Status: "pending", ErrorCode: "fcm_retry", NextAttemptAt: next}
	case fcmUnregistered:
		r := deliveryResult{Status: "failed", ErrorCode: "unregistered"}
		if l.Mode == On {
			r.Unregistered = &deviceTarget{
				UserID: d.UserID, DeviceID: d.DeviceID, LastSeenAt: d.LastSeenAt,
				Platform: d.Input.Platform, TokenKind: d.Input.TokenKind, Token: d.Input.Target,
			}
		}
		return r
	case fcmAppleAuth:
		return deliveryResult{Status: "failed", ErrorCode: "third_party_auth_error"}
	case fcmFailed:
		return deliveryResult{Status: "failed", ErrorCode: "fcm_rejected"}
	default:
		return deliveryResult{Status: "failed", ErrorCode: "fcm_unknown"}
	}
}

// A ticket notification's source can be a ticket. Only a canonical event
// link or an explicit event source identifies an iOS notification thread.
func eventThread(link, kind, ref string) string {
	id, ok := strings.CutPrefix(link, "/events/")
	if !ok || !validMessageID(id) {
		id = ""
	}
	if kind == "event" {
		if !validMessageID(ref) || id != "" && id != ref {
			return ""
		}
		return ref
	}
	return id
}

// The first claim is attempt one. Use the mailer's 30s to 10m backoff,
// respecting longer Retry-After values. A zero time means no retry fits.
func retryAt(now, expires time.Time, attempt int, floor time.Duration, jitter func(time.Duration) time.Duration) time.Time {
	delay := 30 * time.Second << (min(max(attempt, 1), 6) - 1)
	delay = max(floor, min(delay, 10*time.Minute))
	left := expires.Sub(now)
	if delay >= left {
		return time.Time{}
	}
	if jitter == nil {
		jitter = func(limit time.Duration) time.Duration {
			return time.Millisecond + rand.N(limit/time.Millisecond)*time.Millisecond
		}
	}
	extra := jitter(delay / 4)
	if extra >= left-delay {
		return time.Time{}
	}
	return now.Add(delay + extra)
}
