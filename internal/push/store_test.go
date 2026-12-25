package push

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

type queueFixture struct {
	deliveryQueue
	t            *testing.T
	user, device uuid.UUID
}

func newQueueFixture(t *testing.T) queueFixture {
	t.Helper()
	db := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(t.Context(), db.URL, 0); err != nil {
		t.Fatal(err)
	}
	f := queueFixture{deliveryQueue{database.NewStore(db.Pool)}, t, uuid.New(), uuid.New()}
	f.exec(`INSERT INTO notification_types (key, default_channels)
		VALUES ('event.message', '{inbox,push}'), ('event.reminder', '{inbox,push}')`)
	f.register(f.user, "initial")
	return f
}

func (f queueFixture) register(user uuid.UUID, token string) {
	f.t.Helper()
	_, err := f.db.RegisterDevice(f.t.Context(), database.UpsertDeviceRegistrationParams{
		ID: f.device, UserID: user, App: "skyapp", Platform: "ios", TokenKind: "fid", Token: token, OsPermission: "granted",
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f queueFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Conn.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f queueFixture) expect(sql string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.db.Conn.QueryRow(f.t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		f.t.Fatalf("expected true for %s, got %v %v", sql, ok, err)
	}
}

// The empty mode simulates a delivery from the older writer.
func (f queueFixture) add(mode Mode, kind string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.exec(`WITH n AS (
			INSERT INTO notifications (type, sent_by, idempotency_key, request_sha256, source_kind, source_ref)
			VALUES ($1, 'core', $2::uuid::text, 'x', 'event', $3) RETURNING id, type
		), i AS (
			INSERT INTO inbox_items (user_id, notification_id, notification_type, title, summary, link, expires_at)
			SELECT $4, n.id, n.type, 'Title', 'Full message', '/events/' || $3, now() + interval '1 day' FROM n
			RETURNING *
		)
		INSERT INTO push_deliveries (id, notification_id, device_id, user_id, title, body, data, delivery_mode, expires_at)
		SELECT $2, i.notification_id, $5, i.user_id, i.title, 'Preview',
			jsonb_build_object('type', i.notification_type, 'inbox_id', i.id, 'link', i.link),
			NULLIF($6::text, ''), i.expires_at FROM i`, kind, id, eventUUID, f.user, f.device, string(mode))
	return id
}

func (f queueFixture) claim(id uuid.UUID, mode Mode, attempt int) lease {
	f.t.Helper()
	l, ok, err := f.Claim(f.t.Context(), mode)
	if err != nil || !ok || l.ID != id || l.Mode != mode || l.Attempts != attempt || l.LeaseUntil.IsZero() {
		f.t.Fatalf("want a live %s lease at attempt %d: %v", mode, attempt, err)
	}
	return l
}

func (f queueFixture) prepare(l lease, mode Mode, want bool) preparedDelivery {
	f.t.Helper()
	d, ok, err := f.Prepare(f.t.Context(), l, mode)
	if err != nil || ok != want || !want && d.Input.Target != "" {
		f.t.Fatalf("prepare: ready %v, want %v, error %v", ok, want, err)
	}
	return d
}

func (f queueFixture) finish(l lease, r deliveryResult, want bool) {
	f.t.Helper()
	if status, err := f.Finish(f.t.Context(), l, r); err != nil || (status != "") != want {
		f.t.Fatalf("finish %s: status %q, want applied %v, error %v", r.Status, status, want, err)
	}
}

// Make the lease lapse without sleeping. Its timestamp still matches the
// database, so expiry alone must suffice to reject the result.
func (f queueFixture) lapse(l lease) lease {
	f.t.Helper()
	if err := f.db.Conn.QueryRow(f.t.Context(), `UPDATE push_deliveries SET lease_until = now() - interval '1 second'
		WHERE id = $1 RETURNING lease_until`, l.ID).Scan(&l.LeaseUntil); err != nil {
		f.t.Fatal(err)
	}
	return l
}

func TestPushDeliveryStoreLeaseAndRetry(t *testing.T) {
	f := newQueueFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	old, dry := f.add("", "event.message"), f.add(Validate, "event.message")
	expired := f.add(On, "event.message")
	f.exec(`UPDATE push_deliveries SET expires_at = now(), error_code = 'fcm_forbidden' WHERE id = $1`, expired)
	first, second := f.add(On, "event.message"), f.add(On, "event.message")
	f.exec(`UPDATE push_deliveries SET next_attempt_at = now() - interval '1 hour' WHERE id = $1`, first)

	// One connection owns the first row. Another must take the next due
	// row without waiting for the first, and never take an active lease.
	tx, err := f.db.Conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM push_deliveries WHERE id = $1 FOR UPDATE`, first); err != nil {
		t.Fatal(err)
	}
	l, ok, err := f.Claim(ctx, On)
	if err != nil || !ok || l.ID != second || l.Attempts != 1 {
		t.Fatalf("second worker did not skip the locked row: %v", err)
	}
	for _, mode := range []Mode{On, Off, ""} {
		if _, ok, err := f.Claim(ctx, mode); err != nil || ok {
			t.Fatalf("%s claimed a locked, expired, unknown or leased row: %v", mode, err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	v := f.claim(dry, Validate, 1)
	f.prepare(v, On, false)
	f.finish(v, deliveryResult{Status: "sent"}, false)
	f.finish(v, deliveryResult{Status: "validated"}, true)
	f.expect(`SELECT status = 'validated' AND lease_until IS NULL AND done_at IS NOT NULL FROM push_deliveries WHERE id = $1`, dry)

	a := f.claim(first, On, 1)
	for _, stale := range []lease{
		{a.ID, a.Attempts + 1, a.Mode, a.LeaseUntil},
		{a.ID, a.Attempts, Validate, a.LeaseUntil},
		{a.ID, a.Attempts, a.Mode, a.LeaseUntil.Add(time.Second)},
	} {
		f.prepare(stale, stale.Mode, false)
		f.finish(stale, deliveryResult{Status: "failed", ErrorCode: "fcm_unknown"}, false)
	}
	lapsed := f.lapse(a)
	f.prepare(lapsed, On, false)
	f.finish(lapsed, deliveryResult{Status: "sent"}, false)
	b := f.claim(first, On, 2)
	f.finish(a, deliveryResult{Status: "sent"}, false)
	next := b.LeaseUntil.Add(time.Minute)
	f.finish(b, deliveryResult{Status: "pending", ErrorCode: "fcm_retry", NextAttemptAt: next}, true)
	f.expect(`SELECT status = 'pending' AND lease_until IS NULL AND done_at IS NULL AND next_attempt_at = $2
		AND error_code = 'fcm_retry' FROM push_deliveries WHERE id = $1`, first, next)
	if _, ok, err := f.Claim(ctx, On); err != nil || ok {
		t.Fatalf("retry became due early: %v", err)
	}
	f.exec(`UPDATE push_deliveries SET next_attempt_at = now() WHERE id = $1`, first)
	c := f.claim(first, On, 3)
	f.finish(c, deliveryResult{Status: "sent"}, true)
	f.finish(c, deliveryResult{Status: "sent"}, false)
	f.expect(`SELECT status = 'sent' AND lease_until IS NULL AND done_at IS NOT NULL AND error_code IS NULL
		FROM push_deliveries WHERE id = $1`, first)
	if status, err := f.Finish(ctx, l, deliveryResult{Status: "pending", ErrorCode: "fcm_retry", NextAttemptAt: l.LeaseUntil.Add(48 * time.Hour)}); err != nil || status != "expired" {
		t.Fatal("retry beyond deadline must return the stored expired status")
	}
	f.expect(`SELECT status = 'expired' AND error_code = 'fcm_retry' FROM push_deliveries WHERE id = $1`, second)
	f.expect(`SELECT attempts = 0 AND delivery_mode IS NULL FROM push_deliveries WHERE id = $1`, old)
	if n, err := f.db.ExpirePushDeliveries(ctx, time.Now().Add(48*time.Hour)); err != nil || n != 2 {
		t.Fatalf("swept %d rows, want old and expired: %v", n, err)
	}
	f.expect(`SELECT status = 'expired' AND error_code = 'fcm_forbidden' FROM push_deliveries WHERE id = $1`, expired)
}

func TestPushDeliveryStorePrepare(t *testing.T) {
	f := newQueueFixture(t)
	l := f.claim(f.add(On, "event.message"), On, 1)
	f.register(f.user, "rotated")
	d := f.prepare(l, On, true)
	in := d.Input
	if d.UserID != f.user || d.DeviceID != f.device || d.LastSeenAt.IsZero() || in.Target != "rotated" ||
		in.Title != "Title" || in.Body != "Preview" || in.Link != "" || in.Type != "event.message" ||
		!validMessageID(in.NotificationID) || !validMessageID(in.InboxID) || in.Unseen == nil || *in.Unseen != 1 {
		t.Fatal("wrong current device, message preview, badge or inbox reference")
	}
	f.finish(l, deliveryResult{Status: "sent"}, true)
	f.exec(`UPDATE inbox_items SET archived_at = now() WHERE id = $1::uuid`, in.InboxID)
	l = f.claim(f.add(On, "event.reminder"), On, 1)
	d = f.prepare(l, On, true)
	if d.SourceKind != "event" || d.SourceRef != eventUUID || d.Input.Link != "/events/"+eventUUID ||
		d.Input.Unseen == nil || *d.Input.Unseen != 1 {
		t.Fatal("wrong source, link or badge after archiving the previous item")
	}
	f.finish(l, deliveryResult{Status: "sent"}, true)

	for _, tc := range []struct{ name, change, status, code string }{
		{"permission", `UPDATE device_registrations SET os_permission = 'denied'`, "failed", "permission_denied"},
		{"owner", `UPDATE device_registrations SET user_id = gen_random_uuid()`, "failed", "owner_changed"},
		{"wrong item", `UPDATE push_deliveries SET data = data - 'inbox_id' WHERE status = 'pending'`, "failed", "inbox_missing"},
		{"missing item", `DELETE FROM inbox_items`, "failed", "inbox_missing"},
		{"delivery deadline", `UPDATE push_deliveries SET expires_at = now() WHERE status = 'pending'`, "expired", ""},
		{"delivery deadline after waiting", `UPDATE push_deliveries SET expires_at = now(), error_code = 'core_channel_refused' WHERE status = 'pending'`, "expired", "core_channel_refused"},
		{"item deadline", `UPDATE inbox_items SET expires_at = now()`, "expired", ""},
		{"block", `INSERT INTO account_blocks (sub_digest, reason, source, blocked_at)
				SELECT sha256(convert_to(user_id::text, 'UTF8')), 'erasure', 'core_event', now() FROM device_registrations`, "failed", "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := f
			f.t = t
			l := f.claim(f.add(On, "event.message"), On, 1)
			f.exec(tc.change)
			if d := f.prepare(l, On, false); d.refusalStatus != tc.status {
				t.Fatal("refusal must report only the status committed by Prepare")
			}
			f.expect(`SELECT status = $2 AND done_at IS NOT NULL AND lease_until IS NULL
				AND COALESCE(error_code, '') = $3 FROM push_deliveries WHERE id = $1`, l.ID, tc.status, tc.code)
			f.finish(l, deliveryResult{Status: "sent"}, false)
			f.exec(`UPDATE device_registrations SET user_id = $1, os_permission = 'granted'`, f.user)
			f.exec(`DELETE FROM account_blocks`)
		})
	}

	// The sweeper leaves a live lease alone even after the delivery deadline.
	l = f.claim(f.add(On, "event.message"), On, 1)
	f.exec(`UPDATE push_deliveries SET expires_at = now() WHERE id = $1`, l.ID)
	if n, err := f.db.ExpirePushDeliveries(t.Context(), l.LeaseUntil.Add(-time.Second)); err != nil || n != 0 {
		t.Fatalf("swept a leased row: %d %v", n, err)
	}
	if n, err := f.db.ExpirePushDeliveries(t.Context(), l.LeaseUntil); err != nil || n != 1 {
		t.Fatalf("missed a lapsed lease: %d %v", n, err)
	}
	f.prepare(l, On, false)
	f.finish(l, deliveryResult{Status: "sent"}, false)
	l = f.claim(f.add(On, "event.message"), On, 1)
	f.register(uuid.New(), "rotated")
	f.prepare(l, On, false)
	f.finish(l, deliveryResult{Status: "sent"}, false)
}

func TestPushDeliveryStoreUnregistered(t *testing.T) {
	f := newQueueFixture(t)
	w := worker{}
	for _, change := range []string{"validation", "refreshed", "new token", "new owner", "late", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			f := f
			f.t = t
			f.register(f.user, "target")
			f.exec(`UPDATE device_registrations SET last_seen_at = now() - interval '1 minute'`)
			mode := On
			if change == "validation" {
				mode = Validate
			}
			l := f.claim(f.add(mode, "event.message"), mode, 1)
			d := f.prepare(l, mode, true)
			r := w.result(l, d, fcmUnregistered, 0, time.Now())
			switch change {
			case "validation":
				f.finish(l, r, true)
			case "refreshed":
				f.register(f.user, "target")
				f.finish(l, r, true)
			case "new token":
				f.exec(`UPDATE device_registrations SET token = 'replacement'`)
				f.finish(l, r, true)
			case "new owner":
				f.register(uuid.New(), "target")
				f.finish(l, r, false)
			case "late":
				f.finish(f.lapse(l), r, false)
				fresh := f.claim(l.ID, On, 2)
				f.finish(l, r, false)
				f.finish(fresh, deliveryResult{Status: "sent"}, true)
			case "unchanged":
				// Keep the other device and its address.
				f.exec(`INSERT INTO device_registrations (id, user_id, app, platform, token_kind, token, os_permission)
					VALUES (gen_random_uuid(), $1, 'skyapp', 'ios', 'fid', 'other', 'granted')`, f.user)
				f.finish(l, r, true)
				f.finish(l, r, false)
				f.expect(`SELECT count(*) = 1 AND bool_and(id <> $1) FROM device_registrations`, f.device)
				f.expect(`SELECT NOT EXISTS (SELECT 1 FROM push_deliveries WHERE device_id = $1)`, f.device)
				return
			}
			f.expect(`SELECT EXISTS (SELECT 1 FROM device_registrations WHERE id = $1)`, f.device)
			if change == "validation" || change == "refreshed" || change == "new token" {
				f.expect(`SELECT status = 'failed' AND error_code = 'unregistered' AND lease_until IS NULL
					FROM push_deliveries WHERE id = $1`, l.ID)
			}
		})
	}
}

// Change the registration after the first transaction released its locks,
// just before the worker checks the encoded request against the database.
type changingQueue struct {
	deliveryQueue
	change func()
	reads  int
}

func (q *changingQueue) Prepare(ctx context.Context, l lease, mode Mode) (preparedDelivery, bool, error) {
	q.reads++
	if q.reads == 2 {
		q.change()
	}
	return q.deliveryQueue.Prepare(ctx, l, mode)
}

func TestPushDeliveryStoreRecipient(t *testing.T) {
	f := newQueueFixture(t)
	for _, name := range []string{"disabled", "deleted", "other account", "unavailable", "permission changed"} {
		t.Run(name, func(t *testing.T) {
			f := f
			f.t = t
			id := f.add(On, "event.message")
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("ineligible account reached the transport")
				return nil, nil
			})
			c.now = time.Now
			w := testWorker(f.deliveryQueue, c)
			w.recipients = testRecipientResolver(func(ctx context.Context, sub string) (*gocloak.User, error) {
				if sub != f.user.String() {
					t.Fatal("wrong account lookup")
				}
				user, _ := testRecipientEnabled(ctx, sub)
				switch name {
				case "deleted":
					return nil, nil
				case "disabled":
					*user.Enabled = false
				case "other account":
					*user.ID = uuid.NewString()
				case "unavailable":
					return nil, errors.New("private details")
				case "permission changed":
					// Neither row may still be locked during the directory read.
					f.exec(`SELECT p.id FROM push_deliveries p JOIN device_registrations d ON d.id=p.device_id
						WHERE p.id=$1 FOR UPDATE OF d,p NOWAIT`, id)
					f.exec(`UPDATE device_registrations SET os_permission='denied' WHERE id=$1`, f.device)
				}
				return user, nil
			})
			applied, err := w.step(t.Context())
			if applied != (name != "permission changed") || (err != nil) != (name == "unavailable") {
				t.Fatal("unexpected account decision")
			}
			switch name {
			case "unavailable":
				f.expect(`SELECT status='pending' AND error_code='directory_unavailable' AND next_attempt_at>now()
					AND lease_until IS NULL AND attempts=1 FROM push_deliveries WHERE id=$1`, id)
			case "permission changed":
				f.expect(`SELECT status='failed' AND error_code='permission_denied' AND lease_until IS NULL
					FROM push_deliveries WHERE id=$1`, id)
			default:
				f.expect(`SELECT status='failed' AND error_code='refused' AND lease_until IS NULL AND attempts=1
					FROM push_deliveries WHERE id=$1`, id)
			}
		})
	}
}

func TestPushDeliveryStoreFinalCheck(t *testing.T) {
	f := newQueueFixture(t)
	for _, change := range []string{"unchanged", "renewed", "address", "permission", "owner", "block"} {
		t.Run(change, func(t *testing.T) {
			f := f
			f.t = t
			f.register(f.user, "target")
			f.exec(`UPDATE device_registrations SET last_seen_at = now() - interval '1 minute'`)
			id := f.add(On, "event.message")
			q := &changingQueue{deliveryQueue: f.deliveryQueue, change: func() {
				switch change {
				case "renewed":
					f.register(f.user, "target")
				case "address":
					f.exec(`UPDATE device_registrations SET token = 'replacement'`)
				case "permission":
					f.exec(`UPDATE device_registrations SET os_permission = 'denied'`)
				case "owner":
					f.register(uuid.New(), "target")
				case "block":
					f.exec(`INSERT INTO account_blocks (sub_digest, reason, source, blocked_at)
						SELECT sha256(convert_to(user_id::text, 'UTF8')), 'erasure', 'core_event', now() FROM device_registrations`)
				}
			}}
			calls := 0
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			c.now = time.Now
			w := testWorker(q, c)
			applied, err := w.step(t.Context())
			if err != nil || q.reads != 2 || applied != (change == "unchanged") || calls > 1 || (calls == 1) != applied {
				t.Fatal("unexpected dispatch or completion after final check")
			}
			switch change {
			case "unchanged":
				f.expect(`SELECT status='sent' AND lease_until IS NULL FROM push_deliveries WHERE id=$1`, id)
			case "renewed", "address":
				f.expect(`SELECT status='pending' AND lease_until IS NOT NULL AND attempts=1 FROM push_deliveries WHERE id=$1`, id)
			case "owner":
				f.expect(`SELECT NOT EXISTS(SELECT 1 FROM push_deliveries WHERE id=$1)`, id)
			case "permission", "block":
				code := "permission_denied"
				if change == "block" {
					code = "disabled"
				}
				f.expect(`SELECT status='failed' AND error_code=$2 AND lease_until IS NULL FROM push_deliveries WHERE id=$1`, id, code)
			}
		})
	}
}

// The queue writer trims exactly the whitespace the sender trims, from both
// ends of the inbox texts and from the end of a shortened preview.
func TestPushDeliveryStoreTrimsInboxText(t *testing.T) {
	f := newQueueFixture(t)
	var spaces strings.Builder
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			spaces.WriteRune(r)
		}
	}
	all := spaces.String()
	long := strings.Repeat("ş", 238)
	for _, tc := range []struct{ name, title, summary, wantTitle, wantBody string }{
		{"every space", all + "Başlık" + all, all + "İkinci kat" + all, "Başlık", "İkinci kat"},
		{"inner text kept", "Title", "Satır 1\n\nSatır 2", "Title", "Satır 1\n\nSatır 2"},
		{"other characters kept", "Title", "\u200bmetin\ufeff", "Title", "\u200bmetin\ufeff"},
		{"only spaces", "Title", " \n\t\u3000", "Title", ""},
		{"leading space before the limit", "Title", "\n \u00a0" + long + "ab", "Title", long + "ab"},
		{"newline before the cut", "Title", long + "\n12", "Title", long + "…"},
		{"wide space before the cut", "Title", long + "\u2003\n12" + all, "Title", long + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := f
			f.t = t
			var notification uuid.UUID
			if err := f.db.Conn.QueryRow(t.Context(), `WITH n AS (
					INSERT INTO notifications (type, sent_by, idempotency_key, request_sha256, source_kind, source_ref)
					VALUES ('event.message', 'core', gen_random_uuid()::text, 'x', 'event', $1) RETURNING id, type
				)
				INSERT INTO inbox_items (user_id, notification_id, notification_type, title, summary, expires_at)
				SELECT $2, n.id, n.type, $3, $4, now() + interval '1 day' FROM n
				RETURNING notification_id`, eventUUID, f.user, tc.title, tc.summary).Scan(&notification); err != nil {
				t.Fatal(err)
			}
			reached, err := f.db.InsertPushDeliveries(t.Context(), database.InsertPushDeliveriesParams{
				UserIds: []uuid.UUID{f.user}, DeliveryMode: string(On), NotificationID: notification,
			})
			if err != nil || reached != 1 {
				t.Fatalf("want one delivery: %v", err)
			}
			f.expect(`SELECT title = $2 AND body = $3 FROM push_deliveries WHERE notification_id = $1`,
				notification, tc.wantTitle, tc.wantBody)
		})
	}
}
