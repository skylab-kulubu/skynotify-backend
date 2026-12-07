package accessgate

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/rs/zerolog"
)

var decisions = []Decision{Allowed, Blocked, Unavailable}

// Metrics counts the gate's decisions on /v1 and, from the compare source,
// whether core's Redis and the own record agree. Counts only, never a person.
type Metrics struct {
	mode   Mode
	source Source

	mu        sync.Mutex
	decisions map[Decision]int64
	compared  map[comparison]int64
}

// Where a comparison was made: a request on /v1, or the Erasure command's
// check of the person.
const (
	checkRequest = "request"
	checkErasure = "erasure"
)

var checks = []string{checkRequest, checkErasure}

type comparison struct {
	check           string
	redis, postgres Decision
}

// NewMetrics counts for a gate in mode, reading source. Every series starts
// at 0: an alert on it is not silent until the first refusal.
func NewMetrics(mode Mode, source Source) *Metrics {
	m := &Metrics{mode: mode, source: source, decisions: map[Decision]int64{}, compared: map[comparison]int64{}}
	for _, d := range decisions {
		m.decisions[d] = 0
		for _, c := range checks {
			for _, e := range decisions {
				m.compared[comparison{c, d, e}] = 0
			}
		}
	}
	return m
}

func (m *Metrics) decided(d Decision) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.decisions[d]++
	m.mu.Unlock()
}

func (m *Metrics) compare(check string, redis, postgres Decision) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.compared[comparison{check, redis, postgres}]++
	m.mu.Unlock()
}

// Prometheus is the gate's series (/v1/metrics): its decisions by mode,
// source and decision, and from the compare source the comparisons by what
// each side said. Nothing when the gate is off.
func (m *Metrics) Prometheus() string {
	if m == nil || m.mode == ModeOff {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	b.WriteString("# HELP skynotify_account_access_gate_total Decisions of the account access gate on /v1, by mode, source and decision.\n")
	b.WriteString("# TYPE skynotify_account_access_gate_total counter\n")
	for _, d := range decisions {
		fmt.Fprintf(&b, "skynotify_account_access_gate_total{mode=%q,source=%q,decision=%q} %d\n", string(m.mode), string(m.source), string(d), m.decisions[d])
	}
	if m.source != SourceCompare {
		return b.String()
	}
	b.WriteString("# HELP skynotify_account_access_gate_compare_total Checks of the compare source (a request on /v1, or the Erasure command's check of the person) by what core's Redis and SkyNotify's own record (account_blocks) said; redis != postgres is a difference.\n")
	b.WriteString("# TYPE skynotify_account_access_gate_compare_total counter\n")
	for _, c := range checks {
		for _, r := range decisions {
			for _, p := range decisions {
				fmt.Fprintf(&b, "skynotify_account_access_gate_compare_total{check=%q,redis=%q,postgres=%q} %d\n", c, string(r), string(p), m.compared[comparison{c, r, p}])
			}
		}
	}
	return b.String()
}

// CompareGate decides on core's Redis (primary) and reads the own record
// (shadow) for every check too: the compare source, the step before the own
// record decides alone. A difference is counted and logged, never the
// person.
type CompareGate struct {
	primary Reader
	shadow  Reader
	metrics *Metrics
	logger  zerolog.Logger
}

// NewCompareGate decides on primary (Redis) and compares shadow (the own
// record) with it.
func NewCompareGate(primary, shadow Reader, metrics *Metrics, logger zerolog.Logger) *CompareGate {
	return &CompareGate{primary: primary, shadow: shadow, metrics: metrics, logger: logger.With().Str("component", "account_access_gate").Logger()}
}

func (g *CompareGate) Check(ctx context.Context, subject string) Decision {
	return g.check(ctx, checkRequest, subject)
}

// CheckErasure is Check for the Erasure command's person (ErasureCheck),
// counted apart: core sends the command and publishes its event
// independently, so the command may find the person in Redis before the
// event has reached the own record, and the command then writes the record
// itself.
func (g *CompareGate) CheckErasure(ctx context.Context, subject string) Decision {
	return g.check(ctx, checkErasure, subject)
}

func (g *CompareGate) check(ctx context.Context, check, subject string) Decision {
	redis := g.primary.Check(ctx, subject)
	postgres := g.shadow.Check(ctx, subject)
	g.metrics.compare(check, redis, postgres)
	if redis != postgres {
		g.logger.Warn().Str("event", "account_access_sources_differ").Str("check", check).Str("redis", string(redis)).Str("postgres", string(postgres)).Send()
	}
	return redis
}

// Ready is Redis': the own record is SkyNotify's database, which /ready
// checks already.
func (g *CompareGate) Ready(ctx context.Context) error { return g.primary.Ready(ctx) }

// Gate is the reader /v1 asks (middlewares.AccountAccessGate): it counts
// every decision, and in log mode lets every caller through, after logging
// what enforce would have done.
type Gate struct {
	mode    Mode
	reader  Reader
	metrics *Metrics
	logger  zerolog.Logger
}

// NewGate is reader in mode (log or enforce; off has no gate).
func NewGate(mode Mode, reader Reader, metrics *Metrics, logger zerolog.Logger) *Gate {
	return &Gate{mode: mode, reader: reader, metrics: metrics, logger: logger.With().Str("component", "account_access_gate").Logger()}
}

func (g *Gate) Check(ctx context.Context, subject string) Decision {
	d := g.reader.Check(ctx, subject)
	g.metrics.decided(d)
	if g.mode == ModeLog && d != Allowed {
		g.logger.Warn().Str("event", "account_access_gate").Str("decision", string(d)).Str("mode", string(g.mode)).Send()
		return Allowed
	}
	return d
}

// Ready is the reader's in enforce mode; in log mode the gate refuses nobody,
// and a source that does not answer keeps no task out of service.
func (g *Gate) Ready(ctx context.Context) error {
	if g.mode == ModeLog {
		return nil
	}
	return g.reader.Ready(ctx)
}
