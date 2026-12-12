package coreevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/events/outbox"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/erasure"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

type erasingMember struct{}

func (erasingMember) Member(context.Context, string) (accessgate.Member, error) {
	return accessgate.Member{Found: true, Erasing: true}, nil
}

func erasureDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	d := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(t.Context(), d.URL, 0); err != nil {
		t.Fatal(err)
	}
	return d.Pool
}

func consume(ctx context.Context, db *pgxpool.Pool, h *Handler, e events.Event) (bool, error) {
	return (Records{events.NewPostgres(db)}).Consume(ctx, Queue, e.Source, e.ID, func(tx pgx.Tx) error { return h.Handle(ctx, tx, e) })
}

func checkRows(t *testing.T, db *pgxpool.Pool, receipts, replies, consumed int) {
	t.Helper()
	var a, b, c int
	err := db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM account_erasure_receipts),(SELECT count(*) FROM skynotify_event_outbox),(SELECT count(*) FROM consumed_events WHERE consumer='skynotify.core')`).Scan(&a, &b, &c)
	if err != nil || a != receipts || b != replies || c != consumed {
		t.Fatalf("receipts %d, replies %d, consumed %d", a, b, c)
	}
}

// HTTP and an event run the same work once. With publication off, the
// receipt, reply and event are all visible after commit. Simulate a broken
// outbox first to ensure an unsuccessful attempt rolls everything back.
func TestErasureTransaction(t *testing.T) {
	db := erasureDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := database.NewStore(db)
	gate := accessgate.NewErasureCheck(nil, db, erasingMember{})
	evt := request()
	cmd := database.AccountErasure{RequestID: uuid.MustParse(requestID), Subject: person, Emails: []string{testAddress}}
	if _, err := db.Exec(ctx, `INSERT INTO recipients (full_name,email) VALUES ('Fixture Person','claim@example.invalid');
		ALTER TABLE skynotify_event_outbox ADD CONSTRAINT reject_once CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var logs bytes.Buffer
	claimed, release := make(chan struct{}), make(chan struct{})
	h := NewHandler(nil, slog.New(slog.NewJSONHandler(&logs, nil))).WithErasure(gate, func(ctx context.Context, q database.AccountErasure) ([]string, error) {
		blocked, err := accessgate.NewStore(db).ErasureRecorded(ctx, person)
		if err != nil || !blocked || q.RequestID != cmd.RequestID || q.Subject != person {
			return nil, erasure.ErrRejected
		}
		if calls.Add(1) == 2 {
			close(claimed)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return cmd.Emails, nil
	}, nil)
	if _, err := consume(ctx, db, h, evt); err == nil || events.IsPermanent(err) {
		t.Fatal("bad outbox did not cause a retry")
	}
	checkRows(t, db, 0, 0, 0)
	var recipients int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM recipients").Scan(&recipients); err != nil || recipients != 1 {
		t.Fatal("erasure committed without reply")
	}
	if _, err := db.Exec(ctx, "ALTER TABLE skynotify_event_outbox DROP CONSTRAINT reject_once"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		dup bool
		err error
	}
	done := make(chan result, 2)
	deliver := func() { dup, err := consume(ctx, db, h, evt); done <- result{dup, err} }
	go deliver()
	select {
	case <-claimed:
	case <-ctx.Done():
		t.Fatal("claim never read")
	}
	go deliver()
	http := make(chan *database.AccountErasureReceipt, 1)
	go func() { r, _ := store.EraseAccount(ctx, cmd); http <- r }()
	// The first delivery holds both the consumption key and request
	// lock. Wait until the duplicate and the HTTP call are both blocked.
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	for {
		var waiting int
		err := db.QueryRow(wait, `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND cardinality(pg_blocking_pids(pid))>0`).Scan(&waiting)
		if err != nil {
			close(release)
			t.Fatal("duplicate and HTTP call never waited on their locks")
		}
		if waiting >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || a.dup == b.dup || calls.Load() != 2 {
		t.Fatal("parallel duplicate escaped")
	}
	r := <-http
	if r == nil {
		t.Fatal("HTTP did not receive the receipt")
	}
	want, err := r.StepCounts()
	if err != nil || want["recipients_deleted"] != 1 || len(want) != 20 {
		t.Fatal("not the original receipt")
	}
	checkRows(t, db, 1, 1, 1)
	var body []byte
	if err := db.QueryRow(ctx, "SELECT body FROM skynotify_event_outbox").Scan(&body); err != nil {
		t.Fatal(err)
	}
	msg, err := reply(ctx, uuid.MustParse(trigger), r)
	if err != nil || !bytes.Equal(body, msg.Body) {
		t.Fatal("HTTP and event receipt differ")
	}
	assertPrivate(t, string(body)+logs.String()+h.Prometheus())

	// A fresh dispatch gets a fresh reply from the original receipt, even
	// when the address service no longer answers.
	evt.ID = uuid.Must(uuid.NewV7()).String()
	if dup, err := consume(ctx, db, h, evt); err != nil || dup || calls.Load() != 2 {
		t.Fatal("redispatch repeated the work")
	}
	checkRows(t, db, 1, 2, 2)
	if !strings.Contains(h.Prometheus(), `skylab_events_erasure_total{result="erased"} 2`) {
		t.Fatal("missing erased counter")
	}
	// The relay is independent of the consumer: a failed confirmation
	// leaves the row pending and a confirmed row disappears.
	box, _ := outbox.New(ReplyTable)
	pub := &syntheticPublisher{fail: true}
	relay := outbox.NewRelay(db, box, pub, outbox.RelayOptions{})
	if _, err := relay.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	checkRows(t, db, 1, 2, 2)
	if _, err := db.Exec(ctx, "UPDATE skynotify_event_outbox SET next_attempt_at=now()"); err != nil {
		t.Fatal(err)
	}
	pub.fail = false
	if _, err := relay.Pass(ctx); err != nil || len(pub.sent) != 2 {
		t.Fatal("confirmation did not release the replies")
	}
	checkRows(t, db, 1, 0, 2)
	for _, m := range pub.sent {
		var reply struct {
			Data struct {
				Counts map[string]int64 `json:"counts"`
			} `json:"data"`
		}
		if json.Unmarshal(m.Body, &reply) != nil || !maps.Equal(reply.Data.Counts, want) || m.RoutingKey != replyKey {
			t.Fatal("confirmed reply differs")
		}
		assertPrivate(t, string(m.Body))
	}
	if pub.sent[0].ID == pub.sent[1].ID {
		t.Fatal("redispatch reused the delivery id")
	}
}

type syntheticPublisher struct {
	fail bool
	sent []events.Publishing
}

func (p *syntheticPublisher) Publish(ctx context.Context, m events.Publishing) error {
	if p.fail {
		return errors.New("offline")
	}
	p.sent = append(p.sent, m)
	return nil
}

func TestErasureInProgress(t *testing.T) {
	db := erasureDB(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `
		INSERT INTO consumed_events(consumer,source,event_id) VALUES('other','https://api.yildizskylab.com','0193a1b2-0000-7000-8000-000000000007');
		INSERT INTO templates (id,name,subject,html_content,plain_text_content,react_email_content)
		VALUES ('10000000-0000-4000-8000-000000000001','Fixture','Fixture','<p>test</p>','test','');
		INSERT INTO mail_tasks (id,sent_by,template_id,body_variables)
		VALUES ('40000000-0000-4000-8000-00000000000a','fixture','10000000-0000-4000-8000-000000000001','{}');
		INSERT INTO mail_queue (task_id,recipient_full_name,recipient_email,subject,body,body_html,status)
		VALUES ('40000000-0000-4000-8000-00000000000a','Fixture','claim@example.invalid','test','test','test','processing'),
		('40000000-0000-4000-8000-00000000000a','Fixture','claim@example.invalid','test','test','test','pending')`); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil).WithErasure(accessgate.NewErasureCheck(nil, db, erasingMember{}), func(context.Context, database.AccountErasure) ([]string, error) { return []string{testAddress}, nil }, nil)
	// Simulate losing the right to release this exact consumption row.
	// A zero row count must roll back the queue changes as well.
	if _, err := db.Exec(ctx, `CREATE FUNCTION retain_claim() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER retain_claim BEFORE DELETE ON consumed_events FOR EACH ROW EXECUTE FUNCTION retain_claim()`); err != nil {
		t.Fatal(err)
	}
	if _, err := consume(ctx, db, h, request()); err == nil || errors.Is(err, database.ErrAccountErasureInProgress) {
		t.Fatal("ignored missing consumption record")
	}
	checkRows(t, db, 0, 0, 0)
	var pending int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM mail_queue WHERE status='pending'").Scan(&pending); err != nil || pending != 1 {
		t.Fatal("committed work after a failed claim release")
	}
	if _, err := db.Exec(ctx, "DROP TRIGGER retain_claim ON consumed_events"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if dup, err := consume(ctx, db, h, request()); dup || !errors.Is(err, database.ErrAccountErasureInProgress) || events.IsPermanent(err) {
			t.Fatalf("unfinished delivery did not request retry: duplicate %v, error %v", dup, err)
		}
		checkRows(t, db, 0, 0, 0)
		var pending, other int
		if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM mail_queue WHERE status='pending'),(SELECT count(*) FROM consumed_events WHERE consumer='other')`).Scan(&pending, &other); err != nil || pending != 0 || other != 1 {
			t.Fatal("partial work rolled back or another consumer changed")
		}
	}
	if _, err := db.Exec(ctx, `UPDATE mail_queue SET status='sent' WHERE status='processing'`); err != nil {
		t.Fatal(err)
	}
	if dup, err := consume(ctx, db, h, request()); err != nil || dup {
		t.Fatal("retry did not finish")
	}
	checkRows(t, db, 1, 1, 1)
	if !strings.Contains(h.Prometheus(), `skylab_events_erasure_total{result="retry"} 3`) {
		t.Fatal("retry count")
	}
}

func TestErasureHTTPFirstAndClaimFailures(t *testing.T) {
	db := erasureDB(t)
	ctx := t.Context()
	gate := accessgate.NewErasureCheck(nil, db, erasingMember{})
	for _, tc := range []struct {
		claim     error
		permanent bool
	}{{erasure.ErrUnavailable, false}, {erasure.ErrRejected, true}, {erasure.ErrNotLive, false}} {
		h := NewHandler(nil, nil).WithErasure(gate, func(context.Context, database.AccountErasure) ([]string, error) { return nil, tc.claim }, nil)
		_, err := consume(ctx, db, h, request())
		if tc.claim == erasure.ErrNotLive {
			if err != nil || !strings.Contains(h.Prometheus(), `skylab_events_erasure_total{result="not_live"} 1`) {
				t.Fatal("410 should finish without a reply")
			}
			checkRows(t, db, 0, 0, 1)
		} else {
			if err == nil || events.IsPermanent(err) != tc.permanent {
				t.Fatal("incorrect claim outcome")
			}
			checkRows(t, db, 0, 0, 0)
		}
	}
	req := request()
	req.ID = uuid.Must(uuid.NewV7()).String()
	_, err := database.NewStore(db).EraseAccount(ctx, database.AccountErasure{RequestID: uuid.MustParse(requestID), Subject: person, Emails: []string{testAddress}})
	if err != nil {
		t.Fatal("HTTP step failed")
	}
	checkRows(t, db, 1, 0, 1)
	h := NewHandler(nil, nil).WithErasure(gate, func(context.Context, database.AccountErasure) ([]string, error) {
		t.Fatal("claimed after HTTP")
		return nil, nil
	}, nil)
	if dup, err := consume(ctx, db, h, req); err != nil || dup {
		t.Fatal("missing HTTP receipt reply")
	}
	checkRows(t, db, 1, 1, 2)
}
