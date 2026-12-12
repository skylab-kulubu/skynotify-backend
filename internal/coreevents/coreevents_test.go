package coreevents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/obs"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/coreevents"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// fakeBlocker is accessgate.BlockErasure: the people blocked, or err.
type fakeBlocker struct {
	err     error
	blocked []string
}

func (f *fakeBlocker) block(_ context.Context, _ pgx.Tx, sub string, _ time.Time) error {
	if f.err != nil {
		return f.err
	}
	f.blocked = append(f.blocked, sub)
	return nil
}

const sub = "5f7c2a8e-0000-4000-8000-000000000001"

func event(typ, data string) events.Event {
	return events.Event{ID: "e-1", Source: "https://api.yildizskylab.com", Type: "com.yildizskylab." + typ,
		DataSchema: "tag:yildizskylab.com,2026:schema:" + typ + ":1", Data: []byte(data)}
}

// What SkyNotify does with each event: core.account.erasure_started blocks
// its person; a type it does not act on (core.account.disabled before
// SkyNotify reads it, anything core adds) is unrelated; another source,
// another schema version or data without a person go to the DLQ; the
// database not answering is transient.
func TestHandle(t *testing.T) {
	erasureStarted := event("core.account.erasure_started", `{"sub":"`+sub+`","version":5}`)
	for name, tc := range map[string]struct {
		e        events.Event
		blockErr error
		want     string // ok, unrelated, permanent, transient
		blocked  bool
	}{
		"erasure started":        {e: erasureStarted, want: "ok", blocked: true},
		"no dataschema is v1":    {e: events.Event{ID: "e", Source: "https://api.yildizskylab.com", Type: coreevents.TypeErasureStarted, Data: []byte(`{"sub":"` + sub + `"}`)}, want: "ok", blocked: true},
		"the record is down":     {e: erasureStarted, blockErr: errors.New("accessgate: the block could not be recorded"), want: "transient"},
		"disabled, not read yet": {e: event("core.account.disabled", `{"sub":"`+sub+`","version":6}`), want: "unrelated"},
		"enabled, not read yet":  {e: event("core.account.enabled", `{"sub":"`+sub+`","version":7}`), want: "unrelated"},
		"a member event":         {e: event("core.member.left", `{"sub":"`+sub+`","version":4}`), want: "unrelated"},
		"the old source":         {e: events.Event{ID: "e", Source: "/core", Type: coreevents.TypeErasureStarted, Data: []byte(`{"sub":"` + sub + `"}`)}, want: "permanent"},
		"schema 2":               {e: events.Event{ID: "e", Source: "https://api.yildizskylab.com", Type: coreevents.TypeErasureStarted, DataSchema: "tag:yildizskylab.com,2026:schema:core.account.erasure_started:2", Data: []byte(`{"sub":"` + sub + `"}`)}, want: "permanent"},
		"no person":              {e: event("core.account.erasure_started", `{"version":4}`), want: "permanent"},
		"upper-case sub":         {e: event("core.account.erasure_started", `{"sub":"`+strings.ToUpper(sub)+`"}`), want: "permanent"},
		"the nil uuid":           {e: event("core.account.erasure_started", `{"sub":"00000000-0000-0000-0000-000000000000"}`), want: "permanent"},
		"not an object":          {e: event("core.account.erasure_started", `[]`), want: "permanent"},
		"no data":                {e: event("core.account.erasure_started", ``), want: "permanent"},
	} {
		t.Run(name, func(t *testing.T) {
			b := &fakeBlocker{err: tc.blockErr}
			var out bytes.Buffer
			h := coreevents.NewHandler(nil, slog.New(slog.NewJSONHandler(&out, nil))).
				WithBlocker(b.block)
			if s := h.Subscription(); s.Queue != "skynotify.core" || s.Handle == nil {
				t.Fatal("subscription")
			}
			err := h.Handle(context.Background(), nil, tc.e)
			got := "transient"
			switch {
			case err == nil:
				got = "ok"
			case errors.Is(err, events.ErrUnrelated):
				got = "unrelated"
			case events.IsPermanent(err):
				got = "permanent"
			}
			if got != tc.want {
				t.Fatalf("%s: %v, want %s", got, err, tc.want)
			}
			if blocked := len(b.blocked) == 1 && b.blocked[0] == sub; blocked != tc.blocked {
				t.Fatalf("blocked %v", b.blocked)
			}
			if err != nil && strings.Contains(err.Error(), sub) {
				t.Fatalf("the error names the person: %v", err)
			}
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, sub) {
					t.Fatalf("a log line names the person: %s", line)
				}
			}
		})
	}
	// Every known type's series is there at 0 before the first event; the
	// type label is the CloudEvents type, one SkyNotify does not know too.
	h := coreevents.NewHandler(nil, nil).WithBlocker((&fakeBlocker{}).block)
	if want := `skynotify_core_events_total{type="com.yildizskylab.core.account.erasure_started",result="blocked"} 0`; !strings.Contains(h.Prometheus(), want+"\n") {
		t.Fatalf("metrics lack %s:\n%s", want, h.Prometheus())
	}
	_ = h.Handle(context.Background(), nil, event("core.account.disabled", `{"sub":"`+sub+`"}`))
	if want := `skynotify_core_events_total{type="com.yildizskylab.core.account.disabled",result="unknown_type"} 1`; !strings.Contains(h.Prometheus(), want+"\n") {
		t.Fatalf("metrics lack %s:\n%s", want, h.Prometheus())
	}
}

// The event and its block are one transaction (skykit-go's store and the
// real record): the person is blocked once, a repeat delivery of the same
// event is a duplicate with no second effect, and a failing block leaves
// neither the record nor the event's.
func TestHandleInTheConsumedEventsTransaction(t *testing.T) {
	ctx := context.Background()
	database := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(ctx, database.URL, 0); err != nil {
		t.Fatal(err)
	}
	store := events.NewPostgres(database.Pool)
	h := coreevents.NewHandler(nil, nil)
	e := event("core.account.erasure_started", `{"sub":"`+sub+`","version":5}`)
	for i, want := range []bool{false, true} {
		duplicate, err := store.Consume(ctx, coreevents.Queue, e.Source, e.ID, func(tx pgx.Tx) error { return h.Handle(ctx, tx, e) })
		if err != nil || duplicate != want {
			t.Fatalf("delivery %d: duplicate %v, %v", i+1, duplicate, err)
		}
	}
	var reason, source string
	if err := database.Pool.QueryRow(ctx, `SELECT reason, source FROM account_blocks WHERE sub_digest = $1`, accessgate.Digest(sub)).Scan(&reason, &source); err != nil ||
		reason != "erasure" || source != "core_event" {
		t.Fatalf("account_blocks: %s %s %v", reason, source, err)
	}

	failing := coreevents.NewHandler(nil, nil).WithBlocker(func(context.Context, pgx.Tx, string, time.Time) error {
		return errors.New("accessgate: the block could not be recorded")
	})
	other := e
	other.ID = "e-2"
	if _, err := store.Consume(ctx, coreevents.Queue, other.Source, other.ID, func(tx pgx.Tx) error { return failing.Handle(ctx, tx, other) }); err == nil {
		t.Fatal("a failed block was consumed")
	}
	var consumed int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM consumed_events WHERE event_id = 'e-2'`).Scan(&consumed); err != nil || consumed != 0 {
		t.Fatalf("the failed event was recorded: %d %v", consumed, err)
	}
}

type asyncAPIDoc struct {
	DefaultContentType string `json:"defaultContentType"`
	Channels           map[string]struct {
		Address  string `json:"address"`
		Messages map[string]struct {
			Ref string `json:"$ref"`
		} `json:"messages"`
		Bindings struct {
			AMQP struct {
				Exchange struct {
					Name string `json:"name"`
				} `json:"exchange"`
			} `json:"amqp"`
		} `json:"bindings"`
	} `json:"channels"`
	Components struct {
		Messages map[string]struct {
			ContentType string `json:"contentType"`
			Examples    []struct {
				Name    string          `json:"name"`
				Payload json.RawMessage `json:"payload"`
			} `json:"examples"`
		} `json:"messages"`
	} `json:"components"`
}

func readDoc(t *testing.T, file string) asyncAPIDoc {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc asyncAPIDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return doc
}

// unrelated decodes an example as the broker would hand it over: SkyNotify
// acks it as unrelated and blocks nobody.
func unrelated(t *testing.T, name, contentType string, payload json.RawMessage) {
	t.Helper()
	e, err := events.DecodeCloudEvent(events.Message{Body: payload, ContentType: contentType})
	if err != nil || e.Legacy {
		t.Fatalf("%s: invalid event", name)
	}
	b := &fakeBlocker{}
	if err := coreevents.NewHandler(nil, nil).WithBlocker(b.block).Handle(context.Background(), nil, e); !errors.Is(err, events.ErrUnrelated) || len(b.blocked) != 0 {
		t.Fatalf("%s: unexpected block or result", name)
	}
}

// handled decodes an example as the broker would hand it over and handles
// it: it must block its person.
func handled(t *testing.T, name, contentType string, payload json.RawMessage) {
	t.Helper()
	e, err := events.DecodeCloudEvent(events.Message{Body: payload, ContentType: contentType})
	if err != nil || e.Legacy {
		t.Fatalf("%s: invalid event", name)
	}
	if e.Type == coreevents.TypeErasureRequested {
		ctx := t.Context()
		db := testpostgres.StartDatabase(t)
		if _, err := migrations.Run(ctx, db.URL, 0); err != nil {
			t.Fatal(err)
		}
		var request struct{ Sub string }
		if json.Unmarshal(e.Data, &request) != nil {
			t.Fatal("bad request")
		}
		if err := accessgate.BlockErasure(ctx, db.Pool, request.Sub, accessgate.SourceCoreEvent, time.Now()); err != nil {
			t.Fatal(err)
		}
		h := coreevents.NewHandler(nil, nil).WithErasure(accessgate.NewErasureCheck(nil, db.Pool, nil), func(context.Context, database.AccountErasure) ([]string, error) { return nil, erasure.ErrNotLive }, nil)
		e, err = h.Subscription().Decode(events.Message{ContentType: contentType, Body: payload, RoutingKey: "core.account.erasure_requested"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := events.NewPostgres(db.Pool).Consume(ctx, coreevents.Queue, e.Source, e.ID, func(tx pgx.Tx) error { return h.Handle(ctx, tx, e) }); err != nil {
			t.Fatal(err)
		}
		return
	}
	b := &fakeBlocker{}
	if err := coreevents.NewHandler(nil, nil).WithBlocker(b.block).Handle(context.Background(), nil, e); err != nil || len(b.blocked) != 1 {
		t.Fatalf("%s: unexpected block or result", name)
	}
}

// Every example of SkyNotify's asyncapi.json on skynotify.core goes through
// the queue's decoder and the handler: the catalogue says what SkyNotify
// reads, and SkyNotify reads it.
func TestAsyncAPIExamplesAreWhatSkyNotifyReads(t *testing.T) {
	doc := readDoc(t, "../../asyncapi.json")
	read := 0
	for _, channel := range doc.Channels {
		if channel.Address != coreevents.Queue {
			continue
		}
		for _, ref := range channel.Messages {
			m := doc.Components.Messages[strings.TrimPrefix(ref.Ref, "#/components/messages/")]
			for _, ex := range m.Examples {
				handled(t, ex.Name, m.ContentType, ex.Payload)
				read++
			}
		}
	}
	if read != len(coreevents.Types) {
		t.Fatalf("read %d examples for %d types", read, len(coreevents.Types))
	}
}

// The consumer-driven side: every example core's own asyncapi.json gives
// for core.events whose routing key skynotify.core is bound to
// (contracts/core.asyncapi.json, the producer's copy pinned by SHA-256 in
// contracts/producers.json and checked in CI by scripts/asyncapi/upstream.cjs)
// goes through SkyNotify's decoder and is handled: what core sends there,
// SkyNotify reads. A type the binding brings that SkyNotify does not act on
// yet (core.account.disabled, core.account.enabled) is acked as unrelated,
// never dead-lettered.
func TestProducerExamplesAreReadBySkyNotify(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/producers.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Producers []struct {
			File  string `json:"file"`
			Queue string `json:"queue"`
		} `json:"producers"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{}
	for _, p := range manifest.Producers {
		if p.Queue != coreevents.Queue {
			t.Fatalf("%s: a queue this test does not know: %s", p.File, p.Queue)
		}
		doc := readDoc(t, "../../contracts/"+p.File)
		for name, channel := range doc.Channels {
			if channel.Bindings.AMQP.Exchange.Name != "core.events" {
				continue
			}
			for key, ref := range channel.Messages {
				m, ok := doc.Components.Messages[strings.TrimPrefix(ref.Ref, "#/components/messages/")]
				if !ok {
					t.Fatalf("%s %s %s: %s is not in components", p.File, name, key, ref.Ref)
				}
				contentType := m.ContentType
				if contentType == "" {
					contentType = doc.DefaultContentType
				}
				for _, ex := range m.Examples {
					var head struct {
						Type string `json:"type"`
					}
					if err := json.Unmarshal(ex.Payload, &head); err != nil {
						t.Fatal(err)
					}
					// The routing key is the type without com.yildizskylab.
					// (ADR-0071).
					if !boundTo(strings.TrimPrefix(head.Type, "com.yildizskylab.")) {
						continue
					}
					if !coreevents.Types[head.Type] {
						unrelated(t, p.File+" "+ex.Name, contentType, ex.Payload)
						continue
					}
					handled(t, p.File+" "+ex.Name, contentType, ex.Payload)
					read[head.Type] = true
				}
			}
		}
	}
	// core's pinned main still publishes only erasure_started.
	// The local contract above exercises both, and this loop also reads
	// erasure_requested as soon as core's copy includes it.
	if !read[coreevents.TypeErasureStarted] {
		t.Fatal("missing producer example for erasure_started")
	}
}

// boundTo says whether a topic routing key matches one of skynotify.core's
// bindings (one-word * only, which is all Bindings uses).
func boundTo(key string) bool {
	for _, b := range coreevents.Bindings {
		if ok, _ := path.Match(strings.ReplaceAll(b, ".", "/"), strings.ReplaceAll(key, ".", "/")); ok {
			return true
		}
	}
	return false
}

// The block's line is written in the event's context (the consumer's
// process span): it carries that context's ids, as the consumer's own lines
// do, and names the event and the result, never the person.
func TestTheBlockLineCarriesTheEventsContext(t *testing.T) {
	var out bytes.Buffer
	h := coreevents.NewHandler(nil, slog.New(obs.NewLogHandler(&out, obs.LogOptions{Service: "skynotify-backend"}))).
		WithBlocker((&fakeBlocker{}).block)
	ctx := obs.WithRequestID(context.Background(), "evt-req-1")
	if err := h.Handle(ctx, nil, event("core.account.erasure_started", `{"sub":"`+sub+`"}`)); err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if line["msg"] != "core_account_event" || line["request_id"] != "evt-req-1" || line["result"] != "blocked" ||
		line["type"] != "com.yildizskylab.core.account.erasure_started" || line["id"] != "e-1" || line["level"] != "info" {
		t.Fatalf("line = %v", line)
	}
	if strings.Contains(out.String(), sub) {
		t.Fatalf("the line names the person: %s", out.String())
	}
}
