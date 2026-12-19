package coreevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/events/outbox"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
)

const (
	requestID   = "0193a1b2-0000-7000-8000-000000000006"
	trigger     = "0193a1b2-0000-7000-8000-000000000007"
	person      = "5f7c2a8e-0000-4000-8000-000000000001"
	testAddress = "claim@example.invalid"
)

func request() events.Event {
	return events.Event{ID: trigger, Source: Source, Type: TypeErasureRequested, DataSchema: requestSchema,
		Time: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC),
		Data: []byte(`{"request_id":"` + requestID + `","sub":"` + person + `"}`)}
}

type subjectCheck struct {
	answer   accessgate.Erasing
	blockErr error
	calls    string
}

func (s *subjectCheck) Erasing(context.Context, string) accessgate.Erasing {
	s.calls += "check "
	return s.answer
}
func (s *subjectCheck) BlockEvent(context.Context, string) error {
	s.calls += "block "
	return s.blockErr
}

func TestErasureRequestedGuard(t *testing.T) {
	private := errors.New(person + " " + testAddress)
	for name, tc := range map[string]struct {
		change    func(*events.Event)
		off       bool
		check     accessgate.Erasing
		block     error
		want      string
		transient bool
	}{
		"off":                     {off: true},
		"wrong source":            {change: func(e *events.Event) { e.Source = person }},
		"no schema":               {change: func(e *events.Event) { e.DataSchema = "" }},
		"wrong schema":            {change: func(e *events.Event) { e.DataSchema = "tag:other:1" }},
		"version 2":               {change: func(e *events.Event) { e.DataSchema = requestSchema + "2" }},
		"event id":                {change: func(e *events.Event) { e.ID = person }},
		"no request":              {change: func(e *events.Event) { e.Data = []byte(`{"sub":"` + person + `"}`) }},
		"request exposes subject": {change: func(e *events.Event) { e.Data = bytes.Replace(e.Data, []byte(requestID), []byte(person), 1) }},
		"uppercase request": {change: func(e *events.Event) {
			e.Data = bytes.Replace(e.Data, []byte(requestID), []byte(strings.ToUpper(requestID)), 1)
		}},
		"nil request": {change: func(e *events.Event) { e.Data = bytes.Replace(e.Data, []byte(requestID), []byte(uuid.Nil.String()), 1) }},
		"nil person":  {change: func(e *events.Event) { e.Data = bytes.Replace(e.Data, []byte(person), []byte(uuid.Nil.String()), 1) }},
		"placeholder": {change: func(e *events.Event) {
			e.Data = bytes.Replace(e.Data, []byte(person), []byte(database.DeletedUserSubject), 1)
		}},
		"extra address": {change: func(e *events.Event) {
			e.Data = bytes.Replace(e.Data, []byte("}"), []byte(`,"email":"`+testAddress+`"}`), 1)
		}},
		"duplicate":    {change: func(e *events.Event) { e.Data = bytes.Replace(e.Data, []byte("}"), []byte(`,"sub":"`+person+`"}`), 1) }},
		"live":         {check: accessgate.ErasingNo, want: "check "},
		"unknown":      {check: accessgate.ErasingUnknown, want: "check ", transient: true},
		"block failed": {check: accessgate.ErasingYes, block: private, want: "check block ", transient: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := request()
			if tc.change != nil {
				tc.change(&e)
			}
			s := &subjectCheck{answer: tc.check, blockErr: tc.block}
			var logs bytes.Buffer
			h := NewHandler(nil, slog.New(slog.NewJSONHandler(&logs, nil)))
			if !tc.off {
				h.WithErasure(s, nil, nil)
			}
			err := h.Handle(t.Context(), nil, e)
			if err == nil || errors.Is(err, events.ErrUnrelated) || events.IsPermanent(err) == tc.transient || s.calls != tc.want {
				t.Fatalf("guard calls %q, permanent %t", s.calls, events.IsPermanent(err))
			}
			assertPrivate(t, logs.String()+err.Error()+h.Prometheus())
		})
	}
}

func assertPrivate(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, testAddress) || strings.Contains(s, person) {
		t.Fatal("address or subject escaped")
	}
}

func TestErasureDecoder(t *testing.T) {
	evt := request()
	msg := events.Message{ContentType: events.CloudEventsContentType, RoutingKey: requestKey}
	msg.Body = []byte(`{"specversion":"1.0","id":"` + evt.ID + `","source":"` + evt.Source + `","type":"` + evt.Type + `","time":"2026-12-07T12:00:00Z","datacontenttype":"application/json","dataschema":"` + evt.DataSchema + `","data":` + string(evt.Data) + `}`)
	off := NewHandler(nil, nil).Subscription().Decode
	if _, err := off(msg); !events.IsPermanent(err) || !errors.Is(err, errDisabled) {
		t.Fatal("disabled request reached the store")
	}
	for _, key := range []string{"core.account.erasure_started", "core.account.disabled"} {
		other := msg
		other.RoutingKey = key
		other.Body = bytes.ReplaceAll(msg.Body, []byte(requestKey), []byte(key))
		if _, err := off(other); err != nil {
			t.Fatal("disabled request blocked another event")
		}
	}
	decode := NewHandler(nil, nil).WithErasure(&subjectCheck{}, nil, nil).Subscription().Decode
	if _, err := decode(msg); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"id", "type", "source", "time", "specversion", "datacontenttype", "dataschema", "data", "traceparent"} {
		bad := msg
		bad.Body = []byte(`{"` + field + `":null,` + string(msg.Body[1:]))
		if _, err := decode(bad); !errors.Is(err, events.ErrInvalidEnvelope) {
			t.Fatalf("malformed or repeated %s accepted", field)
		}
	}
	for _, change := range []func(*events.Message){
		func(m *events.Message) {
			m.Body = bytes.Replace(m.Body, []byte(`"application/json"`), []byte(`null`), 1)
		},
		func(m *events.Message) { m.Body = bytes.Replace(m.Body, []byte(`"application/json"`), []byte(`""`), 1) },
		func(m *events.Message) {
			m.Body = bytes.Replace(m.Body, []byte(`"time":"2026-12-07T12:00:00Z",`), nil, 1)
		},
		func(m *events.Message) {
			m.Body = bytes.Replace(m.Body, []byte(`"datacontenttype":"application/json",`), nil, 1)
		},
		func(m *events.Message) { m.Body = append(bytes.Clone(m.Body), '}') },
		func(m *events.Message) { m.Body = append(bytes.Clone(m.Body), m.Body...) },
		func(m *events.Message) { m.RoutingKey = "core.account.erasure_started" },
		func(m *events.Message) { m.ContentType = "application/json" },
		func(m *events.Message) { m.Body = bytes.Replace(m.Body, []byte(trigger), []byte(person), 1) },
		func(m *events.Message) {
			m.Body = bytes.Replace(m.Body, []byte(`"data":`), []byte(`"data":{},"data":`), 1)
		},
	} {
		bad := msg
		change(&bad)
		if _, err := decode(bad); !errors.Is(err, events.ErrInvalidEnvelope) {
			t.Fatal("invalid erasure envelope accepted")
		} else {
			assertPrivate(t, err.Error())
		}
	}
}

func TestErasureReply(t *testing.T) {
	r := &database.AccountErasureReceipt{RequestID: uuid.MustParse(requestID), CompletedAt: request().Time, Counts: []byte(`{"recipients_deleted":1}`)}
	msg, err := reply(t.Context(), uuid.MustParse(trigger), r)
	if err != nil {
		t.Fatal(err)
	}
	want := uuid.NewSHA1(uuid.MustParse("b7a04eb2-f1f7-4c61-a3d9-e5dfc0de34c6"), []byte(requestID+"/"+trigger)).String()
	if msg.ID != want || msg.RoutingKey != "skynotify.account.erasure_completed" {
		t.Fatal("reply id or routing key")
	}
	e, err := events.DecodeCloudEvent(events.Message{ContentType: events.CloudEventsContentType, Body: msg.Body})
	if err != nil || e.Type != "com.yildizskylab.skynotify.account.erasure_completed" || e.Source != "https://notify.yildizskylab.com" {
		t.Fatal("reply envelope")
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(e.Data, &data) != nil || len(data) != 3 || string(data["request_id"]) != `"`+requestID+`"` || string(data["counts"]) != string(r.Counts) || string(data["completed_at"]) != `"2026-12-07T12:00:00Z"` {
		t.Fatal("reply body")
	}
	assertPrivate(t, string(msg.Body))
	for _, bad := range []string{`{"recipients_deleted":-1}`, `{"` + testAddress + `":1}`, `{"` + person + `":1}`} {
		r.Counts = []byte(bad)
		if _, err := reply(t.Context(), uuid.MustParse(trigger), r); err == nil {
			t.Fatal("invalid counts escaped")
		}
	}
}

func TestInProgressOnlyDropsTheNewClaim(t *testing.T) {
	for _, rows := range []int{0, 1, 2} {
		f := &fakeRecords{rows: rows}
		_, err := Records{f}.Consume(t.Context(), Queue, Source, trigger, func(pgx.Tx) error { return database.ErrAccountErasureInProgress })
		if !f.matched || f.committed != (rows == 1) || err == nil || events.IsPermanent(err) {
			t.Fatalf("changed %d records, committed %t", rows, f.committed)
		}
	}
	for _, err := range []error{nil, erasure.ErrUnavailable, events.Permanent(erasure.ErrRejected)} {
		f := &fakeRecords{}
		_, got := Records{f}.Consume(t.Context(), Queue, Source, trigger, func(pgx.Tx) error { return err })
		if !errors.Is(got, err) || f.matched || f.committed != (err == nil) {
			t.Fatal("changed non-progress handling")
		}
	}
}

type fakeRecords struct {
	events.Store
	pgx.Tx
	rows               int
	matched, committed bool
}

func (f *fakeRecords) Consume(ctx context.Context, consumer, source, id string, fn func(pgx.Tx) error) (bool, error) {
	err := fn(f)
	f.committed = err == nil
	return false, err
}

func (f *fakeRecords) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.matched = strings.Contains(sql, "DELETE FROM consumed_events") && len(args) == 3 && args[0] == Queue && args[1] == Source && args[2] == trigger
	return pgconn.NewCommandTag("DELETE " + strconv.Itoa(f.rows)), nil
}

// Both examples come from the same encoders as the real messages. A
// changed envelope or new counter must update the catalogue too.
func TestErasureContractExamples(t *testing.T) {
	var doc struct {
		Components struct {
			Messages map[string]struct {
				Examples []struct{ Payload json.RawMessage }
			}
		}
	}
	raw, err := os.ReadFile("../../asyncapi.json")
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		t.Fatal("asyncapi.json")
	}
	req := request()
	in, err := outbox.NewMessage(t.Context(), outbox.Event{ID: req.ID, Source: req.Source, Type: req.Type, RoutingKey: requestKey, Time: req.Time, DataSchema: req.DataSchema, Data: req.Data})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, k := range []string{
		database.AccountErasureRecipientsDeleted, database.AccountErasureListMembershipsDeleted, database.AccountErasureQueueRowsDeleted,
		database.AccountErasureQueueRowsCleared, database.AccountErasureBodiesCleared, database.AccountErasureVariablesCleared,
		database.AccountErasureActorColumnsReplaced, database.AccountErasureNotesCleared, database.AccountErasureChangesCleared,
		database.AccountErasureApprovalRecipientsRemoved, database.AccountErasureApprovalPlaceholders, database.AccountErasureApprovalSendLinksDeleted,
		database.AccountErasureTrackingEventsDeleted, database.AccountErasureTrackingLinksCleared, database.AccountErasureSuppressionsDeleted,
		database.AccountErasureInboxItemsDeleted, database.AccountErasureInboxItemsNamingDeleted, database.AccountErasureUnsubscribesDeleted,
		database.AccountErasureAttachmentsDeleted, database.AccountErasureHistoryViewsDeleted, database.AccountErasureDevicesDeleted,
	} {
		counts[k] = 0
	}
	counts[database.AccountErasureRecipientsDeleted] = 1
	encoded, _ := json.Marshal(counts)
	out, err := reply(t.Context(), uuid.MustParse(req.ID), &database.AccountErasureReceipt{RequestID: uuid.MustParse(requestID), CompletedAt: req.Time.Add(time.Second), Counts: encoded})
	if err != nil {
		t.Fatal(err)
	}
	for name, msg := range map[string]outbox.Message{"CoreAccountErasureRequested": in, "SkyNotifyAccountErasureCompleted": out} {
		examples := doc.Components.Messages[name].Examples
		var got, want any
		if len(examples) != 1 || json.Unmarshal(examples[0].Payload, &got) != nil || json.Unmarshal(msg.Body, &want) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s example differs from the wire message", name)
		}
	}
}
