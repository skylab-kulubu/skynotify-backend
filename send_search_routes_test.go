package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
)

const (
	searchOperator = "31ef736f-72da-4a40-8791-d523199cf9f0"
	searchOther    = "8a3c1d52-0b7e-4c41-9f0e-2d6a8e5b7c90"

	searchPanelTemplate  = "61000000-0000-4000-8000-000000000001"
	searchSystemTemplate = "61000000-0000-4000-8000-000000000002"
	searchNewsTemplate   = "61000000-0000-4000-8000-000000000003"
	searchList           = "62000000-0000-4000-8000-000000000001"
	searchOtherList      = "62000000-0000-4000-8000-000000000002"

	// A: Tüm üyeler, 12 tracked, 3 likely opened (0.25). B: a person's
	// mail to Ayşe alone, in the system lane, tracked and opened (1.0). C: a
	// login code from before sent_by_service (system by its lane). D: two
	// people, one cancelled (skipped) and one refused. E: an approved send,
	// its tracking rolled up (5 of 10, 0.5). F: core's ops.send-failed
	// notification, in the bulk lane. G: a service's single mail
	// (sent_by_service), in the bulk lane. N: a News send (club.news, a
	// System template; purpose duyuru).
	searchSendA = "63000000-0000-4000-8000-00000000000a"
	searchSendB = "63000000-0000-4000-8000-00000000000b"
	searchSendC = "63000000-0000-4000-8000-00000000000c"
	searchSendD = "63000000-0000-4000-8000-00000000000d"
	searchSendE = "63000000-0000-4000-8000-00000000000e"
	searchSendF = "63000000-0000-4000-8000-00000000000f"
	searchSendG = "63000000-0000-4000-8000-000000000010"
	searchSendN = "63000000-0000-4000-8000-000000000011"
)

// sendLetter names the fixture's sends by letter.
var sendLetter = map[string]string{
	searchSendA: "A", searchSendB: "B", searchSendC: "C", searchSendD: "D",
	searchSendE: "E", searchSendF: "F", searchSendG: "G", searchSendN: "N",
}

// searchApp serves the send list, a send's recipients and the templates over
// five sends; the caller's roles are the X-Test-Roles header, comma
// separated.
func searchApp(t *testing.T) (*fiber.App, *database.Store) {
	t.Helper()
	postgres := testpostgres.StartMigrated(t)
	ctx := context.Background()
	for _, sql := range []string{
		`INSERT INTO templates (id, key, name, subject, html_content, plain_text_content, react_email_content, system) VALUES
		    ('` + searchPanelTemplate + `', 'panel.duyuru', 'Duyuru şablonu', 'Bahar şenliği', '<p>x</p>', 'x', '', false),
		    ('` + searchSystemTemplate + `', 'keycloak.login-code', 'Giriş kodu', 'Kodunuz', '<p>x</p>', 'x', '', true),
		    ('` + searchNewsTemplate + `', 'club.news', 'Kulüp haberi', 'Haber', '<p>x</p>', 'x', '', true)`,
		`INSERT INTO mailing_lists (id, name, description) VALUES
		    ('` + searchList + `', 'Tüm üyeler', 'Kulübün bütün üyeleri'),
		    ('` + searchOtherList + `', 'Kayıt_2026', '%100 katılım')`,
		`INSERT INTO notification_types (key, lane) VALUES ('ops.send-failed', 'bulk')`,
		`INSERT INTO notifications (id, type, sent_by, idempotency_key, request_sha256) VALUES
		    ('64000000-0000-4000-8000-000000000001', 'ops.send-failed', 'core-service', 'k1', repeat('a', 64))`,
		`INSERT INTO mail_tasks (id, sent_by, template_id, mail_list_id, body_variables, created_at, tracking_requested, sent_by_service, notification_id) VALUES
		    ('` + searchSendA + `', '` + searchOperator + `', '` + searchPanelTemplate + `', '` + searchList + `', '{}', '2026-11-01 10:00+03', true, NULL, NULL),
		    ('` + searchSendB + `', '` + searchOther + `', '` + searchPanelTemplate + `', NULL, '{}', '2026-11-10 10:00+03', true, false, NULL),
		    ('` + searchSendC + `', 'keycloak-service', '` + searchSystemTemplate + `', NULL, '{}', '2026-11-20 10:00+03', false, NULL, NULL),
		    ('` + searchSendD + `', '` + searchOperator + `', '` + searchPanelTemplate + `', NULL, '{}', '2026-11-15 23:30+03', false, NULL, NULL),
		    ('` + searchSendE + `', '` + searchOperator + `', '` + searchPanelTemplate + `', NULL, '{}', '2026-11-05 10:00+03', true, NULL, NULL),
		    ('` + searchSendF + `', 'core-service', '` + searchPanelTemplate + `', NULL, '{}', '2026-11-18 10:00+03', false, NULL, '64000000-0000-4000-8000-000000000001'),
		    ('` + searchSendG + `', 'core-service', '` + searchPanelTemplate + `', NULL, '{}', '2026-11-03 10:00+03', false, true, NULL)`,
		`INSERT INTO mail_tasks (id, sent_by, template_id, body_variables, created_at, purpose, category,
		                        source_kind, source_ref, source_version, source_snapshot, source_audience) VALUES
		    ('` + searchSendN + `', '` + searchOperator + `', '` + searchNewsTemplate + `', '{}', '2026-11-12 10:00+03', 'duyuru', 'club:haber',
		     'news', 'news:bahar', 1, '{}', 'members')`,
		// A: 12 list recipients in the bulk lane, tracked, sent yesterday.
		`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, sent_at, tracking_token)
		 SELECT '` + searchSendA + `', 'Üye ' || n, 'uye' || n || '@ornek.example.net', 'Bahar şenliği', 'G', 'sent', 0,
		        now() - interval '1 day', decode(md5(n::text), 'hex')
		 FROM generate_series(1, 12) AS n`,
		`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, sent_at, tracking_token) VALUES
		    ('` + searchSendB + `', 'Ayşe Yılmaz', 'ayse@ornek.example.net', 'Bahar şenliği', 'G', 'sent', 1, now() - interval '1 day', decode(md5('b'), 'hex')),
		    ('` + searchSendC + `', 'Mehmet Kaya', 'mehmet@ornek.example.net', 'Kodunuz', 'G', 'sent', 1, now() - interval '1 day', NULL)`,
		`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, priority) VALUES
		    ('` + searchSendD + `', 'Zeynep Ak', 'zeynep@ornek.example.net', '', '', 'failed', 'cancelled', 0),
		    ('` + searchSendD + `', 'Ali Can', 'ali@uzak.example.net', '', '', 'failed', 'smtp: RCPT TO 550 5.1.1', 0),
		    ('` + searchSendE + `', 'Ece Su', 'ece@ornek.example.net', 'Bahar şenliği', 'G', 'sent', NULL, 0),
		    ('` + searchSendF + `', 'Operasyon', 'ops@ornek.example.net', '', '', 'pending', NULL, 0),
		    ('` + searchSendG + `', 'Bilet Sahibi', 'bilet@ornek.example.net', '', '', 'pending', NULL, 0),
		    ('` + searchSendN + `', 'Haber Okuru', 'haber@ornek.example.net', 'Haber', 'G', 'sent', NULL, 0)`,
		// Three of A's people likely opened; a fourth only through a proxy.
		`INSERT INTO mail_tracking_events (queue_id, task_id, kind, source_class, automated_likely, classifier_version)
		 SELECT q.id, q.task_id, 'open', CASE WHEN q.recipient_email LIKE 'uye4@%' THEN 'apple_proxy_likely' ELSE 'mail_client' END,
		        q.recipient_email LIKE 'uye4@%', 1
		 FROM mail_queue q
		 WHERE q.task_id = '` + searchSendA + `' AND q.recipient_email ~ '^uye[1-4]@'`,
		`INSERT INTO mail_tracking_events (queue_id, task_id, kind, source_class, automated_likely, classifier_version)
		 SELECT q.id, q.task_id, 'open', 'mail_client', false, 1 FROM mail_queue q WHERE q.task_id = '` + searchSendB + `'`,
		`UPDATE mail_tasks SET tracking_closed_at = now() WHERE id = '` + searchSendE + `'`,
		`INSERT INTO mail_task_tracking_totals (task_id, tracked_recipients, unique_opens, unique_likely_human_opens, unique_clickers)
		 VALUES ('` + searchSendE + `', 10, 6, 5, 1)`,
	} {
		if _, err := postgres.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	// E is an approved send: Fatma Demir's request. Its version and people
	// are left out, so the deferred checks are off for the insert.
	tx, err := postgres.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, sql := range []string{
		`SET LOCAL session_replication_role = replica`,
		`WITH approval AS (
		     INSERT INTO mail_approvals (submitter_sub, submitter_name, template_id, template_version_id, body_variables,
		                                 created_at, submitted_at, deadline_at, updated_at, state)
		     VALUES ('` + searchOperator + `', 'Fatma Demir', '` + searchPanelTemplate + `', gen_random_uuid(), '{}',
		             now(), now(), now() + interval '7 days', now(), 'approved')
		     RETURNING id)
		 INSERT INTO mail_approval_tasks (approval_id, position, task_id) SELECT id, 1, '` + searchSendE + `' FROM approval`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	store := database.NewStore(postgres.Pool)
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	api := app.Group("/v1")
	api.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", searchOperator)
		c.Locals("roles", strings.Split(c.Get("X-Test-Roles"), ","))
		return c.Next()
	})
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerMailTaskRoutes(api, auth, handlers.NewMailHandler(store, idleMailer{}, noGroups{}))
	registerTemplateRoutes(api, auth, handlers.NewTemplateHandler(store))
	// The list and request lists, as main.go routes them, without their
	// role checks: the search is what is tested here.
	api.Get("/mailing_lists", handlers.NewListHandler(store, noGroups{}).GetLists)
	api.Get("/mail_approvals", handlers.NewMailApprovalHandler(store, nil, noGroups{}, handlers.MailApprovalOptions{}).List)
	return app, store
}

const searchReader = "skynotify:mails:read,skynotify:templates:read"

func searchGet(t *testing.T, app *fiber.App, roles, target string) (int, string, string) {
	t.Helper()
	request := httptest.NewRequest("GET", target, nil)
	request.Header.Set("X-Test-Roles", roles)
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body), response.Header.Get("X-Total-Count")
}

type searchedSend struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

func letters(t *testing.T, raw string) string {
	t.Helper()
	var sends []searchedSend
	if err := json.Unmarshal([]byte(raw), &sends); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	var out strings.Builder
	for _, s := range sends {
		letter, ok := sendLetter[s.ID]
		if !ok {
			t.Fatalf("unknown send %s", s.ID)
		}
		out.WriteString(letter)
	}
	return out.String()
}

func TestSendListSearchFiltersAndSorts(t *testing.T) {
	app, _ := searchApp(t)

	for _, tc := range []struct {
		query string
		want  string
	}{
		{"", "CFDNBEGA"},
		{"?q=%C3%BCyeler", "A"},          // the list's name
		{"?q=T%C3%9CM+%C3%9CYELER", "A"}, // Turkish capitals
		{"?q=PANEL.DUYURU", "FDBEGA"},    // the template's key, any case
		{"?q=bahar", "FDBEGA"},           // the template's subject
		{"?q=giri%C5%9F", "C"},           // the System template's name
		{"?q=G%C4%B0R%C4%B0%C5%9E", "C"}, // GİRİŞ
		{"?q=ayse%40ornek", "B"},         // a recipient of a send to people
		{"?q=zeynep", "D"},               // the same, on a send that failed
		{"?q=uye1", ""},                  // a list's recipients are not searched
		{"?q=haber%40ornek", ""},         // nor a News send's
		{"?q=fatma", "E"},                // an approved send's requester
		{"?q=%25", ""},                   // % and _ are text, not patterns
		{"?q=_", ""},
		{"?kind=bulk", "NEA"},          // a News send, an approved send, a list
		{"?kind=system", "CFG"},        // by lane (C), notification (F), service (G)
		{"?kind=single", "DB"},         // B is a person's, though in the system lane
		{"?kind=bulk,single", "DNBEA"}, // what a person sent: every kind but system
		{"?kind=single&kind=bulk", "DNBEA"},
		{"?kind=BULK%2C+single&kind=bulk", "DNBEA"},
		{"?kind=bulk,single,system", "CFDNBEGA"},
		{"?kind=system,single&q=bahar", "FDBG"},
		{"?template_id=" + searchSystemTemplate, "C"},
		{"?list_id=" + searchList, "A"},
		{"?sent_by=" + searchOther, "B"},
		{"?from=2026-11-10&to=2026-11-15", "DNB"}, // to takes the whole day
		{"?from=2026-11-10T10:00:00%2B03:00&to=2026-11-10T10:00:00%2B03:00", "B"},
		{"?from=2026-11-10T10:00:00+03:00&to=2026-11-10T10:00:00+03:00", "B"}, // an unencoded +
		{"?_order=asc", "AGEBNDFC"},
		{"?kind=single&q=bahar&_order=asc", "BD"},
	} {
		status, raw, total := searchGet(t, app, searchReader, "/v1/mail_tasks"+tc.query+sep(tc.query)+"_end=50")
		if status != 200 {
			t.Fatalf("%s: %d %s", tc.query, status, raw)
		}
		if got := letters(t, raw); got != tc.want || total != itoa(len(tc.want)) {
			t.Errorf("%s: sends %q, X-Total-Count %s; want %q, %d", tc.query, got, total, tc.want, len(tc.want))
		}
		// The same filter oldest first goes through the other query
		// (ListMailTaskSendsSorted), whose filters are a copy: the same
		// sends, reversed, the same count.
		if strings.Contains(tc.query, "_order=") {
			continue
		}
		asc := "/v1/mail_tasks" + tc.query + sep(tc.query) + "_order=asc&_end=50"
		status, raw, total = searchGet(t, app, searchReader, asc)
		if status != 200 {
			t.Fatalf("%s: %d %s", asc, status, raw)
		}
		if got, want := letters(t, raw), reversed(tc.want); got != want || total != itoa(len(tc.want)) {
			t.Errorf("%s: sends %q, X-Total-Count %s; want %q, %d", asc, got, total, want, len(tc.want))
		}
	}

	// Each send says its kind.
	_, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks?_end=50")
	var sends []searchedSend
	if err := json.Unmarshal([]byte(raw), &sends); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, s := range sends {
		kinds[sendLetter[s.ID]] = s.Kind
	}
	if want := map[string]string{"A": "bulk", "B": "single", "C": "system", "D": "single", "E": "bulk",
		"F": "system", "G": "system", "N": "bulk"}; !equalMaps(kinds, want) {
		t.Errorf("kinds %v; want %v", kinds, want)
	}

	// The open rate order is open to skynotify:mails:read, as the counts are.
	// Sends with no rate come last.
	for query, want := range map[string]string{
		"?_sort=open_rate":                      "BEACFDNG", // 1.0, 0.5 (rolled up), 0.25, then newest first
		"?_sort=open_rate&_order=asc":           "AEBGNDFC",
		"?_sort=open_rate&_end=2":               "BE",
		"?_sort=open_rate&_start=2&_end=4":      "AC",
		"?_sort=open_rate&kind=bulk&_order=asc": "AEN",
	} {
		status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks"+query+sep(query)+"x=1")
		if status != 200 {
			t.Fatalf("%s: %d %s", query, status, raw)
		}
		if got := letters(t, raw); got != want {
			t.Errorf("%s: %q; want %q", query, got, want)
		}
	}

	for _, query := range []string{"?kind=list", "?kind=bulk,list", "?kind=bulk&kind=automatic", "?from=yesterday", "?to=2026-13-01", "?template_id=x", "?list_id=1",
		"?_sort=subject", "?_order=up", "?from=2026-11-20&to=2026-11-10", "?q=" + strings.Repeat("a", 201),
		"?q=a%00b", "?q=%FF%FE", "?sent_by=%00"} {
		if status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks"+query); status != 400 || !strings.Contains(raw, "validation.error") {
			t.Errorf("%s: %d %s; want 400 validation.error", query, status, raw)
		}
	}
	if status, _, _ := searchGet(t, app, "skynotify:templates:read", "/v1/mail_tasks?q=bahar"); status != 403 {
		t.Errorf("without mails:read: %d", status)
	}
}

func TestSendRecipientsSearchAndSkipped(t *testing.T) {
	app, _ := searchApp(t)
	base := "/v1/mail_tasks/" + searchSendD + "/queue"
	for query, want := range map[string][]string{
		"":                             {"ali@uzak.example.net", "zeynep@ornek.example.net"},
		"?status=failed":               {"ali@uzak.example.net", "zeynep@ornek.example.net"},
		"?status=skipped":              {"zeynep@ornek.example.net"},
		"?status=not_reached":          {"ali@uzak.example.net"},
		"?q=zeynep&status=not_reached": {},
		"?q=ZEYNEP":                    {"zeynep@ornek.example.net"},
		"?q=uzak.example":              {"ali@uzak.example.net"},
		"?q=ali&status=skipped":        {},
		"?status=sent":                 {},
		"?q=can&status=failed&_end=5":  {"ali@uzak.example.net"},
	} {
		status, raw, total := searchGet(t, app, searchReader, base+query)
		if status != 200 {
			t.Fatalf("%s: %d %s", query, status, raw)
		}
		var rows []struct {
			Email string `json:"recipient_email"`
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
		got := make([]string, len(rows))
		for i, r := range rows {
			got[i] = r.Email
		}
		if !sameSet(got, want) || total != itoa(len(want)) {
			t.Errorf("%s: %v (X-Total-Count %s); want %v", query, got, total, want)
		}
	}
	if status, raw, _ := searchGet(t, app, searchReader, base+"?status=bounced"); status != 400 || !strings.Contains(raw, "skipped") {
		t.Errorf("unknown status: %d %s", status, raw)
	}
}

func TestTemplateListAndApprovalSearch(t *testing.T) {
	app, _ := searchApp(t)
	approver := searchReader + ",skynotify:lists:read," + handlers.MailApproverRole

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/v1/templates?q=KEYCLOAK", 1},             // key
		{"/v1/templates?q=%C5%9Fenli%C4%9Fi", 1},    // subject
		{"/v1/templates?q=%C5%9Fablon", 1},          // name
		{"/v1/templates?q=G%C4%B0R%C4%B0%C5%9E", 1}, // GİRİŞ
		{"/v1/templates?q=yok", 0},
		{"/v1/templates?q=keycloak&lifecycle=all", 1},
		{"/v1/templates?q=keycloak&lifecycle=inactive", 0},
		{"/v1/templates?q=%25", 0},
		{"/v1/mailing_lists?q=%C3%BCyeler", 1},     // name
		{"/v1/mailing_lists?q=T%C3%9CM", 1},        // Turkish capitals
		{"/v1/mailing_lists?q=b%C3%BCt%C3%BCn", 1}, // description
		{"/v1/mailing_lists?q=_", 1},               // a literal _, not any one letter
		{"/v1/mailing_lists?q=%25100", 1},          // a literal %
		{"/v1/mailing_lists?q=yok", 0},
		{"/v1/mailing_lists?q=kul%C3%BCb&lifecycle=all", 1},
		{"/v1/mail_approvals?q=fatma", 1}, // requester
		{"/v1/mail_approvals?q=FATMA+DEM%C4%B0R", 1},
		{"/v1/mail_approvals?q=panel.duyuru", 1}, // template key
		{"/v1/mail_approvals?q=bahar", 1},        // template subject
		{"/v1/mail_approvals?q=t%C3%BCm", 0},     // no list on it
		{"/v1/mail_approvals?q=_", 0},
	} {
		status, raw, total := searchGet(t, app, approver, tc.path)
		var rows []json.RawMessage
		if status != 200 || json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != tc.want || total != itoa(tc.want) {
			t.Errorf("%s: %d, %d rows, X-Total-Count %s; want %d: %s", tc.path, status, len(rows), total, tc.want, raw)
		}
	}
	for _, path := range []string{"/v1/templates?q=a%00", "/v1/mailing_lists?q=%FF", "/v1/mail_approvals?q=" + strings.Repeat("%C5%9F", 201)} {
		if status, raw, _ := searchGet(t, app, approver, path); status != 400 || !strings.Contains(raw, "validation.error") {
			t.Errorf("%s: %d %s; want 400", path, status, raw)
		}
	}
}

// The skipped filter and mail_task_status() read the same rows as not sent
// on purpose: a send with one sent row and one failed row is failed exactly
// when its failed row is not in GET /:id/queue?status=skipped.
func TestSkippedRecipientsAreWhatTheSendStatusLeavesOut(t *testing.T) {
	app, store := searchApp(t)
	ctx := context.Background()
	errorsByKind := []string{
		"reserved_domain: not sent", "suppressed: smtp RCPT TO 550", "suppressed: unsubscribed",
		"preference: opted_out", "preference: inactive", "preference: ambiguous", "cancelled",
		"preference: no_account", "smtp: RCPT TO 550 5.1.1", "timeout", "",
	}
	for i, failure := range errorsByKind {
		id := fmt.Sprintf("65000000-0000-4000-8000-%012d", i)
		var errorValue any = failure
		if failure == "" {
			errorValue = nil
		}
		if _, err := store.Conn.Exec(ctx, `INSERT INTO mail_tasks (id, sent_by, template_id, body_variables) VALUES ($1, $2, $3, '{}')`,
			id, searchOperator, searchPanelTemplate); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Conn.Exec(ctx, `INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error) VALUES
			($1, 'Gönderilen', 'gonderilen@ornek.example.net', 'K', 'G', 'sent', NULL),
			($1, 'Kalan', 'kalan@ornek.example.net', '', '', 'failed', $2)`, id, errorValue); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := store.Conn.QueryRow(ctx, `SELECT mail_task_status($1)`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		code, raw, total := searchGet(t, app, searchReader, "/v1/mail_tasks/"+id+"/queue?status=skipped")
		if code != 200 {
			t.Fatalf("%q: %d %s", failure, code, raw)
		}
		_, _, tried := searchGet(t, app, searchReader, "/v1/mail_tasks/"+id+"/queue?status=not_reached")
		skipped := total == "1"
		if skipped == (tried == "1") {
			t.Errorf("%q: %s skipped and %s not reached, want one of the two", failure, total, tried)
		}
		if skipped == (status == "failed") {
			t.Errorf("%q: mail_task_status %s, in skipped %v: the two lists differ", failure, status, skipped)
		}
	}
}

// A mail that went out and came back did not reach, whatever the refusal: not_reached
// lists it beside the failed ones, though its row is sent, and its row says
// why. A late one, and one that came back about another address, did.
func TestNotReachedRecipientsIncludeTheReturnedMail(t *testing.T) {
	app, _, _ := csvApp(t)
	status, raw, total := searchGet(t, app, searchReader, "/v1/mail_tasks/"+searchSendA+"/queue?status=not_reached")
	var rows []struct {
		RecipientEmail    string  `json:"recipient_email"`
		Undelivered       bool    `json:"undelivered"`
		UndeliveredReason *string `json:"undelivered_reason"`
	}
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	reasons := map[string]string{}
	for _, row := range rows {
		if row.Undelivered && row.UndeliveredReason != nil {
			reasons[row.RecipientEmail] = *row.UndeliveredReason
		}
	}
	if want := map[string]string{"uye5@ornek.example.net": "no_address", "uye6@ornek.example.net": "mailbox_full"}; status != 200 || total != "2" || !maps.Equal(reasons, want) {
		t.Errorf("%d, X-Total-Count %s: %v; want %v", status, total, reasons, want)
	}
}

// A send whose every recipient was skipped on purpose is no trouble: it is
// not among the failed, in the list, the summary's count or the file, but has
// a filter and a count of its own. Its own status is still failed, for a
// panel that knows no other word. One recipient tried and failed keeps the
// send among the failed.
func TestASendWithOnlySkippedRecipientsIsNotAmongTheFailed(t *testing.T) {
	app, _, exec := csvApp(t)
	// N: reserved, no consent, an inactive account, and one mailed at another address. D: one cancelled, one refused.
	exec(`DELETE FROM mail_queue WHERE task_id = $1`, searchSendN)
	exec(`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, priority)
	      SELECT $1, 'Atlanan ' || n, 'atlanan' || n || '@ornek.example.net', '', '', 'failed', reason, 0
	      FROM unnest(ARRAY ['reserved_domain: not sent', 'suppressed: no_announcement_consent', 'preference: inactive', 'suppressed: same_person'])
	               WITH ORDINALITY AS r (reason, n)`, searchSendN)

	for query, want := range map[string]string{
		"?status=failed": "D", "?status=skipped": "N",
		"?status=failed&_sort=open_rate": "D", "?status=skipped&_sort=open_rate": "N",
	} {
		status, raw, total := searchGet(t, app, searchReader, "/v1/mail_tasks"+query)
		if status != 200 || letters(t, raw) != want || total != "1" {
			t.Errorf("%s: %d, X-Total-Count %s: %s; want %s", query, status, total, raw, want)
		}
	}

	type counts struct {
		Failed   int64 `json:"failed"`
		Skipped  int64 `json:"skipped"`
		Reserved int64 `json:"reserved"`
	}
	for id, want := range map[string]struct {
		status string
		counts counts
	}{
		searchSendN: {"failed", counts{Failed: 4, Skipped: 4, Reserved: 1}},
		searchSendD: {"failed", counts{Failed: 2, Skipped: 1}},
		searchSendA: {"sent", counts{}},
	} {
		var send struct {
			Status string `json:"status"`
			Counts counts `json:"recipient_counts"`
		}
		status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/"+id)
		if err := json.Unmarshal([]byte(raw), &send); status != 200 || err != nil {
			t.Fatalf("%d %v %s", status, err, raw)
		}
		if send.Status != want.status || send.Counts != want.counts {
			t.Errorf("send %s: %+v, want %+v", sendLetter[id], send, want)
		}
	}

	var summary struct {
		SendCounts struct {
			Failed  int64 `json:"failed"`
			Skipped int64 `json:"skipped"`
		} `json:"send_counts"`
	}
	status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/summary")
	if err := json.Unmarshal([]byte(raw), &summary); status != 200 || err != nil {
		t.Fatalf("%d %v %s", status, err, raw)
	}
	if got := summary.SendCounts; got.Failed != 1 || got.Skipped != 1 {
		t.Errorf("send_counts: %+v, want one failed and one skipped", got)
	}

	// Cancelled before any mail went out it is a cancelled send, and one that
	// wrote inbox items went out: the list, the count and the file agree.
	for _, tc := range []struct{ change, status, cell string }{
		{`SET cancelled_at = NULL`, "skipped", "Gönderilmedi"},
		{`SET inbox_counts = '{"written": 40}'`, "sent", "Gönderildi"},
		{`SET cancelled_at = now()`, "cancelled", "İptal edildi"},
	} {
		exec(`UPDATE mail_tasks `+tc.change+` WHERE id = $1`, searchSendN)
		for _, listed := range []string{"skipped", "sent", "cancelled", "failed"} {
			_, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks?status="+listed)
			if in := strings.Contains(letters(t, raw), "N"); in != (listed == tc.status) {
				t.Errorf("%s: listed under %s: %v", tc.change, listed, in)
			}
		}
		var report []struct {
			ID           string `json:"id"`
			InboxWritten int    `json:"inbox_written"`
		}
		_, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/report?status="+tc.status)
		if err := json.Unmarshal([]byte(raw), &report); err != nil {
			t.Fatalf("%v %s", err, raw)
		}
		for _, item := range report {
			if want := strings.Contains(tc.cell, "Gönderildi") || tc.status == "cancelled"; item.ID == searchSendN && (item.InboxWritten == 40) != want {
				t.Errorf("%s: the report says %d inbox items", tc.change, item.InboxWritten)
			}
		}
		rows := download(t, app, searchReader, "/v1/mail_tasks.csv?status="+tc.status)[1:]
		if !slices.ContainsFunc(rows, func(row []string) bool { return slices.Equal(row[4:9], []string{tc.cell, "4", "0", "4", "0"}) }) {
			t.Errorf("%s: no row %s, 4 recipients, 4 not sent in %q", tc.change, tc.cell, rows)
		}
	}
}

func TestDailySentIsSplitByStream(t *testing.T) {
	app, _ := searchApp(t)
	// A's 12 (no purpose, bulk lane: duyuru), B's one (system lane, a panel
	// template: islem), C's login code (system), E's one (bulk lane: duyuru),
	// N's News mail (purpose duyuru, though its template is a System one). D
	// failed, F and G wait.
	status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/summary?days=3")
	if status != 200 {
		t.Fatalf("%d %s", status, raw)
	}
	var summary struct {
		DailySent []struct {
			Sent     int64 `json:"sent"`
			ByStream struct {
				Duyuru int64 `json:"duyuru"`
				Islem  int64 `json:"islem"`
				System int64 `json:"system"`
			} `json:"by_stream"`
		} `json:"daily_sent"`
	}
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatal(err)
	}
	var sent, duyuru, islem, system int64
	for _, day := range summary.DailySent {
		if day.ByStream.Duyuru+day.ByStream.Islem+day.ByStream.System != day.Sent {
			t.Errorf("a day's streams do not add up: %+v", day)
		}
		sent += day.Sent
		duyuru += day.ByStream.Duyuru
		islem += day.ByStream.Islem
		system += day.ByStream.System
	}
	// Queue rows count by created_at (queued now), not sent_at.
	if sent != 16 || duyuru != 14 || islem != 1 || system != 1 {
		t.Errorf("sent %d: duyuru %d, islem %d, system %d; want 16: 14, 1, 1", sent, duyuru, islem, system)
	}
}

// TestSummaryFiltersByKind: the home screen's numbers for what people sent
// (kind=bulk,single) leave out the mail services sent, and each send count is
// the X-Total-Count of the list under the same kinds.
func TestSummaryFiltersByKind(t *testing.T) {
	app, _ := searchApp(t)
	type summary struct {
		SendCounts struct {
			Failed  int64 `json:"failed"`
			Sending int64 `json:"sending"`
			Sent    int64 `json:"sent"`
		} `json:"send_counts"`
		DailySent []struct {
			Sent     int64 `json:"sent"`
			ByStream struct {
				Duyuru int64 `json:"duyuru"`
				Islem  int64 `json:"islem"`
				System int64 `json:"system"`
			} `json:"by_stream"`
		} `json:"daily_sent"`
		RecentSends []searchedSend `json:"recent_sends"`
	}
	read := func(query string) summary {
		t.Helper()
		status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/summary?days=3&recent=20"+query)
		if status != 200 {
			t.Fatalf("%s: %d %s", query, status, raw)
		}
		var out summary
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	for _, tc := range []struct {
		query                       string
		kinds                       string
		failed, sending, sent       int64
		mail, duyuru, islem, system int64
		recent                      string
	}{
		// A, B, C, E, N sent; D failed; F and G wait. Mail: A's 12, B's one,
		// C's login code, E's one, N's one.
		{"", "", 1, 2, 5, 16, 14, 1, 1, "CFDNBEGA"},
		{"&kind=bulk,single", "bulk,single", 1, 0, 4, 15, 14, 1, 0, "DNBEA"},
		{"&kind=single&kind=bulk", "bulk,single", 1, 0, 4, 15, 14, 1, 0, "DNBEA"},
		{"&kind=system", "system", 0, 2, 1, 1, 0, 0, 1, "CFG"},
	} {
		got := read(tc.query)
		if got.SendCounts.Failed != tc.failed || got.SendCounts.Sending != tc.sending || got.SendCounts.Sent != tc.sent {
			t.Errorf("%s: send_counts %+v; want %d failed, %d sending, %d sent", tc.query, got.SendCounts, tc.failed, tc.sending, tc.sent)
		}
		var mail, duyuru, islem, system int64
		for _, day := range got.DailySent {
			mail += day.Sent
			duyuru += day.ByStream.Duyuru
			islem += day.ByStream.Islem
			system += day.ByStream.System
		}
		if mail != tc.mail || duyuru != tc.duyuru || islem != tc.islem || system != tc.system {
			t.Errorf("%s: mail %d (duyuru %d, islem %d, system %d); want %d (%d, %d, %d)",
				tc.query, mail, duyuru, islem, system, tc.mail, tc.duyuru, tc.islem, tc.system)
		}
		raw, err := json.Marshal(got.RecentSends)
		if err != nil {
			t.Fatal(err)
		}
		if recent := letters(t, string(raw)); recent != tc.recent {
			t.Errorf("%s: recent_sends %q; want %q", tc.query, recent, tc.recent)
		}
		// The status tiles open the list under the same kinds.
		for status, count := range map[string]int64{"failed": tc.failed, "sending": tc.sending, "sent": tc.sent} {
			list := "/v1/mail_tasks?status=" + status
			if tc.kinds != "" {
				list += "&kind=" + tc.kinds
			}
			if code, raw, total := searchGet(t, app, searchReader, list); code != 200 || total != fmt.Sprint(count) {
				t.Errorf("%s: %d %s, X-Total-Count %s; want %d", list, code, raw, total, count)
			}
		}
	}

	if status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/summary?kind=bulk,automatic"); status != 400 ||
		!strings.Contains(raw, "validation.error") || !strings.Contains(raw, `"kind"`) {
		t.Errorf("an unknown kind: %d %s; want 400 validation.error naming kind", status, raw)
	}
}

func sep(query string) string {
	if query == "" {
		return "?"
	}
	return "&"
}

func itoa(n int) string { return strconv.Itoa(n) }

func reversed(letters string) string {
	runes := []rune(letters)
	for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
		runes[i], runes[j] = runes[j], runes[i]
	}
	return string(runes)
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		if seen[s] == 0 {
			return false
		}
		seen[s]--
	}
	return true
}

// kindOf is the send list's kind of task (mail_task_kind()).
func (w *approvalWorld) kindOf(task uuid.UUID) string {
	w.t.Helper()
	var kind string
	if err := w.store.Conn.QueryRow(context.Background(), `SELECT mail_task_kind($1)`, task).Scan(&kind); err != nil {
		w.t.Fatal(err)
	}
	return kind
}

// A page of the send list, and of its report, has at most 100 sends, however
// many are asked for: a longer range is cut, not refused, X-Total-Count still
// counts every send, and the rest is on the next page.
func TestASendListPageHasAtMost100Sends(t *testing.T) {
	app, store := searchApp(t)
	const added, seeded = 105, 8
	if _, err := store.Conn.Exec(context.Background(), `INSERT INTO mail_tasks (sent_by, template_id, body_variables)
		SELECT $1, $2, '{}' FROM generate_series(1, $3::int)`, searchOther, searchPanelTemplate, added); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/mail_tasks", "/v1/mail_tasks/report"} {
		for query, want := range map[string]int{
			"?_end=100":                        100,
			"?_end=101":                        100,
			"?_start=0&_end=100000&_order=asc": 100,
			"?_start=100&_end=100000":          added + seeded - 100,
			"?_start=100&_end=200&_order=asc":  added + seeded - 100,
		} {
			status, raw, total := searchGet(t, app, searchReader, path+query)
			var sends []json.RawMessage
			if err := json.Unmarshal([]byte(raw), &sends); status != 200 || err != nil {
				t.Fatalf("%s%s: %d %s", path, query, status, raw)
			}
			if len(sends) != want || total != itoa(added+seeded) {
				t.Errorf("%s%s: %d sends, X-Total-Count %s; want %d, %d", path, query, len(sends), total, want, added+seeded)
			}
		}
	}
}
