package handlers

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// variableLabelsApp is templateVersionsApp with the operator's label routes.
func variableLabelsApp(t *testing.T, db *database.Store) *fiber.App {
	t.Helper()
	app := templateVersionsApp(t, db)
	templates := NewTemplateHandler(db)
	app.Put("/templates/:id/variable-labels/:name", templates.SetVariableLabel)
	app.Delete("/templates/:id/variable-labels/:name", templates.RemoveVariableLabel)
	return app
}

// servedLabels is a template answer's variable_labels, as the panel reads them.
func servedLabels(t *testing.T, body []byte) []VariableLabel {
	t.Helper()
	assertTemplateShape(t, body)
	var template struct {
		VariableLabels []VariableLabel `json:"variable_labels"`
	}
	if err := json.Unmarshal(body, &template); err != nil {
		t.Fatalf("template %s: %v", body, err)
	}
	return template.VariableLabels
}

func labelsNow(t *testing.T, app *fiber.App, id uuid.UUID) []VariableLabel {
	t.Helper()
	response, body := sendJSON(t, app, fiber.MethodGet, "/templates/"+id.String(), nil)
	if response.StatusCode != fiber.StatusOK {
		t.Fatalf("GET template = %d %s", response.StatusCode, body)
	}
	return servedLabels(t, body)
}

func assertLabels(t *testing.T, got []VariableLabel, want ...VariableLabel) {
	t.Helper()
	if want == nil {
		want = []VariableLabel{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("variable_labels = %+v, want %+v", got, want)
	}
}

// welcomeSeedWithLabels is core.welcome as seededTemplate seeds it, with labels.
func welcomeSeedWithLabels(key string, labels any) map[string]any {
	payload := map[string]any{
		"name": "Hoş Geldin", "subject": "SKY LAB'e hoş geldin",
		"html_content": "<p>Hoş geldin {{.FullName}}</p>", "plain_text_content": "Hoş geldin {{.FullName}}",
		"react_email_content": seedPointerComment(key), "system": true,
	}
	if labels != nil {
		payload["variable_labels"] = labels
	}
	return payload
}

func setLabel(t *testing.T, app *fiber.App, id uuid.UUID, name string, body map[string]any) (int, []byte) {
	t.Helper()
	response, raw := sendJSON(t, app, fiber.MethodPut, "/templates/"+id.String()+"/variable-labels/"+name, body)
	return response.StatusCode, raw
}

// The Template seed writes the repo's labels, trimmed, sorted and each name
// once; a seed that leaves them out keeps them, and [] clears them. An
// operator's label wins over the seed's of the same name whatever the seed
// sends later, and removing it brings the seed's back. Labels belong to the
// template: writing them records no version.
func TestVariableLabelsFromTheSeedAndTheOperator(t *testing.T) {
	db := lifecycleHandlerStore(t)
	app := variableLabelsApp(t, db)
	const key = "core.welcome"

	response, seeded, body := seedAs(t, app, key, welcomeSeedWithLabels(key, []map[string]any{
		{"name": "FullName", "label": "Ad soyad"},
		{"name": "EventUrl", "label": "  Etkinlik bağlantısı ", "description": "Etkinliğin sayfası."},
		{"name": "EventUrl", "label": "İkinci"},
	}), false)
	if response.StatusCode != fiber.StatusOK {
		t.Fatalf("seed = %d %s", response.StatusCode, body)
	}
	about := "Etkinliğin sayfası."
	eventURL := VariableLabel{Name: "EventUrl", Label: "Etkinlik bağlantısı", Description: &about, Source: "seed"}
	assertLabels(t, servedLabels(t, body), eventURL, VariableLabel{Name: "FullName", Label: "Ad soyad", Source: "seed"})

	// A seed from before labels keeps them.
	if response, _, body := seedAs(t, app, key, welcomeSeedWithLabels(key, nil), false); response.StatusCode != fiber.StatusOK {
		t.Fatalf("seed without labels = %d %s", response.StatusCode, body)
	}
	assertLabels(t, labelsNow(t, app, seeded.ID), eventURL, VariableLabel{Name: "FullName", Label: "Ad soyad", Source: "seed"})

	// The operator's label, with a blank description that is none.
	status, body := setLabel(t, app, seeded.ID, "FullName", map[string]any{"label": "Kişinin adı", "description": "  "})
	if status != fiber.StatusOK {
		t.Fatalf("PUT label = %d %s", status, body)
	}
	assertLabels(t, servedLabels(t, body), eventURL, VariableLabel{Name: "FullName", Label: "Kişinin adı", Source: "operator"})
	// One for a variable the seed does not label, which the body need not reference.
	if status, body = setLabel(t, app, seeded.ID, "CtaUrl", map[string]any{"label": "Buton bağlantısı"}); status != fiber.StatusOK {
		t.Fatalf("PUT label = %d %s", status, body)
	}

	// An operator's draft is newer than the last seed, so a seed that changes
	// the content is refused; one that changes only the labels records no
	// version and goes through, and the operator's label still wins.
	draftResponse, _, draftBody := saveDraft(t, app, seeded.ID, map[string]any{
		"subject": "Taslak", "main_mode": "html", "html_source": "<p>Taslak {{.FullName}}</p>",
		"html_content": "<p>Taslak {{.FullName}}</p>", "plain_text_content": "Taslak {{.FullName}}",
		"base_version_id": seeded.PublishedVersionID,
	})
	if draftResponse.StatusCode != fiber.StatusCreated {
		t.Fatalf("draft = %d %s", draftResponse.StatusCode, draftBody)
	}
	versionsBefore, _ := storedVersions(t, db, seeded.ID)
	response, _, body = seedAs(t, app, key, welcomeSeedWithLabels(key, []map[string]any{
		{"name": "FullName", "label": "Alıcının adı"},
		{"name": "EventUrl", "label": "Etkinlik bağlantısı", "description": "Etkinliğin sayfası."},
	}), false)
	if response.StatusCode != fiber.StatusOK {
		t.Fatalf("seed changing only the labels = %d %s, want 200", response.StatusCode, body)
	}
	if versions, _ := storedVersions(t, db, seeded.ID); len(versions) != len(versionsBefore) {
		t.Fatalf("labels recorded a version: %d versions, want %d", len(versions), len(versionsBefore))
	}
	ctaURL := VariableLabel{Name: "CtaUrl", Label: "Buton bağlantısı", Source: "operator"}
	assertLabels(t, labelsNow(t, app, seeded.ID), ctaURL, eventURL, VariableLabel{Name: "FullName", Label: "Kişinin adı", Source: "operator"})

	// Removing the operator's label brings the seed's back; removing one that
	// is not there changes nothing.
	for range 2 {
		response, body = sendJSON(t, app, fiber.MethodDelete, "/templates/"+seeded.ID.String()+"/variable-labels/FullName", nil)
		if response.StatusCode != fiber.StatusOK {
			t.Fatalf("DELETE label = %d %s", response.StatusCode, body)
		}
		assertLabels(t, servedLabels(t, body), ctaURL, eventURL, VariableLabel{Name: "FullName", Label: "Alıcının adı", Source: "seed"})
	}

	// [] clears the seed's labels; the operator's stay.
	if response, _, body := seedAs(t, app, key, welcomeSeedWithLabels(key, []any{}), false); response.StatusCode != fiber.StatusOK {
		t.Fatalf("seed with no labels = %d %s", response.StatusCode, body)
	}
	assertLabels(t, labelsNow(t, app, seeded.ID), ctaURL)
	if versions, _ := storedVersions(t, db, seeded.ID); len(versions) != len(versionsBefore) {
		t.Fatalf("labels recorded a version: %d versions, want %d", len(versions), len(versionsBefore))
	}
}

// A label is a name and some text: a blank or long one, or one for what is no
// variable name, is refused and nothing is written.
func TestAVariableLabelIsRefusedWhenItIsNoLabel(t *testing.T) {
	db := lifecycleHandlerStore(t)
	app := variableLabelsApp(t, db)
	const key = "core.welcome"
	seeded := seededTemplate(t, app, key)

	long := make([]rune, 81)
	for i := range long {
		long[i] = 'ş'
	}
	for _, refused := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"FullName", map[string]any{"label": "   "}, fiber.StatusBadRequest, "validation.error"},
		{"FullName", map[string]any{}, fiber.StatusBadRequest, "validation.error"},
		{"FullName", map[string]any{"label": string(long)}, fiber.StatusBadRequest, "validation.error"},
		{"1Name", map[string]any{"label": "Ad"}, fiber.StatusBadRequest, "template.invalid_variable_name"},
	} {
		status, body := setLabel(t, app, seeded.ID, refused.name, refused.body)
		if status != refused.status || refusalOf(t, body).Code != refused.code {
			t.Fatalf("PUT %s %v = %d %s, want %d %s", refused.name, refused.body, status, body, refused.status, refused.code)
		}
	}
	if status, body := setLabel(t, app, uuid.New(), "FullName", map[string]any{"label": "Ad"}); status != fiber.StatusNotFound {
		t.Fatalf("PUT on no template = %d %s, want 404", status, body)
	}

	for _, labels := range [][]map[string]any{
		{{"name": "FullName", "label": " "}},
		{{"name": "Full Name", "label": "Ad"}},
		{{"label": "Ad"}},
	} {
		response, _, body := seedAs(t, app, key, welcomeSeedWithLabels(key, labels), false)
		if response.StatusCode != fiber.StatusBadRequest {
			t.Fatalf("seed with labels %v = %d %s, want 400", labels, response.StatusCode, body)
		}
	}
	assertLabels(t, labelsNow(t, app, seeded.ID))
}

// A seed that would change the content of a template an operator changed is
// refused whole: its labels are not written either, until it goes through.
func TestARefusedSeedWritesNoLabels(t *testing.T) {
	db := lifecycleHandlerStore(t)
	app := variableLabelsApp(t, db)
	const key = "core.welcome"
	seeded := seededTemplate(t, app, key)

	response, _, body := saveDraft(t, app, seeded.ID, map[string]any{
		"subject": "Taslak", "main_mode": "html", "html_source": "<p>Taslak {{.FullName}}</p>",
		"html_content": "<p>Taslak {{.FullName}}</p>", "plain_text_content": "Taslak {{.FullName}}",
		"base_version_id": seeded.PublishedVersionID,
	})
	if response.StatusCode != fiber.StatusCreated {
		t.Fatalf("draft = %d %s", response.StatusCode, body)
	}
	payload := welcomeSeedWithLabels(key, []map[string]any{{"name": "FullName", "label": "Alıcının adı"}})
	payload["html_content"] = "<p>Yeni hoş geldin {{.FullName}}</p>"
	refusedSeed(t, app, key, payload)
	assertLabels(t, labelsNow(t, app, seeded.ID))

	if response, _, body := seedAs(t, app, key, payload, true); response.StatusCode != fiber.StatusOK {
		t.Fatalf("forced seed = %d %s", response.StatusCode, body)
	}
	assertLabels(t, labelsNow(t, app, seeded.ID), VariableLabel{Name: "FullName", Label: "Alıcının adı", Source: "seed"})
}

// Operators write at most 100 labels on a template; rewriting one they have
// is no new one.
func TestOperatorsWriteAtMostAHundredLabels(t *testing.T) {
	db := lifecycleHandlerStore(t)
	app := variableLabelsApp(t, db)
	seeded := seededTemplate(t, app, "core.welcome")

	if _, err := db.Conn.Exec(context.Background(), `
		UPDATE templates
		SET operator_variable_labels = (SELECT jsonb_agg(jsonb_build_object('name', 'V' || lpad(n::text, 3, '0'), 'label', 'Ad', 'description', NULL)
		                                                 ORDER BY 'V' || lpad(n::text, 3, '0'))
		                                FROM generate_series(1, 100) AS n)
		WHERE id = $1`, seeded.ID); err != nil {
		t.Fatal(err)
	}
	if status, body := setLabel(t, app, seeded.ID, "V001", map[string]any{"label": "Yeni ad"}); status != fiber.StatusOK {
		t.Fatalf("rewriting one of 100 = %d %s, want 200", status, body)
	}
	status, body := setLabel(t, app, seeded.ID, "FullName", map[string]any{"label": "Alıcının adı"})
	if status != fiber.StatusBadRequest || refusalOf(t, body).Code != "validation.error" {
		t.Fatalf("a 101st label = %d %s, want 400 validation.error", status, body)
	}
	if got := len(labelsNow(t, app, seeded.ID)); got != 100 {
		t.Fatalf("labels after the refused 101st = %d, want 100", got)
	}
}
