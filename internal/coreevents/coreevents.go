// Package coreevents is what SkyNotify does with core's events (ADR-0071's
// 2026-12-04 addenda; core docs/core-events.md; README "Olaylar"):
// the consumer of skynotify.core, which ops binds to core.events'
// core.account.* (skykit-go's events package: CloudEvents in both AMQP
// modes, the event recorded in consumed_events in the handler's
// transaction, in-process and delayed retries through skynotify.retry, the
// DLQ).
//
// core.account.erasure_started blocks its person on SkyNotify's /v1
// (accessgate.BlockErasure, in the transaction that records the event as
// consumed). Any other type under core.account (core.account.disabled and
// core.account.enabled once core publishes them) is acked and counted as
// unknown_type until SkyNotify acts on it; the binding does not change.
package coreevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
)

const (
	// Queue is SkyNotify's queue of core's events; ops declares it, with its
	// DLQ and wait queues, and binds it to Bindings.
	Queue = "skynotify.core"
	// RetryExchange is SkyNotify's retry exchange (direct): a delivery's
	// copy goes to its wait queue (skynotify.core.retry.10s …) through it,
	// and comes back to Queue through it. SkyNotify's RabbitMQ user writes
	// to it alone.
	RetryExchange = "skynotify.retry"
	// Source is the CloudEvents source of core's events (core's fixed,
	// absolute URI; ADR-0071's catalogue addendum of 2026-12-04).
	Source = "https://api.yildizskylab.com"
	// SchemaVersion is the data's schema version SkyNotify reads.
	SchemaVersion = 1
)

// Bindings are the routing keys of core.events ops binds Queue to.
var Bindings = []string{"core.account.*"}

// TypeErasureStarted is core starting to erase an account: irreversible,
// the person's last event.
const TypeErasureStarted = "com.yildizskylab.core.account.erasure_started"

// Types are the CloudEvents types SkyNotify acts on.
var Types = map[string]bool{
	TypeErasureStarted: true,
}

// results are what an event of a known type can come to.
var results = []string{"blocked"}

// data is the events' data, schema version 1: the person and the version of
// the change (not read: an erasure is not undone, order does not matter).
type data struct {
	Sub string `json:"sub"`
}

// Blocker records that a person's account is being erased
// (accessgate.BlockErasure in the event's transaction by default).
type Blocker func(ctx context.Context, tx pgx.Tx, sub string, now time.Time) error

func blockInTx(ctx context.Context, tx pgx.Tx, sub string, now time.Time) error {
	return accessgate.BlockErasure(ctx, tx, sub, accessgate.SourceCoreEvent, now)
}

// Handler acts on core's events and counts them for /v1/metrics. Counts
// only, never a person.
type Handler struct {
	block Blocker
	now   func() time.Time
	log   *slog.Logger

	mu     sync.Mutex
	events map[string]int64
}

// NewHandler blocks the people of core's erasure events. Its line goes to
// logger in the event's context (the consumer's span: trace_id, span_id);
// nil writes none.
func NewHandler(now func() time.Time, logger *slog.Logger) *Handler {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	h := &Handler{block: blockInTx, now: now, log: logger, events: map[string]int64{}}
	// Every known type's series is there from the start, at 0.
	for t := range Types {
		for _, result := range results {
			h.events[t+"\x00"+result] = 0
		}
	}
	return h
}

// WithBlocker records blocks with block instead (tests).
func (h *Handler) WithBlocker(block Blocker) *Handler {
	h.block = block
	return h
}

// Subscription is skynotify.core with h.
func (h *Handler) Subscription() events.Subscription {
	return events.Subscription{Queue: Queue, Handle: h.Handle}
}

// Handle acts on e in tx, the transaction that records the event as
// consumed: the block and the record commit together, or neither
// (ADR-0071 karar 6).
//
//   - Not core's (another source), an unknown schema version, data without a
//     person: to the DLQ.
//   - A type SkyNotify does not act on: unrelated (acked, not recorded).
//   - core.account.erasure_started: the person is blocked on /v1, whoever
//     they are and whatever the gate's mode.
//   - The database not answering: transient (tried again, then the delayed
//     retries, then the DLQ); nothing changed.
func (h *Handler) Handle(ctx context.Context, tx pgx.Tx, e events.Event) error {
	if e.Source != Source {
		return events.Permanent(fmt.Errorf("source %q is not core's", e.Source))
	}
	if e.DataSchema != "" {
		if v, ok := e.SchemaVersion(); !ok || v != SchemaVersion {
			return events.Permanent(fmt.Errorf("dataschema %q is not version %d", e.DataSchema, SchemaVersion))
		}
	}
	if !Types[e.Type] {
		h.count(e.Type, "unknown_type")
		return events.ErrUnrelated
	}
	var d data
	if err := json.Unmarshal(e.Data, &d); err != nil {
		return events.Permanent(errors.New("data is not the account event's"))
	}
	sub, err := uuid.Parse(d.Sub)
	if err != nil || sub == uuid.Nil || sub.String() != d.Sub {
		return events.Permanent(errors.New("data has no person (sub)"))
	}
	if err := h.block(ctx, tx, d.Sub, h.now()); err != nil {
		return fmt.Errorf("blocking the event's person: %w", err)
	}
	// Counted and told once the transaction commits: an attempt that rolls
	// back is tried again and counts then.
	events.AfterCommit(ctx, func() {
		h.count(e.Type, "blocked")
		h.log.InfoContext(ctx, "core_account_event", "type", e.Type, "id", e.ID, "result", "blocked")
	})
	return nil
}

// count counts an event of eventType, its CloudEvents type as core sent it
// (only core publishes on core.events, and the source is checked first).
func (h *Handler) count(eventType, result string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events[eventType+"\x00"+result]++
}

// Prometheus is the events SkyNotify acted on, by CloudEvents type and
// result (blocked, unknown_type). Every known type's series starts at 0.
func (h *Handler) Prometheus() string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var b strings.Builder
	b.WriteString("# HELP skynotify_core_events_total core's events SkyNotify handled, by type and result.\n# TYPE skynotify_core_events_total counter\n")
	keys := make([]string, 0, len(h.events))
	for k := range h.events {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		t, result, _ := strings.Cut(k, "\x00")
		fmt.Fprintf(&b, "skynotify_core_events_total{type=%q,result=%q} %d\n", t, result, h.events[k])
	}
	return b.String()
}
