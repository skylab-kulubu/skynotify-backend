package mailer

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// engineStateTTL is how long /v1/metrics answers with the same reading
	// of the database, a failed one too: however often it is read, the
	// engine's state costs its queries once in that time.
	engineStateTTL = 15 * time.Second
	// engineStateTimeout bounds that reading, so that a database that does
	// not answer leaves the rest of /v1/metrics served.
	engineStateTimeout = 2 * time.Second
)

// engineMetrics are what this process counted since it started, and its last
// reading of the engine's state. The labels are the lane, the channel and the
// failure class: never a person, an address, a send or a template.
type engineMetrics struct {
	mu        sync.Mutex
	sentMails map[laneLabel]int64
	failures  map[laneLabel]int64
	throttles int64
	// scheduleFailures counts the scheduled sends this process gave up.
	scheduleFailures int64
	// panics counts what panicked and was held to its own work (panics.go), by
	// panicsDuring.
	panics map[string]int64

	// reading lets one read of the state run at a time.
	reading sync.Mutex
	state   EngineState
	stateOK bool
	readAt  time.Time
}

// laneLabel is a counter's labels: the lane, and the channel or the failure
// class.
type laneLabel struct{ lane, other string }

// sentFailureClasses are the classes a send can fail with once taken; the
// others are written without one.
var sentFailureClasses = []string{FailureTransient, FailurePermanent, FailureUncertain}

func laneName(priority Priority) string {
	if priority > PriorityBulk {
		return "system"
	}
	return "bulk"
}

func (e *engineMetrics) sent(lane Priority, channel string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sentMails == nil {
		e.sentMails = map[laneLabel]int64{}
	}
	e.sentMails[laneLabel{laneName(lane), channel}]++
}

func (e *engineMetrics) failed(lane Priority, class string, n int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.failures == nil {
		e.failures = map[laneLabel]int64{}
	}
	e.failures[laneLabel{laneName(lane), class}] += n
}

func (e *engineMetrics) throttled() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.throttles++
}

func (e *engineMetrics) scheduleFailed() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.scheduleFailures++
}

func (e *engineMetrics) panicked(during string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.panics == nil {
		e.panics = map[string]int64{}
	}
	e.panics[during]++
}

// cachedState is read's answer, at most engineStateTTL old; false when the
// last reading failed.
func (e *engineMetrics) cachedState(read func(context.Context) (EngineState, error), failed func(error)) (EngineState, bool) {
	e.reading.Lock()
	defer e.reading.Unlock()
	if !e.readAt.IsZero() && time.Since(e.readAt) < engineStateTTL {
		return e.state, e.stateOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineStateTimeout)
	defer cancel()
	state, err := read(ctx)
	if err != nil {
		failed(err)
	}
	e.state, e.stateOK, e.readAt = state, err == nil, time.Now()
	return e.state, e.stateOK
}

// Prometheus is the engine's series on /v1/metrics: what this process sent,
// failed to send and was throttled for since it started, and the engine's
// state from the database (EngineState), the same on every replica: sum the
// counters over the replicas, never the gauges. When the database does not
// answer the gauges are left out and skynotify_engine_state_read is 0.
func (m *mailerImpl) Prometheus() string {
	var b strings.Builder
	family := func(name, kind, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	channels := make([]string, 0, len(m.channels))
	for channel := range m.channels {
		channels = append(channels, channel)
	}
	sort.Strings(channels)
	lanes := []string{laneName(PriorityBulk), laneName(PrioritySystem)}

	m.metrics.mu.Lock()
	family("skynotify_sent_total", "counter", "Mails this process handed over, by queue lane and channel.")
	for _, lane := range lanes {
		for _, channel := range channels {
			fmt.Fprintf(&b, "skynotify_sent_total{lane=%q,channel=%q} %d\n", lane, channel, m.metrics.sentMails[laneLabel{lane, channel}])
		}
	}
	family("skynotify_send_failures_total", "counter", "Taken queue rows this process wrote failed, by queue lane and failure class.")
	for _, lane := range lanes {
		for _, class := range sentFailureClasses {
			fmt.Fprintf(&b, "skynotify_send_failures_total{lane=%q,class=%q} %d\n", lane, class, m.metrics.failures[laneLabel{lane, class}])
		}
	}
	family("skynotify_throttle_events_total", "counter", "Throttling replies of the relay on which this process held the bulk lane.")
	fmt.Fprintf(&b, "skynotify_throttle_events_total %d\n", m.metrics.throttles)
	family("skynotify_schedule_fire_failures_total", "counter", "Scheduled sends this process gave up: they did not go out.")
	fmt.Fprintf(&b, "skynotify_schedule_fire_failures_total %d\n", m.metrics.scheduleFailures)
	family("skynotify_panics_total", "counter", "Panics of this process's mail engine, by what it was doing: any is a bug, and its stack is in the log.")
	for _, during := range panicsDuring {
		fmt.Fprintf(&b, "skynotify_panics_total{during=%q} %d\n", during, m.metrics.panics[during])
	}
	m.metrics.mu.Unlock()

	state, ok := m.metrics.cachedState(m.EngineState, func(err error) {
		m.logger.Err(err).Msg("Failed to read the sender engine's state for /v1/metrics")
	})
	family("skynotify_engine_state_read", "gauge", "Whether the database answered the last reading of the engine's state (1), or its gauges are left out (0).")
	fmt.Fprintf(&b, "skynotify_engine_state_read %d\n", boolGauge(ok))
	if !ok {
		return b.String()
	}

	states := []LaneState{state.Bulk, state.System}
	family("skynotify_queue_pending", "gauge", "Queue rows still to be taken, by queue lane; a paused send's too.")
	for i, lane := range states {
		fmt.Fprintf(&b, "skynotify_queue_pending{lane=%q} %d\n", lanes[i], lane.Pending)
	}
	family("skynotify_queue_oldest_pending_seconds", "gauge", "For how long the longest waiting due row has been due, by queue lane; 0 when none is.")
	for i, lane := range states {
		var due time.Duration
		if lane.OldestDue != nil {
			due = *lane.OldestDue
		}
		fmt.Fprintf(&b, "skynotify_queue_oldest_pending_seconds{lane=%q} %.3f\n", lanes[i], due.Seconds())
	}
	family("skynotify_queue_processing", "gauge", "Queue rows a process holds now, by queue lane.")
	for i, lane := range states {
		fmt.Fprintf(&b, "skynotify_queue_processing{lane=%q} %d\n", lanes[i], lane.Processing)
	}

	windows := []struct {
		name   string
		budget BudgetState
	}{{"minute", state.Minute}, {"day", state.Day}}
	for _, series := range []struct {
		name, help string
		value      func(BudgetState) int
	}{
		{"skynotify_budget_used", "What both lanes took of the send budget's window.", func(s BudgetState) int { return s.Used }},
		{"skynotify_budget_limit", "The send budget's limit of the window; 0 is no limit.", func(s BudgetState) int { return s.Limit }},
		{"skynotify_bulk_budget_used", "What the bulk lane took of the send budget's window.", func(s BudgetState) int { return s.BulkUsed }},
		{"skynotify_bulk_budget_limit", "The bulk lane's share of the send budget's window; 0 is no limit.", func(s BudgetState) int { return s.BulkLimit }},
	} {
		family(series.name, "gauge", series.help)
		for _, window := range windows {
			fmt.Fprintf(&b, "%s{window=%q} %d\n", series.name, window.name, series.value(window.budget))
		}
	}

	var heldUntil int64
	if state.BulkHeldUntil != nil {
		heldUntil = state.BulkHeldUntil.Unix()
	}
	family("skynotify_bulk_held", "gauge", "Whether a throttling reply holds the bulk lane (1).")
	fmt.Fprintf(&b, "skynotify_bulk_held %d\n", boolGauge(state.BulkHeldUntil != nil))
	family("skynotify_bulk_held_until_seconds", "gauge", "Until when the bulk lane is held, as a Unix time; 0 when it is not.")
	fmt.Fprintf(&b, "skynotify_bulk_held_until_seconds %d\n", heldUntil)
	family("skynotify_tasks_paused", "gauge", "Paused sends, by why.")
	fmt.Fprintf(&b, "skynotify_tasks_paused{reason=\"failure_rate\"} %d\n", state.PausedByFailureRate)
	fmt.Fprintf(&b, "skynotify_tasks_paused{reason=\"operator\"} %d\n", state.PausedByOperator)
	family("skynotify_uncertain_rows", "gauge", "Bulk rows of the last 7 days whose mail may have gone out.")
	fmt.Fprintf(&b, "skynotify_uncertain_rows %d\n", state.Uncertain)
	family("skynotify_retryable_rows", "gauge", "Failed bulk rows of the last 7 days a retry by hand would put back now.")
	fmt.Fprintf(&b, "skynotify_retryable_rows %d\n", state.Retryable)
	family("skynotify_schedules", "gauge", "Scheduled sends still to go out: scheduled, or being fired.")
	fmt.Fprintf(&b, "skynotify_schedules{state=\"firing\"} %d\n", state.Schedules.Firing)
	fmt.Fprintf(&b, "skynotify_schedules{state=\"scheduled\"} %d\n", state.Schedules.Waiting)
	family("skynotify_schedules_due", "gauge", "Scheduled sends whose time has come and that have not gone out, one waiting for another attempt included: more than none for longer than a few minutes says no process fires them, or Keycloak or core does not answer.")
	fmt.Fprintf(&b, "skynotify_schedules_due %d\n", state.Schedules.Due)
	return b.String()
}

func boolGauge(on bool) int {
	if on {
		return 1
	}
	return 0
}
