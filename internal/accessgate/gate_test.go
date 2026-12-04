package accessgate_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
)

const person = "5f7c2a8e-0000-4000-8000-000000000001"

// fixedReader answers one decision for everyone.
type fixedReader struct {
	decision accessgate.Decision
	ready    error
	checked  int
}

func (r *fixedReader) Check(context.Context, string) accessgate.Decision {
	r.checked++
	return r.decision
}

func (r *fixedReader) Ready(context.Context) error { return r.ready }

// The source, the mode and their defaults: off and redis, as before the own
// record; postgres needs no Redis, the other two do (in log and enforce).
func TestModeAndSource(t *testing.T) {
	t.Parallel()
	redis := map[string]string{
		"ACCOUNT_ACCESS_REDIS_ADDR":              "access-gate.internal:6379",
		"ACCOUNT_ACCESS_REDIS_USERNAME":          "skynotify-reader",
		"ACCOUNT_ACCESS_REDIS_PASSWORD":          "secret",
		"ACCOUNT_ACCESS_REDIS_DB":                "0",
		"ACCOUNT_ACCESS_REDIS_TLS":               "true",
		"ACCOUNT_ACCESS_REDIS_TLS_SERVER_NAME":   "access-gate.internal",
		"ACCOUNT_ACCESS_REDIS_TLS_CERT_FILE":     "/run/secrets/skynotify-reader.crt",
		"ACCOUNT_ACCESS_REDIS_TLS_KEY_FILE":      "/run/secrets/skynotify-reader.key",
		"ACCOUNT_ACCESS_REDIS_CA_CERT_FILE":      "/run/secrets/ca.crt",
		"ACCOUNT_ACCESS_REDIS_OPERATION_TIMEOUT": "200ms",
	}
	for name, tc := range map[string]struct {
		mode, source string
		withRedis    bool
		want         accessgate.Config
		fails        bool
	}{
		"defaults":                    {want: accessgate.Config{Mode: accessgate.ModeOff, Source: accessgate.SourceRedis}},
		"off reads no Redis":          {mode: "off", source: "compare", want: accessgate.Config{Mode: accessgate.ModeOff, Source: accessgate.SourceCompare}},
		"postgres needs no Redis":     {mode: "enforce", source: "postgres", want: accessgate.Config{Mode: accessgate.ModeEnforce, Source: accessgate.SourcePostgres}},
		"log on postgres":             {mode: "log", source: "postgres", want: accessgate.Config{Mode: accessgate.ModeLog, Source: accessgate.SourcePostgres}},
		"compare needs Redis":         {mode: "enforce", source: "compare", fails: true},
		"log on redis needs Redis":    {mode: "log", fails: true},
		"compare with Redis":          {mode: "enforce", source: "compare", withRedis: true},
		"an unknown source":           {mode: "enforce", source: "both", fails: true},
		"an unknown source when off":  {source: "both", fails: true},
		"an unknown mode on postgres": {mode: "observe", source: "postgres", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"ACCOUNT_ACCESS_GATE_MODE": tc.mode, "ACCOUNT_ACCESS_GATE_SOURCE": tc.source}
			if tc.withRedis {
				for k, v := range redis {
					env[k] = v
				}
			}
			config, err := accessgate.ConfigFromEnv(func(k string) string { return env[k] }, accessgate.Issuer)
			if tc.fails {
				if err == nil {
					t.Fatalf("accepted: %+v", config)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.withRedis {
				if !config.NeedsRedis() || config.Address == "" || config.Source != accessgate.SourceCompare {
					t.Fatalf("config = %+v", config)
				}
				return
			}
			if config != tc.want || config.NeedsRedis() {
				t.Fatalf("config = %+v, want %+v", config, tc.want)
			}
		})
	}
}

// The compare source decides on Redis whatever the own record says, counts
// every check by what each side said, and logs a difference without the
// person.
func TestCompareGateDecidesOnRedisAndCountsDifferences(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	metrics := accessgate.NewMetrics(accessgate.ModeEnforce, accessgate.SourceCompare)
	redis, postgres := &fixedReader{decision: accessgate.Blocked}, &fixedReader{decision: accessgate.Allowed}
	gate := accessgate.NewCompareGate(redis, postgres, metrics, zerolog.New(&logs))
	if d := gate.Check(context.Background(), person); d != accessgate.Blocked {
		t.Fatalf("decision %s, want Redis' blocked", d)
	}
	postgres.decision = accessgate.Blocked
	gate.Check(context.Background(), person)
	redis.decision, postgres.decision = accessgate.Allowed, accessgate.Unavailable
	if d := gate.Check(context.Background(), person); d != accessgate.Allowed {
		t.Fatalf("decision %s, want Redis' allowed with the record down", d)
	}
	// The Erasure command's check of the person is counted apart.
	check := accessgate.NewErasureCheck(gate, &fakeDB{}, nil)
	if e := check.Erasing(context.Background(), person); e != accessgate.ErasingNo {
		t.Fatalf("erasure check %d, want Redis' no", e)
	}
	text := metrics.Prometheus()
	for _, want := range []string{
		`skynotify_account_access_gate_compare_total{check="request",redis="blocked",postgres="allowed"} 1`,
		`skynotify_account_access_gate_compare_total{check="request",redis="blocked",postgres="blocked"} 1`,
		`skynotify_account_access_gate_compare_total{check="request",redis="allowed",postgres="unavailable"} 1`,
		`skynotify_account_access_gate_compare_total{check="request",redis="allowed",postgres="allowed"} 0`,
		`skynotify_account_access_gate_compare_total{check="erasure",redis="allowed",postgres="unavailable"} 1`,
		`skynotify_account_access_gate_compare_total{check="erasure",redis="blocked",postgres="allowed"} 0`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
	if n := strings.Count(logs.String(), "account_access_sources_differ"); n != 3 || strings.Contains(logs.String(), person) {
		t.Fatalf("%d difference lines, want 3, none naming the person:\n%s", n, logs.String())
	}
	redis.ready = errors.New("down")
	if gate.Ready(context.Background()) == nil {
		t.Fatal("ready with Redis down")
	}
}

// Enforce passes the source's decision on; log lets everyone through and
// logs what enforce would have done; both count. Off has no metrics.
func TestGateModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []accessgate.Mode{accessgate.ModeEnforce, accessgate.ModeLog} {
		var logs bytes.Buffer
		metrics := accessgate.NewMetrics(mode, accessgate.SourcePostgres)
		source := &fixedReader{decision: accessgate.Blocked, ready: errors.New("down")}
		gate := accessgate.NewGate(mode, source, metrics, zerolog.New(&logs))
		want := accessgate.Blocked
		if mode == accessgate.ModeLog {
			want = accessgate.Allowed
		}
		if d := gate.Check(context.Background(), person); d != want {
			t.Fatalf("%s: decision %s, want %s", mode, d, want)
		}
		source.decision = accessgate.Unavailable
		gate.Check(context.Background(), person)
		if (gate.Ready(context.Background()) == nil) != (mode == accessgate.ModeLog) {
			t.Fatalf("%s: ready with the source down: %v", mode, gate.Ready(context.Background()))
		}
		text := metrics.Prometheus()
		for _, d := range []string{"blocked", "unavailable"} {
			want := `skynotify_account_access_gate_total{mode="` + string(mode) + `",source="postgres",decision="` + d + `"} 1`
			if !strings.Contains(text, want+"\n") {
				t.Errorf("metrics lack %s:\n%s", want, text)
			}
		}
		if strings.Contains(text, "compare_total") {
			t.Errorf("compare series without the compare source:\n%s", text)
		}
		if mode == accessgate.ModeLog && (strings.Count(logs.String(), `"mode":"log"`) != 2 || strings.Contains(logs.String(), person)) {
			t.Errorf("log mode lines:\n%s", logs.String())
		}
	}
	if text := accessgate.NewMetrics(accessgate.ModeOff, accessgate.SourceRedis).Prometheus(); text != "" {
		t.Fatalf("off has metrics:\n%s", text)
	}
}

// fakeMembers is core's member read.
type fakeMembers struct {
	member accessgate.Member
	err    error
	asked  int
}

func (f *fakeMembers) Member(context.Context, string) (accessgate.Member, error) {
	f.asked++
	return f.member, f.err
}

// Whether core is erasing a person, for the Erasure command: Redis' marker
// decides while the gate reads it; otherwise the own record, then core.
func TestErasureCheck(t *testing.T) {
	t.Parallel()
	down := errors.New("core answered 503")
	for name, tc := range map[string]struct {
		marker   *fixedReader
		recorded bool
		readErr  bool
		members  *fakeMembers
		want     accessgate.Erasing
		asked    int
	}{
		"marker there":               {marker: &fixedReader{decision: accessgate.Blocked}, members: &fakeMembers{}, want: accessgate.ErasingYes},
		"no marker":                  {marker: &fixedReader{decision: accessgate.Allowed}, recorded: true, members: &fakeMembers{member: accessgate.Member{Erasing: true, Found: true}}, want: accessgate.ErasingNo},
		"marker unreadable":          {marker: &fixedReader{decision: accessgate.Unavailable}, members: &fakeMembers{}, want: accessgate.ErasingUnknown},
		"recorded":                   {recorded: true, members: &fakeMembers{}, want: accessgate.ErasingYes},
		"not recorded, core erasing": {members: &fakeMembers{member: accessgate.Member{Found: true, Erasing: true}}, want: accessgate.ErasingYes, asked: 1},
		"not recorded, core forgot":  {members: &fakeMembers{member: accessgate.Member{}}, want: accessgate.ErasingYes, asked: 1},
		"not recorded, live":         {members: &fakeMembers{member: accessgate.Member{Found: true}}, want: accessgate.ErasingNo, asked: 1},
		"not recorded, core down":    {members: &fakeMembers{err: down}, want: accessgate.ErasingUnknown, asked: 1},
		"record down, core erasing":  {readErr: true, members: &fakeMembers{member: accessgate.Member{Found: true, Erasing: true}}, want: accessgate.ErasingYes, asked: 1},
		"not recorded, no core":      {want: accessgate.ErasingUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			var marker accessgate.Reader
			if tc.marker != nil {
				marker = tc.marker
			}
			var members accessgate.Members
			if tc.members != nil {
				members = tc.members
			}
			check := accessgate.NewErasureCheck(marker, &fakeDB{recorded: tc.recorded, readErr: tc.readErr}, members)
			if got := check.Erasing(context.Background(), person); got != tc.want {
				t.Fatalf("Erasing = %d, want %d", got, tc.want)
			}
			if tc.members != nil && tc.members.asked != tc.asked {
				t.Fatalf("core asked %d times, want %d", tc.members.asked, tc.asked)
			}
		})
	}
}
