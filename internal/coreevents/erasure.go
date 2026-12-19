package coreevents

import (
	"context"
	"errors"
	"mime"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/events/outbox"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
)

const (
	requestKey           = "core.account.erasure_requested"
	TypeErasureRequested = "com.yildizskylab." + requestKey
	requestSchema        = "tag:yildizskylab.com,2026:schema:" + requestKey + ":1"

	ReplyExchange = "skynotify.events"
	ReplyTable    = "skynotify_event_outbox"
	replyKey      = "skynotify.account.erasure_completed"
)

var errDisabled = errors.New("erasure events disabled")

var replyNamespace = uuid.MustParse("b7a04eb2-f1f7-4c61-a3d9-e5dfc0de34c6")

// Decode before the consumer records or logs any envelope attributes.
// The delayed retry carries the original routing key.
func (h *Handler) decode(m events.Message) (events.Event, error) {
	e, err := events.DecodeCloudEvent(m)
	if err != nil {
		return events.Event{}, events.ErrInvalidEnvelope
	}
	if e.Type != TypeErasureRequested && m.RoutingKey != requestKey {
		return e, nil
	}
	// A disabled request must go straight to the DLQ. Waiting for
	// Handle would already have attempted the consumption INSERT.
	if h.subjects == nil {
		return events.Event{}, events.Permanent(errDisabled)
	}
	media, _, err := mime.ParseMediaType(m.ContentType)
	if err != nil || media != events.CloudEventsContentType || m.RoutingKey != requestKey || e.Type != TypeErasureRequested ||
		e.Time.IsZero() || !erasure.ValidEnvelope(m.Body) {
		return events.Event{}, events.ErrInvalidEnvelope
	}
	if _, _, ok := requestData(e); !ok {
		return events.Event{}, events.ErrInvalidEnvelope
	}
	return e, nil
}

func requestData(e events.Event) (database.AccountErasure, uuid.UUID, bool) {
	id, err := uuid.Parse(e.ID)
	if err != nil || id.String() != e.ID || id.Version() != 7 || id.Variant() != uuid.RFC4122 || e.Source != Source || e.DataSchema != requestSchema || e.Subject != "" {
		return database.AccountErasure{}, uuid.Nil, false
	}
	cmd, ok := erasure.ParseRequest(e.Data)
	return cmd, id, ok && cmd.Subject != e.ID
}

// ErasureSubjects is the HTTP command's independent check of core's
// decision, followed by a visible block with source core_event.
type ErasureSubjects interface {
	Erasing(context.Context, string) accessgate.Erasing
	BlockEvent(context.Context, string) error
}

type Claim func(context.Context, database.AccountErasure) ([]string, error)

// WithErasure enables only the requested event. A nil relay leaves replies
// in the outbox. A missing client must not erase with an empty address list.
func (h *Handler) WithErasure(subjects ErasureSubjects, claim Claim, relay *outbox.Relay) *Handler {
	h.subjects = subjects
	h.claim = claim
	h.relay = relay
	return h
}

// DefaultErasureTimeout bounds one delivery's erasure. The whole erasure is
// one transaction that reads every stored mail body for the person's name, so
// its time grows with the mail kept: a delivery cut short rolls back and
// starts again from the beginning, and a limit below what one pass takes
// ends in the dead-letter queue.
const DefaultErasureTimeout = 5 * time.Minute

// WithErasureTimeout replaces DefaultErasureTimeout.
func (h *Handler) WithErasureTimeout(d time.Duration) *Handler {
	h.timeout = d
	return h
}

func (h *Handler) erase(ctx context.Context, tx pgx.Tx, e events.Event) error {
	if h.subjects == nil {
		return events.Permanent(errDisabled)
	}
	cmd, eventID, ok := requestData(e)
	if !ok {
		return events.Permanent(errors.New("invalid erasure request"))
	}
	timeout := h.timeout
	if timeout <= 0 {
		timeout = DefaultErasureTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch h.subjects.Erasing(ctx, cmd.Subject) {
	case accessgate.ErasingYes:
	case accessgate.ErasingNo:
		return events.Permanent(errors.New("account is live"))
	default:
		return errors.New("erasure decision unavailable")
	}
	if err := h.subjects.BlockEvent(ctx, cmd.Subject); err != nil {
		return errors.New("erasure block failed")
	}
	receipt, err := database.EraseAccountTx(ctx, tx, cmd, func(ctx context.Context, c database.AccountErasure) ([]string, error) {
		if h.claim == nil {
			return nil, erasure.ErrUnavailable
		}
		return h.claim(ctx, c)
	})
	switch {
	case errors.Is(err, erasure.ErrNotLive):
		h.record(ctx, e, "not_live")
		return nil
	case errors.Is(err, erasure.ErrRejected):
		return events.Permanent(erasure.ErrRejected)
	case errors.Is(err, database.ErrAccountErasureInProgress):
		return database.ErrAccountErasureInProgress
	case err != nil:
		return errors.New("erasure temporarily unavailable")
	}

	msg, err := reply(ctx, eventID, receipt)
	if err != nil {
		return errors.New("invalid erasure receipt")
	}
	box, err := outbox.New(ReplyTable)
	if err != nil {
		return err
	}
	if _, err = box.Insert(ctx, tx, msg); err != nil {
		return errors.New("erasure reply not stored")
	}
	h.record(ctx, e, "erased")
	events.AfterCommit(ctx, h.relay.Wake)
	return nil
}

func reply(ctx context.Context, eventID uuid.UUID, r *database.AccountErasureReceipt) (outbox.Message, error) {
	counts, err := r.PublicCounts()
	if err != nil {
		return outbox.Message{}, err
	}
	id := uuid.NewSHA1(replyNamespace, []byte(r.RequestID.String()+"/"+eventID.String()))
	return outbox.NewMessage(ctx, outbox.Event{
		ID: id.String(), Source: "https://notify.yildizskylab.com", Type: "com.yildizskylab." + replyKey,
		Time: r.CompletedAt.UTC(), RoutingKey: replyKey, DataSchema: "tag:yildizskylab.com,2026:schema:" + replyKey + ":1",
		Data: struct {
			RequestID   uuid.UUID        `json:"request_id"`
			CompletedAt time.Time        `json:"completed_at"`
			Counts      map[string]int64 `json:"counts"`
		}{r.RequestID, r.CompletedAt.UTC(), counts},
	})
}

// Records adapts skykit-go's Postgres store to the HTTP command's 202.
// Consume calls fn only after its own unique INSERT succeeded. While mail
// is in flight, undo just that uncommitted claim, commit the partial work
// and only then tell the consumer to retry. A duplicate never enters fn.
type Records struct{ events.Store }

func (r Records) Consume(ctx context.Context, consumer, source, id string, fn func(pgx.Tx) error) (bool, error) {
	progress := false
	duplicate, err := r.Store.Consume(ctx, consumer, source, id, func(tx pgx.Tx) error {
		err := fn(tx)
		if err != database.ErrAccountErasureInProgress || consumer != Queue || source != Source {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM consumed_events WHERE consumer=$1 AND source=$2 AND event_id=$3`, consumer, source, id)
		if err != nil || tag.RowsAffected() != 1 {
			return errors.New("erasure retry could not release its event")
		}
		progress = true
		return nil
	})
	if err == nil && progress {
		return false, database.ErrAccountErasureInProgress
	}
	return duplicate, err
}
