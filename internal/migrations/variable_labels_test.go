package migrations_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

// The variable label migration, and the one before it.
const (
	variableLabels       = uint(20261202210000)
	beforeVariableLabels = recordUnmaskedContentViews
)

// Templates written before labels get two empty sets, every row otherwise as
// it was; the sets hold only well-formed labels; down takes them away and
// leaves every row as it was.
func TestVariableLabelMigrationStartsEveryTemplateWithNoLabels(t *testing.T) {
	database := testpostgres.StartDatabase(t)
	ctx := context.Background()

	runner := migrationRunner(t, database.URL)
	if err := runner.Migrate(beforeVariableLabels); err != nil {
		t.Fatalf("migrate to %d: %v", beforeVariableLabels, err)
	}
	for _, existing := range existingTemplates {
		if _, err := database.Pool.Exec(ctx, `
			INSERT INTO templates (name, key, system, subject, html_content, plain_text_content, react_email_content)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
		`, existing.name, existing.key, existing.system, existing.subject, existing.html, existing.plainText, existing.react); err != nil {
			t.Fatalf("insert %s: %v", existing.name, err)
		}
	}
	rowsBefore := templateRows(t, database)

	if err := runner.Migrate(variableLabels); err != nil {
		t.Fatalf("up: %v", err)
	}
	var empty, total int
	if err := database.Pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE seed_variable_labels = '[]' AND operator_variable_labels = '[]'), count(*)
		FROM templates`).Scan(&empty, &total); err != nil {
		t.Fatal(err)
	}
	if total != len(existingTemplates) || empty != total {
		t.Fatalf("templates with no labels = %d of %d, want all %d", empty, total, len(existingTemplates))
	}
	if rows := templateRowsWithout(t, database, "seed_variable_labels", "operator_variable_labels"); !equalRows(rows, rowsBefore) {
		t.Fatalf("the migration changed template rows:\nbefore %v\nafter  %v", rowsBefore, rows)
	}

	for statement, violated := range map[string]string{
		`UPDATE templates SET seed_variable_labels = '{"name":"link","label":"Bağlantı"}'`:                                            "templates_seed_variable_labels_valid",
		`UPDATE templates SET seed_variable_labels = '["link"]'`:                                                                      "templates_seed_variable_labels_valid",
		`UPDATE templates SET seed_variable_labels = '[{"name":"1link","label":"Bağlantı"}]'`:                                         "templates_seed_variable_labels_valid",
		`UPDATE templates SET seed_variable_labels = '[{"name":"link"}]'`:                                                             "templates_seed_variable_labels_valid",
		`UPDATE templates SET seed_variable_labels = '[{"name":"link","label":"  "}]'`:                                                "templates_seed_variable_labels_valid",
		`UPDATE templates SET seed_variable_labels = '[{"name":"link","label":"Bağlantı","description":3}]'`:                          "templates_seed_variable_labels_valid",
		`UPDATE templates SET operator_variable_labels = '[{"name":"link","label":"A"},{"name":"link","label":"B"}]'`:                 "templates_operator_variable_labels_valid",
		`UPDATE templates SET operator_variable_labels = jsonb_build_array(jsonb_build_object('name','link','label',repeat('ş',81)))`: "templates_operator_variable_labels_valid",
	} {
		_, err := database.Pool.Exec(ctx, statement)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != violated {
			t.Errorf("%s: err = %v, want a violation of %s", statement, err, violated)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		UPDATE templates
		SET seed_variable_labels     = '[{"name":"link","label":"Bağlantı","description":"Parola sıfırlama bağlantısı."},{"name":"VerifyURL","label":"Doğrulama bağlantısı","description":null}]',
		    operator_variable_labels = jsonb_build_array(jsonb_build_object('name','link','label',repeat('ş',80)))`); err != nil {
		t.Fatalf("well-formed labels refused: %v", err)
	}

	if err := runner.Migrate(beforeVariableLabels); err != nil {
		t.Fatalf("down: %v", err)
	}
	for _, leftover := range []string{
		`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'templates' AND column_name LIKE '%variable_labels')`,
		`SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'variable_labels_valid')`,
	} {
		var exists bool
		if err := database.Pool.QueryRow(ctx, leftover).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Errorf("down left behind: %s", leftover)
		}
	}
	if rows := templateRows(t, database); !equalRows(rows, rowsBefore) {
		t.Fatalf("down changed template rows:\nbefore %v\nafter  %v", rowsBefore, rows)
	}

	if err := runner.Migrate(variableLabels); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
