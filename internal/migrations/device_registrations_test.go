package migrations_test

import (
	"context"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	beforeDeviceRegistrations = uint(20261206200000)
	deviceRegistrations       = uint(20261219024500)
)

// Up adds the table, a token once per app and only the values the API knows;
// down takes it out, and up runs again.
func TestDeviceRegistrationsMigration(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()
	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(deviceRegistrations); err != nil {
		t.Fatalf("up: %v", err)
	}
	const insert = `INSERT INTO device_registrations (id, user_id, app, platform, token_kind, token, os_permission) VALUES (gen_random_uuid(), gen_random_uuid(), `
	if _, err := database.Pool.Exec(ctx, insert+`'skyapp', 'ios', 'fid', 't1', 'granted')`); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{
		`'skyapp', 'android', 'fcm_token', 't1', 'denied')`,
		`'baska', 'ios', 'fid', 't2', 'granted')`,
		`'skyapp', 'web', 'fid', 't2', 'granted')`,
		`'skyapp', 'ios', 'apns', 't2', 'granted')`,
		`'skyapp', 'ios', 'fid', '', 'granted')`,
		`'skyapp', 'ios', 'fid', 't2', 'maybe')`,
	} {
		if _, err := database.Pool.Exec(ctx, insert+refused); err == nil {
			t.Errorf("accepted: %s", refused)
		}
	}
	if err := runner.Migrate(beforeDeviceRegistrations); err != nil {
		t.Fatalf("down: %v", err)
	}
	var exists bool
	if err := database.Pool.QueryRow(ctx, `SELECT to_regclass('device_registrations') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("table after down: %v %v", exists, err)
	}
	if err := runner.Migrate(deviceRegistrations); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
