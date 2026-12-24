package push

import (
	"context"
	"errors"
	"math/rand/v2"
	"reflect"
	"strings"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type lease struct {
	ID         uuid.UUID
	Attempts   int
	Mode       Mode
	LeaseUntil time.Time
}

type preparedDelivery struct {
	refusalStatus         string // set only after committing a refusal
	Input                 fcmInput
	UserID, DeviceID      uuid.UUID
	LastSeenAt            time.Time
	SourceKind, SourceRef string
	// Fresh: written less than preferenceTTL ago, so what core said in the
	// notification about the person's preference still counts.
	Fresh bool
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
// and address again before acting on Unregistered. It returns the committed
// status (a retry may have expired by then), or "" if the lease was lost.
type deliveryStore interface {
	Claim(context.Context, Mode) (lease, bool, error)
	Prepare(context.Context, lease, Mode) (preparedDelivery, bool, error)
	Finish(context.Context, lease, deliveryResult) (string, error)
	// Waiting lists at most limit people with a due delivery of the type.
	Waiting(ctx context.Context, mode Mode, kind string, limit int) ([]uuid.UUID, error)
}

// RecipientResolver reads the current account. A missing user is (nil, nil).
type RecipientResolver interface {
	GetUser(context.Context, string) (*gocloak.User, error)
}

type worker struct {
	mode             Mode
	paused           bool
	store            deliveryStore
	recipients       RecipientResolver
	preferences      PreferenceReader
	allowed          map[preferenceKey]preference
	metrics          *ResultMetrics
	logger           *zerolog.Logger
	nextAppleWarning time.Time
	nextAuthWarning  time.Time
	// Complete any slow setup before reading the current registration.
	// The returned transport must be ready for one request without refresh.
	prepareClient func(context.Context) (*fcmClient, error)
	now           func() time.Time
	jitter        func(time.Duration) time.Duration
}

var errDeliveryStore = errors.New("push delivery store unavailable")
var errDeliveryChanged = errors.New("push delivery changed")
var errRecipientRefused = errors.New("push recipient refused")
var errDirectoryUnavailable = errors.New("push directory unavailable")
var errOptedOut = errors.New("push turned off by its recipient")
var errPreferenceUnavailable = errors.New("push preference unavailable")

func (w *worker) hasResolver() bool {
	// A nil client pointer wrapped in the interface must not claim work.
	v := reflect.ValueOf(w.recipients)
	switch v.Kind() {
	case reflect.Invalid:
		return false
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return !v.IsNil()
	}
	return true
}

// No database locks span this read. The caller takes a fresh device and
// permission snapshot only after the directory confirms the exact owner.
func (w *worker) checkRecipient(ctx context.Context, id uuid.UUID) error {
	if id == uuid.Nil {
		return errRecipientRefused
	}
	lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := lookup.Err(); err != nil {
		return err
	}
	sub := id.String()
	user, err := w.recipients.GetUser(lookup, sub)
	if err != nil || lookup.Err() != nil {
		return errDirectoryUnavailable
	}
	if user == nil || user.ID == nil || *user.ID != sub || !gocloak.PBool(user.Enabled) {
		return errRecipientRefused
	}
	return nil
}

// Run drains one delivery at a time. Wait between empty polls or dependency
// failures. Cancellation stops new claims and in-flight transport.
func (w *worker) Run(ctx context.Context) {
	if w.paused || !w.mode.Writes() || !w.hasResolver() || w.preferences == nil {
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
	if w.prepareClient == nil {
		return false, errFCMClient
	}
	if !w.hasResolver() {
		return false, errDirectoryUnavailable
	}
	clock := w.now
	if clock == nil {
		clock = time.Now
	}
	l, ok, err := w.store.Claim(ctx, w.mode)
	if err != nil {
		return false, errDeliveryStore
	}
	if !ok || l.Mode != w.mode || l.Attempts < 1 || l.ID == uuid.Nil || ctx.Err() != nil {
		return false, ctx.Err()
	}
	left := l.LeaseUntil.Sub(clock())
	if left <= 0 {
		return false, nil
	}
	attempt, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	client, setupErr := w.prepareClient(attempt)
	if attempt.Err() != nil || !clock().Before(l.LeaseUntil) {
		return false, attempt.Err()
	}
	// Even a setup failure needs a current deadline and eligibility check
	// before scheduling a retry. Never surface the setup error itself.
	d, ok, err := w.prepare(attempt, l)
	if err != nil {
		return false, errDeliveryStore
	}
	if !ok || attempt.Err() != nil || !clock().Before(l.LeaseUntil) {
		return false, attempt.Err()
	}

	outcome, floor := fcmRetry, time.Duration(0)
	authUnavailable := setupErr != nil || client == nil
	if !authUnavailable {
		in := d.Input
		if in.Platform == "ios" && in.Type != "event.message" {
			in.EventID = iosThread(in.Type, in.Link, d.SourceKind, d.SourceRef)
		}
		outcome, floor, err = client.send(attempt, l.Mode, in, l.LeaseUntil, func(ctx context.Context) error {
			err := w.checkRecipient(ctx, d.UserID)
			if attempt.Err() != nil {
				return attempt.Err()
			}
			if err != nil {
				return err
			}
			if err := w.checkPreference(ctx, d, clock()); err != nil {
				return err
			}
			current, ready, err := w.prepare(ctx, l)
			if err != nil {
				return errDeliveryStore
			}
			if !ready || !d.matches(current) {
				return errDeliveryChanged
			}
			return nil
		})
	}
	now := clock()
	if err == errDeliveryChanged || !now.Before(l.LeaseUntil) {
		return false, nil
	}
	var unavailable error
	var result deliveryResult
	switch err {
	case nil:
		result = w.result(l, d, outcome, floor, now)
		if authUnavailable && result.Status == "pending" {
			result.ErrorCode = "fcm_auth_unavailable"
		}
	case errRecipientRefused:
		result = deliveryResult{Status: "failed", ErrorCode: "refused"}
	case errOptedOut:
		result = deliveryResult{Status: "failed", ErrorCode: "opted_out"}
	case errDirectoryUnavailable, errPreferenceUnavailable:
		unavailable = err
		result = w.result(l, d, fcmRetry, 0, now)
		if result.Status == "pending" {
			result.ErrorCode = "directory_unavailable"
			if err == errPreferenceUnavailable {
				result.ErrorCode = "preference_unavailable"
			}
		}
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
	status, err := w.store.Finish(finish, l, result)
	if err != nil {
		return false, errDeliveryStore
	}
	if status != "" {
		w.metrics.record(status, result.ErrorCode)
		if status == "failed" && result.ErrorCode == "third_party_auth_error" {
			w.warn(&w.nextAppleWarning, clock(), "push_apple_auth_error",
				"FCM rejected iOS authorization. Check the APNs configuration.")
		}
		if authUnavailable {
			// Retried or expired, either way FCM was never asked.
			w.metrics.recordFCMAuth()
			w.warn(&w.nextAuthWarning, clock(), "push_fcm_auth_unavailable",
				"Could not prepare FCM authorization. Check the service account and its token exchange.")
		}
	}
	if unavailable != nil {
		// Back off even if the next queued delivery is for another user.
		return status != "", unavailable
	}
	return status != "", nil
}

// Run serializes deliveries. Suppress repeated warnings of one kind per
// worker for five minutes without suppressing any counter. The text is fixed:
// never a person, address, message or provider response.
func (w *worker) warn(next *time.Time, now time.Time, event, message string) {
	if now.Before(*next) {
		return
	}
	*next = now.Add(5 * time.Minute)
	logger := w.logger
	if logger == nil {
		logger = &log.Logger
	}
	logger.Warn().Str("event", event).Msg(message)
}

func (w *worker) prepare(ctx context.Context, l lease) (preparedDelivery, bool, error) {
	d, ok, err := w.store.Prepare(ctx, l, w.mode)
	if err == nil && !ok && d.refusalStatus != "" {
		w.metrics.record(d.refusalStatus, "refused")
	}
	return d, ok, err
}

// Prepare checks eligibility on every read. The destination and content
// must still be those of the encoded request. Changes to the inbox count
// or the delivery's age alone do not invalidate it.
func (d preparedDelivery) matches(current preparedDelivery) bool {
	d.Input.Unseen, current.Input.Unseen = nil, nil
	d.Fresh, current.Fresh = false, false
	return d == current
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

// iosThread groups a notification about an event by the event. One that
// names no event at all, neither by an /events/ link nor by an event source,
// is grouped by its type's channel: a fixed name that carries nothing of the
// person. A malformed or conflicting event stays empty and is refused.
func iosThread(typ, link, kind, ref string) string {
	if !strings.HasPrefix(link, "/events/") && kind != "event" {
		return eventChannel(typ)
	}
	return eventThread(link, kind, ref)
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
