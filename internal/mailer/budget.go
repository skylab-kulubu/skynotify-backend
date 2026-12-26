package mailer

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// The send budget keeps every process together within the relay's limits:
// SKYNOTIFY_RATE_PER_MINUTE messages a minute and SKYNOTIFY_DAILY_RECIPIENT_BUDGET
// recipients a day (one queue row is one message to one recipient). The
// counters are rows in Postgres (mail_send_windows), which every replica
// reads and writes, so the limits hold however many processes send.
//
// Of each limit the bulk lane gets at most BulkSharePercent; the rest is the
// system lane's. A system row (a login code, a certificate) is always taken
// and only counted after it, so the budget never holds one back or drops one;
// what it takes past its share narrows what the bulk lane may take.
const (
	RatePerMinuteEnv        = "SKYNOTIFY_RATE_PER_MINUTE"
	DailyRecipientBudgetEnv = "SKYNOTIFY_DAILY_RECIPIENT_BUDGET"

	// DefaultRatePerMinute is under Exchange Online's 30 messages a minute
	// (smtp.office365.com, the production relay), with room for the lanes'
	// rounding and the windows' estimate.
	DefaultRatePerMinute = 25
	// DefaultDailyRecipientBudget is under Exchange Online's 10,000
	// recipients a day.
	DefaultDailyRecipientBudget = 9000
)

// RateBudget is the send budget. A limit of 0 is no limit; both 0 is no
// budget at all, the dispatcher taking rows as it did before the budget.
type RateBudget struct {
	PerMinute int
	PerDay    int
}

// Off says neither limit applies.
func (b RateBudget) Off() bool { return b.PerMinute <= 0 && b.PerDay <= 0 }

// RateBudgetFromEnv reads SKYNOTIFY_RATE_PER_MINUTE (unset: 25) and
// SKYNOTIFY_DAILY_RECIPIENT_BUDGET (unset: 9000), each a whole number, 0 for no
// limit. Anything else is an error that stops startup.
func RateBudgetFromEnv(getenv func(string) string) (RateBudget, error) {
	perMinute, err := limitFromEnv(getenv, RatePerMinuteEnv, DefaultRatePerMinute)
	if err != nil {
		return RateBudget{}, err
	}
	perDay, err := limitFromEnv(getenv, DailyRecipientBudgetEnv, DefaultDailyRecipientBudget)
	if err != nil {
		return RateBudget{}, err
	}
	return RateBudget{PerMinute: perMinute, PerDay: perDay}, nil
}

func limitFromEnv(getenv func(string) string, name string, unset int) (int, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return unset, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 0 {
		return 0, fmt.Errorf("%s must be a whole number, 0 for no limit, not %q", name, raw)
	}
	return limit, nil
}

// WithRateBudget sets the send budget. Without it the mailer has none.
func WithRateBudget(budget RateBudget) Option {
	return func(m *mailerImpl) { m.budget = budget }
}

// The budget's windows, as mail_send_windows.span_seconds and the queries in
// query.sql have them. The minute is counted in minutes, the day in hours.
const (
	minuteSpan = time.Minute
	hourSpan   = time.Hour
	daySpan    = 24 * time.Hour
	// keepWindows is how far back the windows are kept: well past the last
	// 24 hours the day's budget reads.
	keepWindows = 2 * daySpan
)

// windowStart is the start of the window of span at holds: windows are
// aligned to the Unix epoch.
func windowStart(at time.Time, span time.Duration) time.Time {
	seconds := int64(span / time.Second)
	unix := at.Unix()
	return time.Unix(unix-unix%seconds, 0).UTC()
}

// bulkRoom is how many bulk rows the windows leave room for at the instant
// at: the least room of the minute's and the day's.
//
// The minute is the relay's message rate: Exchange Online holds a message
// past it over to the next minutes. Its count is the sliding window estimate
// (slidingUsage), so a list does not send its share at the end of one minute
// and again at the start of the next.
//
// The day is the relay's recipient rate over a sliding 24 hours: past it the
// account sends nothing, single mail included, until the 24 hours have
// room again. So the day is not estimated: it is the sum of every hour that
// lies within the last 24 hours, the hour 24 hours ago reaches into
// included (dayFrom). That counts at most an hour more than the 24 hours
// hold, never less.
func (b RateBudget) bulkRoom(at time.Time, counted []database.MailSendWindow) int {
	room := math.MaxInt
	minute, day := b.usage(at, counted)
	if b.PerMinute > 0 {
		room = min(room, limitRoom(b.PerMinute, minute.bulk, minute.total))
	}
	if b.PerDay > 0 {
		room = min(room, limitRoom(b.PerDay, day.bulk, day.total))
	}
	return room
}

// windowUsage is what a window took: the bulk lane, and both lanes.
type windowUsage struct{ bulk, total float64 }

// usage is what the minute and the day took at the instant at, as the budget
// counts them (bulkRoom): what the bulk lane is held to and what the engine's
// state shows are the same numbers.
func (b RateBudget) usage(at time.Time, counted []database.MailSendWindow) (minute, day windowUsage) {
	current := windowStart(at, minuteSpan)
	previous := current.Add(-minuteSpan)
	from := dayFrom(at)
	var cur, prev, hours [2]int // taken by lane: [0] bulk, [1] system
	for _, row := range counted {
		switch span := time.Duration(row.SpanSeconds) * time.Second; {
		case span == minuteSpan && row.StartsAt.Equal(current):
			cur[laneIndex(row)] += row.Taken
		case span == minuteSpan && row.StartsAt.Equal(previous):
			prev[laneIndex(row)] += row.Taken
		case span == hourSpan && !row.StartsAt.Before(from):
			hours[laneIndex(row)] += row.Taken
		}
	}
	elapsed := float64(at.Sub(current)) / float64(minuteSpan)
	return slidingUsage(elapsed, cur[0], cur[1], prev[0], prev[1]),
		windowUsage{bulk: float64(hours[0]), total: float64(hours[0] + hours[1])}
}

// dayFrom is the start of the first hour the day's budget counts at at: the
// hour that holds the instant 24 hours before.
func dayFrom(at time.Time) time.Time { return windowStart(at.Add(-daySpan), hourSpan) }

func laneIndex(row database.MailSendWindow) int {
	if row.Lane > 0 {
		return 1
	}
	return 0
}

// slidingUsage is what a window took, elapsed (0 to 1) of the way through it.
// What the previous window took counts as much of it as still lies within a
// span of now (the sliding window estimate): the lanes are held to a limit
// over any span, not only within each aligned window.
func slidingUsage(elapsed float64, curBulk, curSystem, prevBulk, prevSystem int) windowUsage {
	weight := 1 - elapsed
	return windowUsage{
		bulk:  float64(prevBulk)*weight + float64(curBulk),
		total: float64(prevBulk+prevSystem)*weight + float64(curBulk+curSystem),
	}
}

// limitRoom is the room a limit leaves the bulk lane when the bulk lane took
// bulk and both lanes total: the bulk lane's share less what it took, and the
// whole limit less what both took.
func limitRoom(limit int, bulk, total float64) int {
	room := min(float64(bulkShare(limit))-bulk, float64(limit)-total)
	if room <= 0 {
		return 0
	}
	// The epsilon keeps 16.9999999 from float arithmetic a 17.
	return int(math.Floor(room + 1e-9))
}

// budgetNow is the instant the budget reads: the database's clock, which all
// processes share, or a test's.
func (m *mailerImpl) budgetNow(ctx context.Context, q *database.Queries) (time.Time, error) {
	if m.clock != nil {
		return m.clock(), nil
	}
	return q.DatabaseNow(ctx)
}

// claimBulk takes up to maxRows due bulk rows within the send budget. Under
// the budget's lock it reads the windows, takes no more rows than they leave
// room for and counts what it took, all in one transaction: another process
// takes its bulk rows only after, against this count. When another process
// holds the lock it takes nothing and does not wait. A failure takes
// nothing, a panic too: its transaction is rolled back, the lock with it, its
// rows are put off (postponeRows), and both lanes go on. A row whose address left the duyuru stream is written failed in
// the same transaction and not taken (skipUnsubscribed).
func (m *mailerImpl) claimBulk(ctx context.Context, logger *zerolog.Logger, maxRows int) (rows []database.MailQueue) {
	var claimed []uuid.UUID
	if err := m.withoutPanic(logger, duringBulkTake, func() error {
		rows = m.takeBulk(ctx, logger, maxRows, &claimed)
		return nil
	}); err != nil {
		m.postponeRows(ctx, logger, claimed)
		return nil
	}
	return rows
}

func rowIDs(rows []database.MailQueue) []uuid.UUID {
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

// nextBulk takes up to maxRows due bulk rows, the sends that wait giving one in
// turn. The turn goes on from the send that gave the last row, which this
// process keeps in memory: at the send budget a take is often a single row, and
// begun anew each time the turn would give every one of them to the same send.
// Each process goes round on its own, and begins with the newest send. The turn
// has gone on even if the take is rolled back or its rows wait for core: a send
// none of whose rows can go does not hold up the others.
func (m *mailerImpl) nextBulk(ctx context.Context, q *database.Queries, maxRows int) ([]database.MailQueue, error) {
	taken, err := q.ProcessBulkQueueItems(ctx, database.ProcessBulkQueueItemsParams{
		ClaimedBy: m.claimant,
		After:     m.lastSend(),
		MaxRows:   maxRows,
	})
	if err != nil || len(taken) == 0 {
		return nil, err
	}
	rows := make([]database.MailQueue, len(taken))
	last := taken[0]
	for i, row := range taken {
		rows[i] = row.MailQueue
		if row.Place > last.Place {
			last = row
		}
	}
	m.bulkTurn.Store(&last.SendCreatedAt)
	return rows, nil
}

// lastSend is the send that gave this process its last bulk row, by its
// created_at: the next turn goes on from it. Zero before the first.
func (m *mailerImpl) lastSend() time.Time {
	if at := m.bulkTurn.Load(); at != nil {
		return *at
	}
	return time.Time{}
}

// takeBulk is claimBulk's take; claimed is told the rows it claims.
func (m *mailerImpl) takeBulk(ctx context.Context, logger *zerolog.Logger, maxRows int, claimed *[]uuid.UUID) []database.MailQueue {
	var taken []database.MailQueue
	if m.budget.Off() {
		err := m.db.InTx(ctx, func(q *database.Queries) error {
			if m.guard.ThrottlePause > 0 {
				at, err := m.budgetNow(ctx, q)
				if err != nil {
					return err
				}
				if held, err := m.bulkLaneHeld(ctx, q, at); err != nil || held {
					return err
				}
			}
			rows, err := m.nextBulk(ctx, q, maxRows)
			if err != nil {
				return err
			}
			*claimed = rowIDs(rows)
			if rows, err = m.skipHeldTasks(ctx, q, logger, rows); err != nil {
				return err
			}
			if taken, err = m.skipUnsubscribed(ctx, q, logger, rows); err != nil {
				return err
			}
			var persons []gatedRow
			if taken, persons, err = m.gateConsents(ctx, q, logger, taken); err != nil {
				return err
			}
			if taken, err = m.gatePreferences(ctx, q, logger, taken); err != nil {
				return err
			}
			taken, err = m.oneMailAPerson(ctx, q, logger, taken, persons)
			return err
		})
		if err != nil {
			logger.Err(err).Bool("system_lane", false).Msg("Failed to process queue items")
			return nil
		}
		return taken
	}
	err := m.db.InTx(ctx, func(q *database.Queries) error {
		locked, err := q.LockSendBudget(ctx)
		if err != nil {
			return err
		}
		if !locked {
			// Another process is taking bulk rows now, or is stuck holding
			// the lock: never wait for it. This turn takes no bulk rows; the
			// next turn (a worker's wake-up, the tick) tries again.
			logger.Debug().Msg("Send budget locked by another process: the bulk lane skips this turn")
			return nil
		}
		at, err := m.budgetNow(ctx, q)
		if err != nil {
			return err
		}
		// The relay throttled the account a moment ago: no process takes
		// a bulk row until the hold runs out (bulk_guard.go).
		if held, err := m.bulkLaneHeld(ctx, q, at); err != nil || held {
			if held {
				logger.Debug().Msg("Bulk lane held after a throttling reply: its rows wait")
			}
			return err
		}
		counted, err := sendWindows(ctx, q, at)
		if err != nil {
			return err
		}
		room := min(maxRows, m.budget.bulkRoom(at, counted))
		if room <= 0 {
			logger.Debug().Int("rate_per_minute", m.budget.PerMinute).Int("daily_recipient_budget", m.budget.PerDay).
				Msg("Bulk lane at its send budget: its rows wait for room")
			return nil
		}
		rows, err := m.nextBulk(ctx, q, room)
		if err != nil || len(rows) == 0 {
			return err
		}
		*claimed = rowIDs(rows)
		// A row of a paused or cancelled send goes back, before the count.
		if rows, err = m.skipHeldTasks(ctx, q, logger, rows); err != nil || len(rows) == 0 {
			return err
		}
		// An address that left the duyuru stream since its mail was queued
		// is skipped here, before the count: it never takes the budget.
		if rows, err = m.skipUnsubscribed(ctx, q, logger, rows); err != nil || len(rows) == 0 {
			return err
		}
		// So is a mail a contact consent holds back (consent_gate.go).
		var persons []gatedRow
		if rows, persons, err = m.gateConsents(ctx, q, logger, rows); err != nil || len(rows) == 0 {
			return err
		}
		// And a duyuru mail the bulk preference check holds back
		// (preference_gate.go).
		if rows, err = m.gatePreferences(ctx, q, logger, rows); err != nil || len(rows) == 0 {
			return err
		}
		// Of a respondent's addresses one goes (one_mail_a_person.go).
		if rows, err = m.oneMailAPerson(ctx, q, logger, rows, persons); err != nil || len(rows) == 0 {
			return err
		}
		if err := countSends(ctx, q, at, PriorityBulk, len(rows)); err != nil {
			return err
		}
		taken = rows
		return nil
	})
	if err != nil {
		logger.Err(err).Bool("system_lane", false).Msg("Failed to process queue items")
		return nil
	}
	return taken
}

// countSystem counts n system rows this process took, after it has handed
// them to the workers: a system row never waits on the budget. A count that
// fails is logged; the rows go all the same.
func (m *mailerImpl) countSystem(ctx context.Context, logger *zerolog.Logger, n int) {
	if n == 0 || m.budget.Off() {
		return
	}
	at, err := m.budgetNow(ctx, m.db.Queries)
	if err == nil {
		err = countSends(ctx, m.db.Queries, at, PrioritySystem, n)
	}
	if err != nil {
		logger.Warn().Err(err).Int("count", n).
			Msg("System mail taken without counting it in the send budget: the bulk lane may take more this window")
	}
}

// sendWindows are the windows the budget reads at the instant at.
func sendWindows(ctx context.Context, q *database.Queries, at time.Time) ([]database.MailSendWindow, error) {
	return q.SendWindowCounts(ctx, database.SendWindowCountsParams{
		MinuteSince: windowStart(at, minuteSpan).Add(-minuteSpan),
		HourSince:   dayFrom(at),
	})
}

func countSends(ctx context.Context, q *database.Queries, at time.Time, lane Priority, n int) error {
	return q.CountSends(ctx, database.CountSendsParams{
		MinuteStart: windowStart(at, minuteSpan),
		HourStart:   windowStart(at, hourSpan),
		Lane:        int16(lane),
		Taken:       n,
	})
}

// pruneSendWindows drops the windows no budget reads any more.
func (m *mailerImpl) pruneSendWindows(ctx context.Context) {
	if m.budget.Off() {
		return
	}
	at, err := m.budgetNow(ctx, m.db.Queries)
	if err == nil {
		_, err = m.db.PruneSendWindows(ctx, at.Add(-keepWindows))
	}
	if err != nil {
		m.logger.Err(err).Msg("Failed to prune the send budget's old windows")
	}
}
