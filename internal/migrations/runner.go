package migrations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skykit-go/pgmigrate"
	dbmigrations "github.com/skylab-kulubu/skynotify-backend/db/migrations"
)

const LegacyBaselineVersion = uint(20260919180000)

// LockName names the session advisory lock (hashtextextended(LockName, 0))
// a process holds from before it reads the migration version until it is
// through. golang-migrate's own lock covers only applying; without this one a
// task starting while another migrates reads the version golang-migrate has
// marked dirty for the migration in progress, or an empty database the other
// is filling, and refuses to start.
const LockName = "skynotify-backend migrations"

// LockWait bounds the wait for another process's migrations. Past it Run
// fails and the task restarts (a migration that long needs a longer health
// check start period, docs/health-and-shutdown.md).
const LockWait = pgmigrate.DefaultLockWait

// Run applies the embedded migrations to databaseURL and returns the version
// it is at (skykit-go's pgmigrate: the lock, then golang-migrate). It holds
// LockName throughout, waiting up to LockWait (or until ctx ends) for a
// process that holds it; once it holds the lock it is not cut off by ctx, so
// a migration is never left half done by a stop signal.
//
// A database newer than this build (the previous image after a rollback, on
// the schema the release left; migrations are expand-contract) is left as it
// is: Run logs a warning with both versions and returns the database's. A
// dirty version stops startup, as does one below this build's newest that it
// does not have.
func Run(ctx context.Context, databaseURL string, baselineVersion uint) (uint, error) {
	result, err := pgmigrate.Run(ctx, pgmigrate.Options{
		DatabaseURL:      databaseURL,
		Migrations:       dbmigrations.Files,
		LockName:         LockName,
		LockWait:         LockWait,
		BaselineVersion:  baselineVersion,
		ValidateBaseline: validateLegacyBaseline,
	})
	switch {
	case errors.Is(err, pgmigrate.ErrUnversionedSchema):
		return 0, errors.New("database contains an unversioned schema; set DATABASE_MIGRATIONS_BASELINE_VERSION after verifying it")
	case errors.Is(err, pgmigrate.ErrBaselineOnEmptyDatabase):
		return 0, errors.New("DATABASE_MIGRATIONS_BASELINE_VERSION cannot be used with an empty database")
	case err != nil:
		return 0, err
	}
	if result.Ahead {
		log.Warn().Uint("version", result.Version).Uint("embedded_version", result.Latest).
			Msg("database schema is newer than this build's migrations: starting without migrating")
	}
	return result.Version, nil
}

func validateLegacyBaseline(ctx context.Context, conn *pgx.Conn, version uint) error {
	if version != LegacyBaselineVersion {
		return fmt.Errorf("legacy baseline version %d is unsupported", version)
	}

	var schemaMatches bool
	if err := conn.QueryRow(ctx, `
		WITH expected_tables(name) AS (
			VALUES
				('templates'),
				('mailing_lists'),
				('recipients'),
				('mailing_list_recipients'),
				('mail_tasks'),
				('mail_queue')
		),
		expected_columns(table_name, column_name) AS (
			VALUES
				('templates', 'subject'),
				('templates', 'archived_at'),
				('templates', 'archived_by'),
				('mailing_lists', 'archived_at'),
				('mailing_lists', 'archived_by'),
				('mail_tasks', 'body_variables'),
				('mail_queue', 'status')
		),
		expected_indexes(name) AS (
			VALUES
				('idx_mail_queue_task_id'),
				('idx_mail_queue_active_jobs'),
				('idx_templates_current_created_at'),
				('idx_templates_archived_at'),
				('idx_mailing_lists_current_created_at'),
				('idx_mailing_lists_archived_at')
		)
		SELECT
			NOT EXISTS (
				SELECT 1 FROM expected_tables expected
				WHERE NOT EXISTS (
					SELECT 1 FROM information_schema.tables actual
					WHERE actual.table_schema = 'public'
					  AND actual.table_name = expected.name
				)
			)
			AND NOT EXISTS (
				SELECT 1 FROM expected_columns expected
				WHERE NOT EXISTS (
					SELECT 1 FROM information_schema.columns actual
					WHERE actual.table_schema = 'public'
					  AND actual.table_name = expected.table_name
					  AND actual.column_name = expected.column_name
				)
			)
			AND NOT EXISTS (
				SELECT 1 FROM expected_indexes expected
				WHERE NOT EXISTS (
					SELECT 1 FROM pg_indexes actual
					WHERE actual.schemaname = 'public'
					  AND actual.indexname = expected.name
				)
			)
			AND NOT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = 'applications'
			)
			AND NOT EXISTS (
				SELECT 1 FROM information_schema.table_constraints
				WHERE constraint_schema = 'public'
				  AND table_name = 'mail_tasks'
				  AND constraint_name = 'mail_tasks_mail_list_id_fkey'
			)
	`).Scan(&schemaMatches); err != nil {
		return fmt.Errorf("validate legacy schema for baseline %d: %w", version, err)
	}
	if !schemaMatches {
		return fmt.Errorf("existing database schema does not match verified baseline %d", version)
	}
	return nil
}
