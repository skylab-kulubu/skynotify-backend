package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
)

func csvApp(t *testing.T) (*fiber.App, *database.Store, func(sql string, args ...any)) {
	t.Helper()
	app, store, exec := reportApp(t)
	auth := middlewares.NewAuthMiddleware("skynotify", "http://keycloak.invalid/realms/skylab", middlewares.AudienceOff)
	registerSuppressionRoutes(app.Group("/v1"), auth, handlers.NewSuppressionHandler(store))
	return app, store, exec
}

// download is the file's rows, its header first.
func download(t *testing.T, app *fiber.App, roles, target string) [][]string {
	t.Helper()
	request := httptest.NewRequest("GET", target, nil)
	request.Header.Set("X-Test-Roles", roles)
	// A file of several pages takes longer than Test's second.
	response, err := app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != fiber.StatusOK {
		t.Fatalf("%s: %d %s", target, response.StatusCode, raw)
	}
	if got := response.Header.Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Errorf("%s: Content-Type %q", target, got)
	}
	if got := response.Header.Get("Content-Disposition"); !regexp.MustCompile(`^attachment; filename="[a-z-]+-\d{8}-\d{4}\.csv"$`).MatchString(got) {
		t.Errorf("%s: Content-Disposition %q", target, got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control %q", target, got)
	}
	if got := response.Header.Get("Access-Control-Expose-Headers"); !strings.Contains(got, "Content-Disposition") {
		t.Errorf("%s: a page of another origin does not see the file's name: Access-Control-Expose-Headers %q", target, got)
	}
	text, found := strings.CutPrefix(string(raw), "\ufeff")
	if !found {
		t.Errorf("%s: no byte order mark", target)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = ';'
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("%s: %v\n%s", target, err, raw)
	}
	return rows
}

func TestRecipientsCSV(t *testing.T) {
	app, _, exec := csvApp(t)
	exec(`UPDATE mail_queue SET recipient_full_name = '=HYPERLINK("https://kotu.example","Üye 7")'
	      WHERE task_id = $1 AND recipient_email LIKE 'uye7@%'`, searchSendA)
	rows := download(t, app, searchReader, "/v1/mail_tasks/"+searchSendA+"/recipients.csv")
	if want := []string{"Ad", "E-posta", "Teslim", "Açtı", "Tıkladı", "Not"}; !slices.Equal(rows[0], want) {
		t.Errorf("header %q, want %q", rows[0], want)
	}
	if len(rows) != 13 {
		t.Fatalf("%d rows, want the header and 12 recipients", len(rows))
	}
	byAddress := map[string][]string{}
	for _, row := range rows[1:] {
		byAddress[row[1]] = row
	}
	for address, want := range map[string][]string{
		"uye1@ornek.example.net": {"Üye 1", "Gönderildi", "Evet", "Evet", ""},
		"uye2@ornek.example.net": {"Üye 2", "Gönderildi", "Evet", "Hayır", ""},  // only the theme's link
		"uye4@ornek.example.net": {"Üye 4", "Gönderildi", "Hayır", "Hayır", ""}, // opened by a proxy alone
		"uye5@ornek.example.net": {"Üye 5", "Geri döndü", "Hayır", "Hayır", "Adres yok"},
		"uye6@ornek.example.net": {"Üye 6", "Geri döndü", "Hayır", "Hayır", "Posta kutusu dolu"},
		"uye7@ornek.example.net": {`'=HYPERLINK("https://kotu.example","Üye 7")`, "Gönderildi", "Hayır", "Hayır", ""},
	} {
		row := byAddress[address]
		if row == nil {
			t.Errorf("no row for %s", address)
			continue
		}
		if got := append([]string{row[0]}, row[2:]...); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", address, got, want)
		}
	}

	// Skipped, refused, and not tracked: what is not known is empty.
	rows = download(t, app, searchReader, "/v1/mail_tasks/"+searchSendD+"/recipients.csv")
	outcomes := map[string][]string{}
	for _, row := range rows[1:] {
		outcomes[row[0]] = row[2:]
	}
	if got, want := outcomes["Zeynep Ak"], []string{"Gönderilmedi", "", "", "İptal"}; !slices.Equal(got, want) {
		t.Errorf("a cancelled recipient: %q, want %q", got, want)
	}
	if got, want := outcomes["Ali Can"], []string{"Gönderilemedi", "", "", "Kalıcı ret"}; !slices.Equal(got, want) {
		t.Errorf("a refused recipient: %q, want %q", got, want)
	}

	// A preference's note says which: only who said no does not want the mail.
	for reason, want := range map[string]string{
		"preference: opted_out":               "Almak istemiyor",
		"suppressed: unsubscribed":            "Almak istemiyor",
		"suppressed: no_announcement_consent": "Duyuru izni yok",
		"suppressed: no_promotional_consent":  "Tanıtım izni yok",
		"preference: inactive":                "Hesabı kapalı",
		"preference: ambiguous":               "Adres birden çok hesapta",
	} {
		exec(`UPDATE mail_queue SET error = $2, failure_class = 'preference' WHERE task_id = $1 AND recipient_full_name = 'Zeynep Ak'`, searchSendD, reason)
		for _, row := range download(t, app, searchReader, "/v1/mail_tasks/"+searchSendD+"/recipients.csv")[1:] {
			if row[0] == "Zeynep Ak" && (row[2] != "Gönderilmedi" || row[5] != want) {
				t.Errorf("%s: %q, want Gönderilmedi and %q", reason, row[2:], want)
			}
		}
	}

	// 91 days on, openings and clicks are no longer known.
	exec(`UPDATE mail_queue SET sent_at = now() - interval '91 days' WHERE task_id = $1`, searchSendA)
	for _, row := range download(t, app, searchReader, "/v1/mail_tasks/"+searchSendA+"/recipients.csv")[1:] {
		if row[3] != "" || row[4] != "" {
			t.Errorf("91 days on: %q", row)
		}
	}
}

// A filter keeps in the file the people it keeps on the send's page, and no
// others; the record of the download says which it was.
func TestRecipientsCSVFollowsTheFilter(t *testing.T) {
	app, store, exec := csvApp(t)
	exec(`UPDATE mail_queue SET tracking_token = NULL WHERE task_id = $1 AND recipient_email LIKE 'uye12@%'`, searchSendA)
	addresses := func(rows [][]string) string {
		var kept []string
		for _, row := range rows[1:] {
			kept = append(kept, strings.Split(row[1], "@")[0])
		}
		slices.Sort(kept)
		return strings.Join(kept, " ")
	}
	onThePage := func(target string) string {
		t.Helper()
		status, raw, _ := searchGet(t, app, searchReader, target)
		if status != 200 {
			t.Fatalf("%s: %d %s", target, status, raw)
		}
		var kept []string
		for _, match := range regexp.MustCompile(`"recipient_email":"([^@"]+)@`).FindAllStringSubmatch(raw, -1) {
			kept = append(kept, match[1])
		}
		slices.Sort(kept)
		return strings.Join(kept, " ")
	}
	for _, tc := range []struct{ send, query, page, want string }{
		{searchSendA, "?status=sent", "/queue?status=sent&_end=50", "uye1 uye10 uye11 uye12 uye2 uye3 uye4 uye5 uye6 uye7 uye8 uye9"},
		{searchSendA, "?status=not_reached", "/queue?status=not_reached&_end=50", "uye5 uye6"},
		{searchSendA, "?status=skipped", "/queue?status=skipped&_end=50", ""},
		{searchSendD, "?status=skipped", "/queue?status=skipped&_end=50", "zeynep"},
		{searchSendD, "?status=not_reached", "/queue?status=not_reached&_end=50", "ali"},
		{searchSendD, "?status=failed", "/queue?status=failed&_end=50", "ali zeynep"},
		{searchSendF, "?status=pending", "/queue?status=pending&_end=50", "ops"},
		{searchSendA, "?filter=opened", "/tracking/recipients?filter=opened", "uye1 uye2 uye3 uye4"},
		// uye12 was not tracked: whether they opened it is not known.
		{searchSendA, "?filter=not_opened", "/tracking/recipients?filter=not_opened", "uye10 uye11 uye5 uye6 uye7 uye8 uye9"},
		{searchSendA, "?filter=clicked", "/tracking/recipients?filter=clicked", "uye1"},
		{searchSendA, "?filter=automated_only", "/tracking/recipients?filter=automated_only", "uye4"},
		{searchSendA, "?status=not_reached&filter=not_opened", "", "uye5 uye6"},
	} {
		send := "/v1/mail_tasks/" + tc.send
		if got := addresses(download(t, app, searchReader, send+"/recipients.csv"+tc.query)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.query, got, tc.want)
		}
		if tc.page != "" {
			if got := onThePage(send + tc.page); got != tc.want {
				t.Errorf("%s: the page has %q, the file %q", tc.page, got, tc.want)
			}
		}
	}
	var filters string
	if err := store.Conn.QueryRow(context.Background(), `SELECT string_agg(filters::text || ' ' || row_count, E'\n' ORDER BY id) FROM (SELECT * FROM csv_downloads ORDER BY id DESC LIMIT 3) last`).Scan(&filters); err != nil {
		t.Fatal(err)
	}
	if want := `{"filter": "clicked"} 1` + "\n" + `{"filter": "automated_only"} 1` + "\n" + `{"filter": "not_opened", "status": "not_reached"} 2`; filters != want {
		t.Errorf("records\n%s\nwant\n%s", filters, want)
	}

	recipients := "/v1/mail_tasks/" + searchSendA + "/recipients.csv"
	for _, query := range []string{"?status=x", "?filter=x"} {
		if status, raw, _ := searchGet(t, app, searchReader, recipients+query); status != 400 || !strings.Contains(raw, "validation.error") {
			t.Errorf("%s: %d %s, want 400", query, status, raw)
		}
	}
	// 91 days on nobody's openings are kept: no file that says no one opened it.
	exec(`UPDATE mail_queue SET sent_at = now() - interval '91 days' WHERE task_id = $1`, searchSendA)
	if status, raw, _ := searchGet(t, app, searchReader, recipients+"?filter=opened"); status != 410 || !strings.Contains(raw, "mail.tracking_expired") {
		t.Errorf("91 days on, opened: %d %s, want 410", status, raw)
	}
	if got := addresses(download(t, app, searchReader, recipients+"?status=not_reached")); got != "uye5 uye6" {
		t.Errorf("91 days on, not reached: %q", got)
	}
}

// Files longer than a page have every row once: the recipients, and sends
// queued at one instant, as a request sent one by one queues them.
func TestCSVFilesLongerThanAPage(t *testing.T) {
	app, _, exec := csvApp(t)
	exec(`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority)
	      SELECT $1, 'Kişi ' || n, 'kisi' || n || '@ornek.example.net', '', '', 'pending', 0 FROM generate_series(1, 1100) AS n`, searchSendF)
	exec(`INSERT INTO mail_tasks (sent_by, template_id, body_variables, created_at)
	      SELECT 'toplu-istek', $1, jsonb_build_object('n', n)::text::jsonb, '2026-11-08 10:00+03' FROM generate_series(1, 1100) AS n`, searchPanelTemplate)
	exec(`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority)
	      SELECT mt.id, 'Kişi ' || (mt.body_variables ->> 'n'), 'x@ornek.example.net', '', '', 'pending', 0
	      FROM mail_tasks mt WHERE mt.sent_by = 'toplu-istek'`)
	exec(`INSERT INTO mail_suppressions (address, source, reason_code)
	      SELECT 'yok' || n || '@ornek.example.net', 'smtp', '5.1.1' FROM generate_series(1, 1100) AS n`)

	for target, want := range map[string]struct{ rows, column int }{
		"/v1/mail_tasks/" + searchSendF + "/recipients.csv":                {1101, 1},
		"/v1/mail_tasks/" + searchSendF + "/recipients.csv?status=pending": {1101, 1},
		"/v1/mail_tasks.csv":                     {1100 + len(sendLetter), -1},
		"/v1/mail_tasks.csv?sent_by=toplu-istek": {1100, 2},
		"/v1/suppressions.csv?reason=bounce":     {1100, 0},
	} {
		rows := download(t, app, searchReader, target)[1:]
		if len(rows) != want.rows {
			t.Errorf("%s: %d rows, want %d", target, len(rows), want.rows)
		}
		if want.column < 0 {
			continue
		}
		seen := map[string]bool{}
		for _, row := range rows {
			seen[row[want.column]] = true
		}
		if len(seen) != want.rows {
			t.Errorf("%s: %d different rows, want %d", target, len(seen), want.rows)
		}
	}

	// The second page's people all go once the file's recipients are known (the
	// download is recorded then): the third page still comes.
	exec(`CREATE FUNCTION test_drop_second_page() RETURNS trigger LANGUAGE plpgsql AS $$
	      BEGIN
	          DELETE FROM mail_queue WHERE id IN (SELECT id FROM mail_queue WHERE task_id = NEW.task_id
	                                              ORDER BY id OFFSET 500 LIMIT 500);
	          RETURN NULL;
	      END $$`)
	exec(`CREATE TRIGGER test_drop_second_page AFTER INSERT ON csv_downloads FOR EACH ROW EXECUTE FUNCTION test_drop_second_page()`)
	if rows := download(t, app, searchReader, "/v1/mail_tasks/"+searchSendF+"/recipients.csv")[1:]; len(rows) != 601 {
		t.Errorf("a page nobody is left on: %d rows, want the other 601", len(rows))
	}
}

func TestSendsCSV(t *testing.T) {
	app, _, exec := csvApp(t)
	rows := download(t, app, searchReader, "/v1/mail_tasks.csv?kind=bulk")
	want := [][]string{
		{"Tarih", "Şablon", "Kime", "Tür", "Durum", "Alıcı", "Gönderilen", "Gönderilmeyen", "Bekleyen", "Teslim", "Kalıcı ret", "Gönderimde ret", "Takip edilen", "Açan", "Tıklayan", "Çıkan"},
		{"12.11.2026 10:00", "Kulüp haberi", "Kayıtlı herkes", "Toplu", "Gönderildi", "2", "2", "0", "0", "2", "0", "0", "", "", "", "1"},
		{"05.11.2026 10:00", "Duyuru şablonu", "Ece Su", "Toplu", "Gönderildi", "1", "1", "0", "0", "1", "0", "0", "10", "5", "1", "0"},
		{"01.11.2026 10:00", "Duyuru şablonu", "Tüm üyeler", "Toplu", "Gönderildi", "12", "12", "0", "0", "10", "2", "0", "12", "3", "1", "1"},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d: %q", len(rows), len(want), rows)
	}
	for i := range want {
		if !slices.Equal(rows[i], want[i]) {
			t.Errorf("row %d\n got %q\nwant %q", i, rows[i], want[i])
		}
	}

	// One failure while the rest goes out, and a send cancelled on the way.
	setQueue(exec, searchSendD, map[string]int{"sent": 3, "processing": 1, "pending": 5, "failed": 1})
	setQueue(exec, searchSendE, map[string]int{"sent": 4, "cancelled": 6})
	exec(`UPDATE mail_tasks SET cancelled_at = now() WHERE id = $1`, searchSendE)
	states := map[string][]string{}
	for _, row := range download(t, app, searchReader, "/v1/mail_tasks.csv")[1:] {
		states[row[0]] = row[4:9]
	}
	for date, want := range map[string][]string{
		"15.11.2026 23:30": {"Sorunlu", "10", "3", "0", "6"},
		"05.11.2026 10:00": {"İptal edildi", "10", "4", "6", "0"},
	} {
		if !slices.Equal(states[date], want) {
			t.Errorf("%s: status, recipients, sent, not sent, pending %q, want %q", date, states[date], want)
		}
	}

	if status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks.csv?kind=list"); status != 400 || !strings.Contains(raw, "validation.error") {
		t.Errorf("unknown kind: %d %s", status, raw)
	}
}

func TestSuppressionsCSV(t *testing.T) {
	app, _, exec := csvApp(t)
	exec(`INSERT INTO mail_suppressions (address, source, reason_code, first_seen, last_seen, count)
	      VALUES ('+yok@ornek.example.net', 'dsn', '5.1.10', '2026-11-01 10:00+03', '2026-11-03 11:30+03', 2)`)
	exec(`UPDATE mail_unsubscribes SET created_at = '2026-11-02 09:00+03' WHERE address LIKE 'uye1@%'`)
	rows := download(t, app, handlers.SuppressionsManageRole, "/v1/suppressions.csv")
	if want := []string{"E-posta", "Neden", "Kaynak", "Kod", "İlk kayıt", "Son kayıt", "Sayı"}; !slices.Equal(rows[0], want) {
		t.Errorf("header %q, want %q", rows[0], want)
	}
	if len(rows) != 6 {
		t.Fatalf("%d rows, want the header, one bounce and four unsubscribes", len(rows))
	}
	for _, want := range [][]string{
		{"'+yok@ornek.example.net", "Ulaşmadı", "Teslim raporu", "'5.1.10", "01.11.2026 10:00", "03.11.2026 11:30", "2"},
		{"uye1@ornek.example.net", "Abonelikten çıktı", "Çıkış bağlantısı", "", "02.11.2026 09:00", "02.11.2026 09:00", "1"},
	} {
		if !slices.ContainsFunc(rows, func(row []string) bool { return slices.Equal(row, want) }) {
			t.Errorf("no row %q in %q", want, rows)
		}
	}
	if rows := download(t, app, searchReader, "/v1/suppressions.csv?reason=unsubscribed&q=UYE"); len(rows) != 4 {
		t.Errorf("reason and q: %d rows, want the header and three", len(rows))
	}
	if status, _, _ := searchGet(t, app, searchReader, "/v1/suppressions.csv?reason=x"); status != 400 {
		t.Errorf("unknown reason: %d, want 400", status)
	}
}

// A file's text cells that look like a date or a number stay text; its counts
// and dates do not become text.
func TestCSVTextsThatLookLikeDatesStayText(t *testing.T) {
	app, _, exec := csvApp(t)
	exec(`UPDATE templates SET name = 'Kasım 2026' WHERE id = (SELECT template_id FROM mail_tasks WHERE id = $1)`, searchSendA)
	exec(`UPDATE mailing_lists SET name = '3/4' WHERE id = $1`, searchList)
	exec(`UPDATE mail_queue SET recipient_full_name = '5.1.10' WHERE task_id = $1 AND recipient_email LIKE 'uye1@%'`, searchSendA)
	found := false
	for _, row := range download(t, app, searchReader, "/v1/mail_tasks.csv") {
		if row[0] == "01.11.2026 10:00" {
			found = true
			if row[1] != "'Kasım 2026" || row[2] != "'3/4" || row[5] != "12" || row[9] != "10" {
				t.Errorf("row %q, want the template's and the list's names as text and the counts as numbers", row)
			}
		}
	}
	if !found {
		t.Error("no row for the list's send")
	}
	if !slices.ContainsFunc(download(t, app, searchReader, "/v1/mail_tasks/"+searchSendA+"/recipients.csv"), func(row []string) bool { return row[0] == "'5.1.10" }) {
		t.Error("a name that reads as a date is not written as text")
	}
}

// Every download is recorded, without a person's name or address in it; a
// download refused is not, and without its record no file is sent.
func TestCSVDownloadsAreRecorded(t *testing.T) {
	app, store, exec := csvApp(t)
	records := func() string {
		t.Helper()
		var out string
		if err := store.Conn.QueryRow(context.Background(), `
			SELECT COALESCE(string_agg(concat_ws(' ', kind, task_id, filters, row_count, actor_sub), E'\n' ORDER BY id), '')
			FROM csv_downloads`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	recipients := "/v1/mail_tasks/" + searchSendA + "/recipients.csv"
	for _, tc := range []struct {
		roles, target string
		want          int
	}{
		// A sender reads no one's recipients here, their own send's neither.
		{"skynotify:mails:write,skynotify:mails:send,skynotify:lists:read", recipients, 403},
		{"skynotify:mails:write,skynotify:lists:read", "/v1/mail_tasks.csv", 403},
		{handlers.SuppressionsManageRole, "/v1/mail_tasks.csv", 403},
		{"skynotify:mails:write", "/v1/suppressions.csv", 403},
		{searchReader, "/v1/mail_tasks/63000000-0000-4000-8000-0000000000ff/recipients.csv", 404},
		{searchReader, "/v1/mail_tasks/x/recipients.csv", 400},
	} {
		if status, raw, _ := searchGet(t, app, tc.roles, tc.target); status != tc.want {
			t.Errorf("%s with %s: %d %s, want %d", tc.target, tc.roles, status, raw, tc.want)
		}
	}
	if got := records(); got != "" {
		t.Errorf("refused downloads are recorded: %s", got)
	}

	download(t, app, searchReader, recipients)
	download(t, app, searchReader, "/v1/mail_tasks.csv?kind=single&q=zeynep&sent_by="+searchOperator)
	download(t, app, searchReader, "/v1/suppressions.csv?reason=unsubscribed&q=uye1")
	want := "recipients " + searchSendA + " {} 12 " + searchOperator + "\n" +
		`sends {"q": true, "kind": ["single"], "sent_by": true} 1 ` + searchOperator + "\n" +
		`suppressions {"q": true, "reason": "unsubscribed"} 1 ` + searchOperator
	if got := records(); got != want {
		t.Errorf("records\n%s\nwant\n%s", got, want)
	}

	exec(`CREATE FUNCTION refuse_download() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	exec(`CREATE TRIGGER refuse_download BEFORE INSERT ON csv_downloads FOR EACH ROW WHEN (NEW.kind = 'recipients') EXECUTE FUNCTION refuse_download()`)
	if status, raw, _ := searchGet(t, app, searchReader, recipients); status != 500 || strings.Contains(raw, "ornek.example.net") {
		t.Errorf("without its record: %d %s, want 500 and no file", status, raw)
	}
	download(t, app, searchReader, "/v1/suppressions.csv") // the refused one gave its place back
}

// Who downloaded a CSV file: GET /v1/csv_downloads, newest first, for the audit
// role alone. The roles that download the files do not read it.
func TestCSVDownloadsAreListedForTheAuditRole(t *testing.T) {
	app, store, exec := csvApp(t)
	for range 2 {
		download(t, app, searchReader, "/v1/mail_tasks/"+searchSendA+"/recipients.csv")
	}
	download(t, app, searchReader, "/v1/mail_tasks.csv?kind=single&q=zeynep&from=2026-11-01&sent_by="+searchOperator)
	download(t, app, searchReader, "/v1/suppressions.csv?reason=unsubscribed&q=uye1")
	exec(`UPDATE csv_downloads SET actor_name = 'Ada Lovelace', created_at = '2026-12-01 10:00+03'::timestamptz + id * interval '1 day'`)

	list := func(query string) ([]handlers.CSVDownloadRecord, string) {
		t.Helper()
		request := httptest.NewRequest("GET", "/v1/csv_downloads"+query, nil)
		request.Header.Set("X-Test-Roles", handlers.AuditReadRole)
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		raw := string(body)
		if response.StatusCode != fiber.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d, Cache-Control %q, %s", query, response.StatusCode, response.Header.Get("Cache-Control"), raw)
		}
		// Neither the search nor the sender asked for, nor anybody's address.
		for _, private := range []string{"zeynep", "uye1", "ornek.example.net"} {
			if strings.Contains(raw, private) {
				t.Errorf("%s: %q in %s", query, private, raw)
			}
		}
		var records []handlers.CSVDownloadRecord
		if err := json.Unmarshal(body, &records); err != nil {
			t.Fatal(err)
		}
		return records, response.Header.Get("X-Total-Count")
	}
	kinds := func(records []handlers.CSVDownloadRecord) string {
		out := make([]string, len(records))
		for i, record := range records {
			out[i] = record.Kind
		}
		return strings.Join(out, " ")
	}

	records, total := list("")
	if got := kinds(records); got != "suppressions sends recipients recipients" || total != "4" {
		t.Fatalf("%s of %s, want the four, newest first", got, total)
	}
	if got := records[0].Filters; got.Reason == nil || *got.Reason != "unsubscribed" || !got.Q || got.SentBy {
		t.Errorf("the suppression list's filters: %+v", got)
	}
	if got := records[1].Filters; !slices.Equal(got.Kind, []string{"single"}) || got.From == nil || got.Before != nil || !got.Q || !got.SentBy {
		t.Errorf("the send list's filters: %+v", got)
	}
	last := records[3]
	if last.TaskID == nil || last.TaskID.String() != searchSendA || last.RowCount != 12 || last.Actor.Sub == nil ||
		*last.Actor.Sub != searchOperator || last.Actor.Name == nil || *last.Actor.Name != "Ada Lovelace" || records[0].TaskID != nil {
		t.Errorf("a send's recipients: %+v", last)
	}

	for query, want := range map[string][2]string{
		"?_start=1&_end=3":                 {"sends recipients", "4"},
		"?kind=recipients&_end=1":          {"recipients", "2"},
		"?task_id=" + searchSendA:          {"recipients recipients", "2"},
		"?task_id=" + searchSendB:          {"", "0"},
		"?from=2026-12-03&to=2026-12-04":   {"sends recipients", "2"},
		"?to=2026-12-02T10:00:00%2B03:00":  {"recipients", "1"},
		"?kind=suppressions&to=2026-12-04": {"", "0"},
	} {
		if records, total := list(query); kinds(records) != want[0] || total != want[1] {
			t.Errorf("%s: %q of %s, want %q of %s", query, kinds(records), total, want[0], want[1])
		}
	}
	for _, query := range []string{"?kind=hepsi", "?task_id=x", "?from=dun", "?to=yarin", "?from=2026-12-04&to=2026-12-03"} {
		if status, raw, _ := searchGet(t, app, handlers.AuditReadRole, "/v1/csv_downloads"+query); status != fiber.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", query, status, raw)
		}
	}
	for _, roles := range []string{searchReader, "skynotify:mails:write,skynotify:mails:send,skynotify:mails:approve", handlers.SuppressionsManageRole} {
		if status, raw, _ := searchGet(t, app, roles, "/v1/csv_downloads"); status != fiber.StatusForbidden {
			t.Errorf("%s: %d %s, want 403", roles, status, raw)
		}
	}

	// The operator's own request has no audience in these fixtures, so another
	// person's account is erased.
	erased := uuid.NewString()
	exec(`UPDATE csv_downloads SET actor_sub = $1`, erased)
	erasure := database.AccountErasure{RequestID: uuid.New(), Subject: erased, Emails: []string{"ada@ornek.example.net"}}
	if _, err := store.EraseAccount(context.Background(), erasure); err != nil {
		t.Fatal(err)
	}
	if records, _ := list(""); *records[0].Actor.Sub == erased || *records[0].Actor.Name != database.DeletedUserName {
		t.Errorf("an erased account: %+v", records[0].Actor)
	}

	// A page holds at most 100 records: a longer range is cut, not refused.
	exec(`INSERT INTO csv_downloads (kind, row_count, actor_sub) SELECT 'sends', 1, 'okur' FROM generate_series(1, 101)`)
	for query, want := range map[string]int{"?_end=101": 100, "?_end=100000": 100, "?_start=100&_end=100000": 5} {
		if records, total := list(query); len(records) != want || total != "105" {
			t.Errorf("%s: %d of %s, want %d of 105", query, len(records), total, want)
		}
	}
}
