package mailer_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

func engineStateOf(t *testing.T, m mailer.Transactional) mailer.EngineState {
	t.Helper()
	state, err := m.EngineState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// hasLines says metrics holds each of want as a whole line.
func hasLines(t *testing.T, metrics string, want ...string) {
	t.Helper()
	lines := map[string]bool{}
	for _, line := range strings.Split(metrics, "\n") {
		lines[line] = true
	}
	for _, line := range want {
		if !lines[line] {
			t.Errorf("metrics lack %q:\n%s", line, metrics)
		}
	}
}

// The budget the state shows is the one that holds the bulk lane: when the
// lane has taken its share the state reads it full, and a turn takes nothing.
func TestTheEngineStateShowsTheBudgetTheBulkLaneIsHeldTo(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 30)
	clock := newTestClock()
	m := budgeted(t, db, mailer.RateBudget{PerMinute: 25, PerDay: 9000}, clock, 100)
	enqueueList(t, m)
	if state := engineStateOf(t, m); state.Bulk.Pending != 30 || state.Bulk.OldestDue == nil || state.System.OldestDue != nil ||
		state.Minute != (mailer.BudgetState{Limit: 25, BulkLimit: 17}) || state.Day != (mailer.BudgetState{Limit: 9000, BulkLimit: 6300}) {
		t.Fatalf("before the first turn: %+v", state)
	}

	enqueueSingle(t, m, "kod@example.com")
	if system, bulk := byLane(mailer.Turn(context.Background(), m)); system != 1 || bulk != 17 {
		t.Fatalf("the first turn took %d single and %d bulk rows, want 1 and 17", system, bulk)
	}
	state := engineStateOf(t, m)
	if state.Minute != (mailer.BudgetState{Used: 18, Limit: 25, BulkUsed: 17, BulkLimit: 17}) || state.Day.Used != 18 || state.Day.BulkUsed != 17 {
		t.Fatalf("after 1 single and 17 bulk rows the budget reads %+v, %+v", state.Minute, state.Day)
	}
	if state.Bulk.Pending != 13 || state.Bulk.Processing != 17 || state.System.Pending != 0 || state.System.Processing != 1 {
		t.Fatalf("lanes %+v, %+v", state.Bulk, state.System)
	}
	if _, bulk := byLane(mailer.Turn(context.Background(), m)); bulk != 0 {
		t.Fatalf("the state reads the bulk lane full and a turn took %d rows", bulk)
	}

	// Half a minute into the next one, half of what the minute took counts.
	clock.advance(90 * time.Second)
	if state := engineStateOf(t, m); state.Minute.BulkUsed != 9 || state.Minute.Used != 9 {
		t.Fatalf("90 seconds on the minute reads %+v, want 9 of both", state.Minute)
	}
}

// A mailer without a budget or a hold shows neither.
func TestTheEngineStateWithoutLimits(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 1)
	m := budgeted(t, db, mailer.RateBudget{}, newTestClock(), 3)
	if _, err := db.Conn.Exec(context.Background(),
		`INSERT INTO mail_bulk_holds (id, held_until, reason) VALUES (TRUE, now() + interval '1 hour', 'x')`); err != nil {
		t.Fatal(err)
	}
	state := engineStateOf(t, m)
	if state.Minute != (mailer.BudgetState{}) || state.Day != (mailer.BudgetState{}) || state.BulkHeldUntil != nil {
		t.Fatalf("state %+v, want no budget and, its hold off, no hold", state)
	}
}

// What the engine lives through is in its state and in this process's
// counters: a throttling reply, a sent and a refused mail, a send that pauses
// itself; and a paused send's rows are pending but none of them is due.
func TestTheEngineCountsWhatItLivesThrough(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 10)
	clock := newTestClock()
	ctx := context.Background()
	replies := []error{nil, mailer.SMTPReply("RCPT TO", 550, "5.1.1"), mailer.SMTPReply("RCPT TO", 550, "5.1.1"), mailer.SMTPReply("MAIL FROM", 421, "4.7.0")}
	m := guarded(t, db, mailer.BulkGuard{ThrottlePause: 5 * time.Minute, FailureCount: 2, FailurePercent: 50}, mailer.RateBudget{}, clock, 10,
		func(context.Context, database.MailQueue) error {
			reply := replies[0]
			replies = replies[1:]
			return reply
		})
	enqueueList(t, m)
	taken := bulkOf(mailer.Turn(ctx, m))
	for _, job := range taken[:4] {
		if err := mailer.SendRow(ctx, m, job); err != nil {
			t.Fatal(err)
		}
	}

	state := engineStateOf(t, m)
	if want := (mailer.EngineEvents{Throttles: 1, FailurePauses: 1}); state.Last24Hours != want {
		t.Errorf("the last 24 hours are %+v, want %+v", state.Last24Hours, want)
	}
	if state.PausedByFailureRate != 1 || state.PausedByOperator != 0 {
		t.Errorf("paused sends: %d by the failure rate, %d by an operator; want 1 and 0", state.PausedByFailureRate, state.PausedByOperator)
	}
	if state.BulkHeldUntil == nil || !state.BulkHeldUntil.Equal(clock.now().Add(5*time.Minute)) {
		t.Errorf("the bulk lane reads held until %v, want 5 minutes from the reply", state.BulkHeldUntil)
	}
	if state.Bulk.Pending == 0 || state.Bulk.OldestDue != nil {
		t.Errorf("a paused send's lane is %+v, want its rows pending and none due", state.Bulk)
	}
	hasLines(t, m.Prometheus(),
		`skynotify_sent_total{lane="bulk",channel="email"} 1`,
		`skynotify_sent_total{lane="system",channel="email"} 0`,
		`skynotify_send_failures_total{lane="bulk",class="permanent"} 2`,
		`skynotify_send_failures_total{lane="bulk",class="transient"} 0`,
		"skynotify_throttle_events_total 1",
		"skynotify_engine_state_read 1",
		"skynotify_bulk_held 1",
		`skynotify_tasks_paused{reason="failure_rate"} 1`,
		`skynotify_queue_oldest_pending_seconds{lane="bulk"} 0.000`,
	)

	// A day later the events are no longer the last 24 hours'.
	if _, err := db.Conn.Exec(ctx, `UPDATE mail_engine_events SET created_at = created_at - interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	if state := engineStateOf(t, m); state.Last24Hours != (mailer.EngineEvents{}) {
		t.Errorf("25 hours on the last 24 hours are %+v, want none", state.Last24Hours)
	}
}

// The events are only counted: when they cannot be written the relay's
// throttling still holds the bulk lane, a send past its failure rate still
// pauses, and mail still goes out.
func TestMailGoesOutWhenTheEnginesEventsCannotBeWritten(t *testing.T) {
	logs := captureMailerLogs(t)
	db := laneQueue(t, 10)
	clock := newTestClock()
	ctx := context.Background()
	replies := []error{nil, mailer.SMTPReply("RCPT TO", 550, "5.1.1"), mailer.SMTPReply("RCPT TO", 550, "5.1.1"), mailer.SMTPReply("MAIL FROM", 421, "4.7.0"), nil}
	m := guarded(t, db, mailer.BulkGuard{ThrottlePause: 5 * time.Minute, FailureCount: 2, FailurePercent: 50}, mailer.RateBudget{}, clock, 10,
		func(context.Context, database.MailQueue) error {
			reply := replies[0]
			replies = replies[1:]
			return reply
		})
	if _, err := db.Conn.Exec(ctx, `ALTER TABLE mail_engine_events ADD CONSTRAINT refused CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	enqueueList(t, m)
	bulk := bulkOf(mailer.Turn(ctx, m))
	for _, job := range bulk[:4] {
		if err := mailer.SendRow(ctx, m, job); err != nil {
			t.Fatal(err)
		}
	}
	state := engineStateOf(t, m)
	if state.BulkHeldUntil == nil || state.PausedByFailureRate != 1 {
		t.Errorf("held until %v, %d sends paused by the failure rate; want the lane held and 1", state.BulkHeldUntil, state.PausedByFailureRate)
	}
	if state.Last24Hours != (mailer.EngineEvents{}) {
		t.Errorf("events %+v were written: the test refuses none", state.Last24Hours)
	}
	for i, want := range []string{"sent", "failed", "failed", "pending"} {
		if got := guardRowOf(t, db, bulk[i].ID); got.Status != want {
			t.Errorf("row %d of the list is %+v, want %s", i, got, want)
		}
	}

	enqueueSingle(t, m, "kod@example.com")
	single := mailer.Turn(ctx, m)
	if len(single) != 1 {
		t.Fatalf("the next turn took %d rows, want the single mail", len(single))
	}
	if err := mailer.SendRow(ctx, m, single[0]); err != nil {
		t.Fatal(err)
	}
	if got := guardRowOf(t, db, single[0].ID); got.Status != "sent" {
		t.Errorf("the single mail is %+v, want sent", got)
	}
	lost := map[any]int{}
	for _, line := range logs.lines(t) {
		if message, _ := line["message"].(string); strings.HasPrefix(message, "Failed to record an event of the sender engine") {
			lost[line["kind"]]++
		}
	}
	if len(lost) != 2 || lost[mailer.EngineThrottle] != 1 || lost[mailer.EngineFailurePause] != 1 {
		t.Errorf("lost events logged: %v, want the throttle and the pause", lost)
	}
}

var (
	metricComment = regexp.MustCompile(`^# (HELP [a-z_]+ .+|TYPE [a-z_]+ (counter|gauge))$`)
	metricSample  = regexp.MustCompile(`^[a-z_]+(\{[a-z]+="[a-z_]*"(,[a-z]+="[a-z_]*")*\})? [0-9]+(\.[0-9]+)?$`)
	metricLabel   = regexp.MustCompile(`([a-z]+)="`)
	// personal finds an address, a UUID (a subject, a send) or an IP address.
	personal = regexp.MustCompile(`@|[0-9a-f]{8}-[0-9a-f]{4}-|\d+\.\d+\.\d+\.\d+`)
)

// Every line of the engine's series is a comment or a sample, each family has
// its HELP and TYPE before its samples, the labels are the few allowed, and
// nothing in it names a person, an address or a send.
func TestTheEngineSeriesAreWellFormedAndNameNobody(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 5)
	m := budgeted(t, db, mailer.RateBudget{PerMinute: 25, PerDay: 9000}, newTestClock(), 3)
	enqueueList(t, m)
	enqueueSingle(t, m, "kod@example.com")
	mailer.Turn(context.Background(), m)

	metrics := m.Prometheus()
	if found := personal.FindString(metrics); found != "" {
		t.Errorf("the metrics hold %q:\n%s", found, metrics)
	}
	typed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(metrics, "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			if !metricComment.MatchString(line) {
				t.Errorf("not a HELP or TYPE line: %q", line)
			}
			if fields := strings.Fields(line); fields[1] == "TYPE" {
				if typed[fields[2]] {
					t.Errorf("%s is declared twice", fields[2])
				}
				typed[fields[2]] = true
			}
			continue
		}
		if !metricSample.MatchString(line) {
			t.Errorf("not a sample: %q", line)
		}
		if name := strings.FieldsFunc(line, func(r rune) bool { return r == '{' || r == ' ' })[0]; !typed[name] {
			t.Errorf("%q comes before its TYPE", line)
		}
		for _, label := range metricLabel.FindAllStringSubmatch(line, -1) {
			switch label[1] {
			case "lane", "channel", "class", "reason", "window", "state", "during":
			default:
				t.Errorf("label %s in %q", label[1], line)
			}
		}
	}
}

// The database's gauges are read once in 15 seconds however often the metrics
// are; when it does not answer they are left out, the counters stay.
func TestTheEngineGaugesAreCachedAndLeftOutWithoutADatabase(t *testing.T) {
	captureMailerLogs(t)
	db := laneQueue(t, 5)
	m := budgeted(t, db, mailer.RateBudget{}, newTestClock(), 3)
	hasLines(t, m.Prometheus(), `skynotify_queue_pending{lane="bulk"} 0`)
	enqueueList(t, m)
	hasLines(t, m.Prometheus(), `skynotify_queue_pending{lane="bulk"} 0`)
	mailer.ForgetEngineState(m)
	hasLines(t, m.Prometheus(), `skynotify_queue_pending{lane="bulk"} 5`)

	mailer.ForgetEngineState(m)
	db.Conn.Close()
	metrics := m.Prometheus()
	hasLines(t, metrics, "skynotify_engine_state_read 0", "skynotify_throttle_events_total 0")
	if strings.Contains(metrics, "skynotify_queue_pending") {
		t.Errorf("gauges without a database:\n%s", metrics)
	}
	if _, err := m.EngineState(context.Background()); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("EngineState without a database: %v, want its error", err)
	}
}
