package mailer

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// The engine's events (mail_engine_events): what the last 24 hours' counts
// count. ResetDeadJobs writes uncertain itself too, one a row.
const (
	// EngineThrottle: the relay throttled the account and the bulk lane was
	// held.
	EngineThrottle = "throttle"
	// EngineFailurePause: a send paused itself past its failure rate.
	EngineFailurePause = "failure_pause"
	// EngineRetryRequested: someone put a send's failures back.
	EngineRetryRequested = "retry_requested"
	// EngineUncertain: a bulk row's send panicked or its answer was lost, and
	// its mail may have gone out.
	EngineUncertain = "uncertain"
	// EngineScheduleFired: a scheduled send's rows were written.
	// EngineScheduleFireFailed: one was given up, and nothing went out.
	EngineScheduleFired      = "schedule_fired"
	EngineScheduleFireFailed = "schedule_fire_failed"
)

const (
	// MaxManualRetries is how many times one failed row may be put back by
	// hand.
	MaxManualRetries = 3
	// RetryWindowDays is how long after it was queued a send's failures may
	// be put back by hand, and how far back the engine's state counts failed
	// rows.
	RetryWindowDays = 7
)

// EngineState is the sender engine as it stands, read from the database: the
// same on every replica, whichever answers. Counts and times only, never a
// person, an address, a send or a template.
type EngineState struct {
	Bulk, System LaneState
	// Minute and Day are the send budget's two windows.
	Minute, Day BudgetState
	// BulkHeldUntil is until when a throttling reply holds the bulk lane;
	// nil when it does not.
	BulkHeldUntil *time.Time
	// PausedByOperator and PausedByFailureRate are the paused sends.
	PausedByOperator, PausedByFailureRate int64
	// Uncertain and Retryable are the bulk rows of the last RetryWindowDays
	// days that need someone: the mail may have gone out, or a retry of its
	// send's failures would put the row back now.
	Uncertain, Retryable int64
	// Schedules are the scheduled sends still to go out.
	Schedules ScheduleState
	// Last24Hours are the engine's events.
	Last24Hours EngineEvents
}

// LaneState is one lane of the queue.
type LaneState struct {
	Pending, Processing int64
	// OldestDue is for how long the longest waiting row has been due; nil
	// when no pending row is due (a retry's delay and a paused send's rows
	// are not).
	OldestDue *time.Duration
}

// ScheduleState counts the scheduled sends still to go out.
type ScheduleState struct {
	// Waiting are the ones no process is firing, Firing the ones one is.
	Waiting, Firing int64
	// Due are the ones whose time has come and that have not gone out, one
	// waiting for another attempt included: none for longer than a moment
	// while a process fires them and Keycloak and core answer.
	Due int64
	// NextWeek are the ones that go out within 7 days, and Next is when the
	// first of all is due, by its next attempt after a failed one; nil when
	// there is none.
	NextWeek int64
	Next     *time.Time
}

// BudgetState is one window of the send budget: what both lanes took and what
// the bulk lane did, rounded up, as the budget itself counts them
// (RateBudget.usage), and their limits. A limit of 0 is no limit.
type BudgetState struct {
	Used, Limit, BulkUsed, BulkLimit int
}

// EngineEvents count the engine's events: throttling replies that held the
// bulk lane, sends paused past their failure rate, retries by hand, rows
// written uncertain, and scheduled sends that went out and that were given up.
type EngineEvents struct {
	Throttles, FailurePauses, RetryRequests, Uncertain int64
	SchedulesFired, ScheduleFailures                   int64
}

// EngineState reads the engine's state (Mailer.EngineState).
func (m *mailerImpl) EngineState(ctx context.Context) (EngineState, error) {
	row, err := m.db.GetMailEngineState(ctx, database.GetMailEngineStateParams{
		WindowDays: RetryWindowDays, MaxManualRetries: MaxManualRetries,
	})
	if err != nil {
		return EngineState{}, err
	}
	at, err := m.budgetNow(ctx, m.db.Queries)
	if err != nil {
		return EngineState{}, err
	}
	windows, err := sendWindows(ctx, m.db.Queries, at)
	if err != nil {
		return EngineState{}, err
	}
	state := EngineState{
		Bulk:                LaneState{Pending: row.BulkPending, Processing: row.BulkProcessing, OldestDue: dueFor(row.BulkOldestSeconds)},
		System:              LaneState{Pending: row.SystemPending, Processing: row.SystemProcessing, OldestDue: dueFor(row.SystemOldestSeconds)},
		PausedByOperator:    row.PausedOperator,
		PausedByFailureRate: row.PausedFailureRate,
		Uncertain:           row.Uncertain,
		Retryable:           row.Retryable,
		Schedules: ScheduleState{
			Waiting: row.SchedulesWaiting, Firing: row.SchedulesFiring, Due: row.SchedulesDue,
			NextWeek: row.SchedulesNextWeek, Next: row.NextScheduleAt,
		},
		Last24Hours: EngineEvents{
			Throttles: row.Throttles, FailurePauses: row.FailurePauses,
			RetryRequests: row.RetryRequests, Uncertain: row.UncertainEvents,
			SchedulesFired: row.SchedulesFired, ScheduleFailures: row.ScheduleFailures,
		},
	}
	minute, day := m.budget.usage(at, windows)
	state.Minute = budgetState(m.budget.PerMinute, minute)
	state.Day = budgetState(m.budget.PerDay, day)
	hold, err := m.db.BulkLaneHeldUntil(ctx)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return EngineState{}, err
	case m.guard.ThrottlePause > 0 && hold.HeldUntil.After(at):
		state.BulkHeldUntil = &hold.HeldUntil
	}
	return state, nil
}

// dueFor reads GetMailEngineState's seconds: -1 is no due row.
func dueFor(seconds float64) *time.Duration {
	if seconds < 0 {
		return nil
	}
	due := time.Duration(seconds * float64(time.Second))
	return &due
}

func budgetState(limit int, used windowUsage) BudgetState {
	state := BudgetState{Used: roundUp(used.total), BulkUsed: roundUp(used.bulk)}
	if limit > 0 {
		state.Limit, state.BulkLimit = limit, bulkShare(limit)
	}
	return state
}

// roundUp keeps 17.0000001 from float arithmetic a 17, as limitRoom does.
func roundUp(n float64) int { return int(math.Ceil(n - 1e-9)) }

// recordEngineEvent writes one of the engine's events. One that cannot be
// written is logged: what it counts has happened all the same.
func (m *mailerImpl) recordEngineEvent(ctx context.Context, logger *zerolog.Logger, kind string) {
	if err := m.db.RecordMailEngineEvent(ctx, kind); err != nil {
		logger.Err(err).Str("kind", kind).Msg("Failed to record an event of the sender engine: the last 24 hours' counts miss it")
	}
}
