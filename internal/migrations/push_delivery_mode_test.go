package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const pushDeliveryMode = uint(20261225110000)

func TestPushDeliveryModeMigration(t *testing.T) {
	db := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, db.URL)
	migrate := func(version uint) {
		t.Helper()
		if err := runner.Migrate(version); err != nil {
			t.Fatalf("migrate to %d: %v", version, err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(query string, args ...any) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, query, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("want a check violation for %s %v, got %v", query, args, err)
		}
	}
	check := func(total, unknown, validation, sending int) {
		t.Helper()
		var got [4]int
		err := db.Pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE delivery_mode IS NULL),
			count(*) FILTER (WHERE delivery_mode = 'validate'), count(*) FILTER (WHERE delivery_mode = 'on')
			FROM push_deliveries`).Scan(&got[0], &got[1], &got[2], &got[3])
		if want := [4]int{total, unknown, validation, sending}; err != nil || got != want {
			t.Fatalf("deliveries [all unknown validate on] %v %v, want %v", got, err, want)
		}
	}

	migrate(pushDeliveries)
	exec(`INSERT INTO notification_types (key, default_channels) VALUES ('event.updated', '{inbox,push}');
		INSERT INTO notifications (type, sent_by, idempotency_key, request_sha256)
		SELECT 'event.updated', 'core', n::text, 'x' FROM generate_series(1, 5) n;
		INSERT INTO device_registrations (id, user_id, app, platform, token_kind, token, os_permission)
		VALUES (gen_random_uuid(), gen_random_uuid(), 'skyapp', 'ios', 'fid', 't', 'granted')`)
	const oldWriter = `INSERT INTO push_deliveries (notification_id, device_id, user_id, title, body, data, expires_at)
		SELECT n.id, d.id, d.user_id, 'x', '', '{}', now() + interval '3 days'
		FROM notifications n CROSS JOIN device_registrations d WHERE n.idempotency_key = $1`
	exec(oldWriter, "1")
	migrate(pushDeliveryMode)
	exec(oldWriter, "2")
	check(2, 2, 0, 0)
	const newWriter = `INSERT INTO push_deliveries (notification_id, device_id, user_id, title, body, data, expires_at, delivery_mode)
		SELECT n.id, d.id, d.user_id, 'x', '', '{}', now() + interval '3 days', $2
		FROM notifications n CROSS JOIN device_registrations d WHERE n.idempotency_key = $1`
	for _, mode := range []string{"", "off", "ON", "other"} {
		refuse(newWriter, "3", mode)
	}
	exec(newWriter, "3", "validate")
	exec(newWriter, "4", "on")
	refuse(`UPDATE push_deliveries SET delivery_mode = 'on' WHERE delivery_mode IS NULL`)
	refuse(`UPDATE push_deliveries SET delivery_mode = 'on' WHERE delivery_mode = 'validate'`)
	refuse(`UPDATE push_deliveries SET delivery_mode = 'validate' WHERE delivery_mode = 'on'`)
	refuse(`UPDATE push_deliveries SET delivery_mode = NULL WHERE delivery_mode = 'on'`)
	refuse(`UPDATE push_deliveries SET status = 'sent', done_at = now() WHERE delivery_mode = 'validate'`)
	refuse(`UPDATE push_deliveries SET status = 'validated', done_at = now() WHERE delivery_mode = 'on'`)
	exec(`UPDATE push_deliveries SET attempts = attempts + 1, delivery_mode = delivery_mode`)
	check(4, 2, 1, 1)

	// Down keeps the queue. Up again cannot infer what any row meant.
	migrate(pushDeliveries)
	exec(oldWriter, "5")
	migrate(pushDeliveryMode)
	check(5, 5, 0, 0)
}
