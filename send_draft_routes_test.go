package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// Drafts of a send (docs/gonderim-taslagi.md) through the routes production
// registers, on a real database, with the caller's own token on each request:
// a person's roles can change between two of them.
type draftWorld struct {
	*scheduleWorld
	app *fiber.App
}

func newDraftWorld(t *testing.T) *draftWorld {
	t.Helper()
	return draftsOf(newScheduleWorld(t))
}

// draftsOf are the draft routes on world's database, with opts.
func draftsOf(world *scheduleWorld, opts ...handlers.MailHandlerOption) *draftWorld {
	t := world.t
	w := &draftWorld{scheduleWorld: world}
	w.app = fiber.New(fiber.Config{ErrorHandler: errorHandler, StructValidator: validator.NewStructValidator()})
	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	registerMailTaskRoutes(protectedAPI(w.app, auth, nil), auth, handlers.NewMailHandler(w.store, w.mail, w.kc, opts...))
	return w
}

// draftPerson is a caller: a subject with the roles their token carries now.
type draftPerson struct {
	sub   string
	roles []string
}

func (p draftPerson) now(roles ...string) draftPerson { return draftPerson{p.sub, roles} }

var (
	canSend   = []string{"skynotify:access", "skynotify:mails:write"}
	canPeople = []string{"skynotify:access", "skynotify:mails:send"}
	canSubmit = []string{"skynotify:access", "skynotify:templates:read"}
)

type draftResponse struct {
	status  int
	raw     string
	header  http.Header
	Code    string            `json:"code"`
	Params  map[string]any    `json:"params"`
	Tasks   []scheduledSend   `json:"tasks"`
	ID      uuid.UUID         `json:"id"`
	Rev     int               `json:"revision"`
	Subject *string           `json:"subject"`
	People  []map[string]any  `json:"recipients"`
	Vars    map[string]string `json:"body_variables"`
	Updated time.Time         `json:"updated_at"`
	Expires time.Time         `json:"expires_at"`
}

func (w *draftWorld) ask(p draftPerson, method, path, key string, body any) draftResponse {
	w.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			w.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, "/v1/mail_task_drafts"+path, reader)
	request.Header.Set("Authorization", "Bearer "+bearer(w.t, p.sub, false, p.roles...))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set(handlers.IdempotencyKeyHeader, key)
	}
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	answer := draftResponse{status: response.StatusCode, raw: string(raw), header: response.Header}
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &answer); err != nil {
			w.t.Fatalf("%s %s = %d %s: %v", method, path, response.StatusCode, raw, err)
		}
	}
	return answer
}

func (w *draftWorld) want(what string, got draftResponse, status int, code string) {
	w.t.Helper()
	if got.status != status || got.Code != code {
		w.t.Errorf("%s = %d %s, want %d %s", what, got.status, got.raw, status, code)
	}
}

// save writes a new draft and returns its path.
func (w *draftWorld) save(p draftPerson, draft map[string]any) string {
	w.t.Helper()
	path := "/" + uuid.NewString()
	if got := w.ask(p, http.MethodPut, path, "", draft); got.status != fiber.StatusCreated || got.Rev != 1 {
		w.t.Fatalf("PUT %s = %d %s, want 201 at revision 1", path, got.status, got.raw)
	}
	return path
}

func (w *draftWorld) send(p draftPerson, path, key string, revision int) draftResponse {
	w.t.Helper()
	return w.ask(p, http.MethodPost, path+"/send", key, map[string]any{"revision": revision})
}

func (w *draftWorld) sends() int  { return w.count(`SELECT count(*) FROM mail_tasks`) }
func (w *draftWorld) drafts() int { return w.count(`SELECT count(*) FROM mail_task_drafts`) }

func TestADraftIsItsOwnersAlone(t *testing.T) {
	w := newDraftWorld(t)
	owner, other := draftPerson{uuid.NewString(), canSend}, draftPerson{uuid.NewString(), canSend}
	content := with(with(w.peopleSend(ayseKaya, mehmetDemir), duyuruFields), map[string]any{"scheduled_at": "2027-03-01T10:00:00+03:00"})
	path := w.save(owner, content)

	got := w.ask(owner, http.MethodGet, path, "", nil)
	if got.status != fiber.StatusOK || got.header.Get("Cache-Control") != "no-store" || len(got.People) != 2 || got.People[0]["email"] != ayseKaya.Email ||
		got.Vars["Subject"] != "GECEKODU başvuruları açıldı" || !strings.Contains(got.raw, `"template_name":"Serbest Gönderim"`) ||
		!strings.Contains(got.raw, `"category":"club:duyuru"`) || !strings.Contains(got.raw, `"scheduled_at":"2027-03-01T`) {
		t.Errorf("GET my draft = %d %s", got.status, got.raw)
	}
	if want := got.Updated.AddDate(0, 0, 30); !got.Expires.Equal(want) {
		t.Errorf("expires at %s, want 30 days after its last write: %s", got.Expires, want)
	}
	mine := w.ask(owner, http.MethodGet, "", "", nil)
	if mine.status != fiber.StatusOK || mine.header.Get("X-Total-Count") != "1" || mine.header.Get("Cache-Control") != "no-store" ||
		!strings.Contains(mine.raw, `"recipient_count":2`) || !strings.Contains(mine.raw, `"subject":"GECEKODU başvuruları açıldı"`) ||
		strings.Contains(mine.raw, ayseKaya.Email) || strings.Contains(mine.raw, "body_variables") || strings.Contains(mine.raw, "BodyHtml") {
		t.Errorf("my drafts = %d %s, want the one by its subject, without its people and text", mine.status, mine.raw)
	}

	if theirs := w.ask(other, http.MethodGet, "", "", nil); theirs.raw != "[]" {
		t.Errorf("another's list = %s, want none", theirs.raw)
	}
	w.want("another's GET", w.ask(other, http.MethodGet, path, "", nil), 404, "server.not_found")
	w.want("another's PUT at the revision", w.ask(other, http.MethodPut, path, "", map[string]any{"revision": 1}), 404, "server.not_found")
	w.want("another's PUT as a new draft", w.ask(other, http.MethodPut, path, "", map[string]any{}), 404, "server.not_found")
	w.want("another's send", w.send(other, path, "k", 1), 404, "server.not_found")
	w.want("another's DELETE", w.ask(other, http.MethodDelete, path, "", nil), 404, "server.not_found")
	if again := w.ask(owner, http.MethodGet, path, "", nil); again.raw != got.raw {
		t.Errorf("another person changed the draft: %s", again.raw)
	}

	w.want("DELETE my draft", w.ask(owner, http.MethodDelete, path, "", nil), 204, "")
	w.want("GET it after", w.ask(owner, http.MethodGet, path, "", nil), 404, "server.not_found")
	w.want("DELETE it again", w.ask(owner, http.MethodDelete, path, "", nil), 404, "server.not_found")
	w.want("a stale tab's PUT", w.ask(owner, http.MethodPut, path, "", map[string]any{"revision": 1}), 404, "server.not_found")
	if w.sends() != 0 || w.drafts() != 0 {
		t.Errorf("%d sends and %d drafts left, want none", w.sends(), w.drafts())
	}

	// A service has no drafts, whatever its roles.
	request := httptest.NewRequest(http.MethodGet, "/v1/mail_task_drafts", nil)
	request.Header.Set("Authorization", "Bearer "+bearer(t, uuid.NewString(), true, canSend...))
	response, err := w.app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := io.ReadAll(response.Body); response.StatusCode != fiber.StatusForbidden || !strings.Contains(string(raw), "mail_task_draft.person_required") {
		t.Errorf("a service's list = %d %s", response.StatusCode, raw)
	}
}

func TestADraftsSubject(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSubmit}
	for name, tc := range map[string]struct {
		variables map[string]any
		want      string
	}{
		"a text":                {map[string]any{"Subject": " \tBahar şenliği\n"}, "Bahar şenliği"},
		"200 characters of 201": {map[string]any{"Subject": strings.Repeat("ş", 201)}, strings.Repeat("ş", 200)},
		"spaces":                {map[string]any{"Subject": "  "}, ""},
		"a number":              {map[string]any{"Subject": 5}, ""},
		"null":                  {map[string]any{"Subject": nil}, ""},
		"an object":             {map[string]any{"Subject": map[string]any{"a": "b"}}, ""},
		"none":                  {map[string]any{"Heading": "Başlık"}, ""},
	} {
		path := "/" + uuid.NewString()
		w.want("PUT "+name, w.ask(me, http.MethodPut, path, "", map[string]any{"body_variables": tc.variables}), 201, "")
		var list []struct {
			Subject *string `json:"subject"`
		}
		raw := w.ask(me, http.MethodGet, "", "", nil).raw
		if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list) != 1 {
			t.Fatalf("%s: my drafts = %s: %v", name, raw, err)
		}
		if got := list[0].Subject; (got == nil) != (tc.want == "") || (got != nil && *got != tc.want) {
			t.Errorf("%s: subject in %s, want %q", name, raw, tc.want)
		}
		w.want("DELETE "+name, w.ask(me, http.MethodDelete, path, "", nil), 204, "")
	}
}

// The answer to a write is that write: a tab whose answer named the next one's
// revision would overwrite it unseen.
func TestAWriteAnswersItself(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSubmit}
	at := func(revision int, subject string) map[string]any {
		return map[string]any{"revision": revision, "template_id": w.freeBasic.ID, "body_variables": map[string]any{"Subject": subject}}
	}
	path := w.save(me, at(0, "ilk"))

	// The same write twice: the second finds the draft as it says already.
	for _, name := range []string{"a write", "the same write again"} {
		// Whoever reads the draft with its template's name waits for this lock.
		hold, err := w.store.Conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hold.Exec(t.Context(), `LOCK TABLE templates IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		answer := make(chan draftResponse, 1)
		go func() { answer <- w.ask(me, http.MethodPut, path, "", at(1, "benim")) }()
		for deadline := time.Now().Add(20 * time.Second); w.count(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`) == 0; {
			if time.Now().After(deadline) {
				t.Fatalf("%s: nobody waits for the templates", name)
			}
			time.Sleep(20 * time.Millisecond)
		}
		// Another tab writes now, if it can.
		tab, err := w.store.Conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tab.Exec(t.Context(), `SET LOCAL lock_timeout = '200ms'`); err != nil {
			t.Fatal(err)
		}
		if _, err = tab.Exec(t.Context(), `UPDATE mail_task_drafts SET revision = revision + 1 WHERE id = $1::uuid`, path[1:]); err == nil {
			err = tab.Commit(t.Context())
		} else {
			err = tab.Rollback(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := hold.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := <-answer; got.status != fiber.StatusOK || got.Rev != 2 || got.Vars["Subject"] != "benim" {
			t.Errorf("%s = %d %s, want its own revision, 2", name, got.status, got.raw)
		}
	}
}

func TestTwoTabsDoNotOverwriteADraftSilently(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSubmit}
	at := func(revision int, subject string) map[string]any {
		return map[string]any{"revision": revision, "template_id": w.freeBasic.ID, "body_variables": map[string]any{"Subject": subject}}
	}
	path := w.save(me, at(0, "ilk"))

	first := w.ask(me, http.MethodPut, path, "", at(1, "birinci sekme"))
	if first.status != fiber.StatusOK || first.Rev != 2 {
		t.Fatalf("the first tab = %d %s, want 200 at revision 2", first.status, first.raw)
	}
	stale := w.ask(me, http.MethodPut, path, "", at(1, "ikinci sekme"))
	w.want("the second tab at the old revision", stale, 409, "mail_task_draft.changed")
	if stale.Params["revision"] != float64(2) {
		t.Errorf("params = %v, want the current revision", stale.Params)
	}
	w.want("a new draft at its id", w.ask(me, http.MethodPut, path, "", at(0, "başka")), 409, "mail_task_draft.changed")
	if got := w.ask(me, http.MethodGet, path, "", nil); got.Vars["Subject"] != "birinci sekme" || got.Rev != 2 {
		t.Errorf("the draft is %s", got.raw)
	}

	// A write whose answer was lost, sent again as it was.
	again := w.ask(me, http.MethodPut, path, "", at(1, "birinci sekme"))
	if again.status != fiber.StatusOK || again.Rev != 2 || w.drafts() != 1 {
		t.Errorf("the same write again = %d %s, want the draft as it is", again.status, again.raw)
	}
	fresh := "/" + uuid.NewString()
	for _, status := range []int{fiber.StatusCreated, fiber.StatusOK} {
		if got := w.ask(me, http.MethodPut, fresh, "", at(0, "yeni")); got.status != status || got.Rev != 1 {
			t.Errorf("a first write = %d %s, want %d at revision 1", got.status, got.raw, status)
		}
	}

	// Writers at once: one of them wins.
	var wg sync.WaitGroup
	statuses := make([]int, 6)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i] = w.ask(me, http.MethodPut, path, "", at(2, fmt.Sprintf("yazan %d", i))).status
		}()
	}
	wg.Wait()
	slices.Sort(statuses)
	if want := []int{200, 409, 409, 409, 409, 409}; !reflect.DeepEqual(statuses, want) {
		t.Errorf("six writers at once = %v, want %v", statuses, want)
	}
}

func TestWhatADraftTakes(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSubmit}
	put := func(body map[string]any) draftResponse {
		return w.ask(me, http.MethodPut, "/"+uuid.NewString(), "", body)
	}
	// Unfinished is what a draft is for: nothing at all is one too.
	if got := put(map[string]any{}); got.status != fiber.StatusCreated || len(got.People) != 0 || !strings.Contains(got.raw, `"body_variables":{}`) {
		t.Errorf("an empty draft = %d %s, want 201", got.status, got.raw)
	}
	w.want("a list and people", put(with(w.listSend(), map[string]any{"recipients": []approvalRecipient{ayseKaya}})), 400, "validation.error")
	w.want("no address", put(map[string]any{"recipients": []approvalRecipient{{Email: "ayse"}}}), 400, "validation.error")
	w.want("an address twice", put(map[string]any{"recipients": []approvalRecipient{ayseKaya, {Email: strings.ToUpper(ayseKaya.Email)}}}), 400, "validation.error")
	many := make([]approvalRecipient, 101)
	for i := range many {
		many[i].Email = fmt.Sprintf("kisi%d@example.com", i)
	}
	w.want("101 people", put(map[string]any{"recipients": many}), 400, "validation.error")
	// What a draft does not know is refused: kept without it, it would be sent
	// without it.
	w.want("an unknown field", put(map[string]any{"attachments": []string{"program.pdf"}}), 400, "validation.error")
	w.want("an unknown field of the inbox's", put(map[string]any{"inbox": map[string]any{"baslik": "x"}}), 400, "validation.error")
	if n := w.drafts(); n != 1 {
		t.Errorf("%d drafts, want the empty one alone", n)
	}
	w.want("a NUL character", put(map[string]any{"body_variables": map[string]any{"Subject": "a\x00b"}}), 400, "validation.error")
	if big := put(map[string]any{"body_variables": map[string]any{"BodyHtml": strings.Repeat("a", 512<<10)}}); big.status != 413 || big.Code != "mail_task_draft.too_large" {
		t.Errorf("a draft over 512 KB = %d %.200s", big.status, big.raw)
	}

	// Who may neither send nor submit writes none, but still reads theirs.
	w.want("a member's PUT", w.ask(me.now("skynotify:access"), http.MethodPut, "/"+uuid.NewString(), "", map[string]any{}), 403, "server.forbidden")
	w.want("their list", w.ask(me.now("skynotify:access"), http.MethodGet, "", "", nil), 200, "")

	// The limit is a person's, and holds for writes at once.
	w.exec(`INSERT INTO mail_task_drafts (id, owner_sub) SELECT gen_random_uuid(), $1 FROM generate_series(1, 47)`, me.sub)
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[string]int{}
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := put(map[string]any{})
			mu.Lock()
			defer mu.Unlock()
			codes[fmt.Sprintf("%d %s", got.status, got.Code)]++
		}()
	}
	wg.Wait()
	if want := map[string]int{"201 ": 2, "409 mail_task_draft.too_many": 3}; !reflect.DeepEqual(codes, want) {
		t.Errorf("five new drafts at 48 of 50 = %v, want %v", codes, want)
	}
	if n := w.drafts(); n != 50 {
		t.Errorf("%d drafts, want 50", n)
	}
	if other := w.ask(draftPerson{uuid.NewString(), canSubmit}, http.MethodPut, "/"+uuid.NewString(), "", map[string]any{}); other.status != fiber.StatusCreated {
		t.Errorf("another's first draft = %d %s", other.status, other.raw)
	}
}

func TestADraftIsSentOnce(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSend}

	t.Run("to a list", func(t *testing.T) {
		before := w.sends()
		path := w.save(me, with(w.listSend(), duyuruFields))
		w.want("without a key", w.send(me, path, "", 1), 400, "mail_task_draft.idempotency_key_required")
		w.want("at another revision", w.send(me, path, "a", 2), 409, "mail_task_draft.changed")

		sent := w.send(me, path, "a", 1)
		if sent.status != fiber.StatusCreated || len(sent.Tasks) != 1 || sent.header.Get("Cache-Control") != "no-store" {
			t.Fatalf("send = %d %s, want 201 with one send", sent.status, sent.raw)
		}
		if n := w.count(`SELECT count(*) FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id
		                 WHERE t.id = $1 AND t.sent_by = $2 AND t.mail_list_id = $3 AND t.category = 'club:duyuru'`, sent.Tasks[0].ID, me.sub, w.list.ID); n != 2 {
			t.Errorf("%d rows of the draft's send, want the list's two", n)
		}
		w.want("the draft after", w.ask(me, http.MethodGet, path, "", nil), 404, "server.not_found")

		// The answer was lost: the same key gets it again.
		again := w.send(me, path, "a", 1)
		if again.status != fiber.StatusCreated || again.raw != sent.raw || again.header.Get("Idempotent-Replayed") != "true" {
			t.Errorf("the same key again = %d %s, want the first answer %s", again.status, again.raw, sent.raw)
		}
		other := w.send(me, path, "b", 1)
		w.want("another key", other, 409, "mail_task_draft.sent")
		if !strings.Contains(other.raw, sent.Tasks[0].ID.String()) {
			t.Errorf("%s does not name the send", other.raw)
		}
		w.want("a stale tab's write", w.ask(me, http.MethodPut, path, "", map[string]any{"revision": 1}), 409, "mail_task_draft.sent")
		w.want("a new draft at its id", w.ask(me, http.MethodPut, path, "", map[string]any{}), 409, "mail_task_draft.sent")
		next := w.save(me, with(w.listSend(), duyuruFields))
		w.want("the key for another draft", w.send(me, next, "a", 1), 422, "mail_task_draft.idempotency_key_reused")

		// Another person's draft at the id of one that was sent sends nothing.
		another := draftPerson{uuid.NewString(), canSend}
		w.want("another's new draft at its id", w.ask(another, http.MethodPut, path, "", with(w.listSend(), duyuruFields)), 201, "")
		w.want("sending it", w.send(another, path, "a", 1), 404, "server.not_found")
		if n := w.sends() - before; n != 1 {
			t.Errorf("%d sends, want 1", n)
		}
	})

	t.Run("to people, each a send of their own", func(t *testing.T) {
		before := w.sends()
		path := w.save(me.now(canPeople...), with(w.peopleSend(ayseKaya, mehmetDemir), duyuruFields))
		sent := w.send(me.now(canPeople...), path, "kisiler", 1)
		if sent.status != fiber.StatusCreated || len(sent.Tasks) != 2 || w.sends()-before != 2 {
			t.Fatalf("send = %d %s and %d sends, want two", sent.status, sent.raw, w.sends()-before)
		}
		for i, to := range []approvalRecipient{ayseKaya, mehmetDemir} {
			if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = $2 AND recipient_full_name = $3`,
				sent.Tasks[i].ID, to.Email, to.FullName); n != 1 {
				t.Errorf("send %d has %d rows to %s, want 1", i, n, to.Email)
			}
		}
		if kinds := w.count(`SELECT count(*) FROM mail_tasks WHERE id = ANY($1) AND mail_task_kind(id) = 'single' AND sent_by_service = false`,
			[]uuid.UUID{sent.Tasks[0].ID, sent.Tasks[1].ID}); kinds != 2 {
			t.Errorf("%d of the two read as a person's single mail", kinds)
		}
	})

	t.Run("all of its people or none", func(t *testing.T) {
		before := w.sends()
		path := w.save(me, with(w.peopleSend(ayseKaya, mehmetDemir), duyuruFields))
		w.exec(`CREATE FUNCTION refuse_mehmet() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
		w.exec(`CREATE TRIGGER refuse_mehmet BEFORE INSERT ON mail_queue FOR EACH ROW WHEN (NEW.recipient_email = '` + mehmetDemir.Email + `') EXECUTE FUNCTION refuse_mehmet()`)
		if got := w.send(me, path, "yarim", 1); got.status != fiber.StatusInternalServerError {
			t.Errorf("a send that fails half way = %d %s", got.status, got.raw)
		}
		if w.sends() != before {
			t.Errorf("%d sends were left of it", w.sends()-before)
		}
		w.exec(`DROP TRIGGER refuse_mehmet ON mail_queue`)
		if got := w.send(me, path, "yarim", 1); got.status != fiber.StatusCreated || len(got.Tasks) != 2 {
			t.Errorf("the same send after = %d %s, want 201: the draft and the key are as they were", got.status, got.raw)
		}
	})

	t.Run("by requests at once", func(t *testing.T) {
		for name, key := range map[string]func(int) string{
			"the same key": func(int) string { return "birlikte" },
			"their own":    func(i int) string { return fmt.Sprintf("ayri-%d", i) },
		} {
			before := w.sends()
			path := w.save(me, with(w.listSend(), duyuruFields))
			var wg sync.WaitGroup
			answers := make([]draftResponse, 6)
			for i := range answers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					answers[i] = w.send(me, path, key(i), 1)
				}()
			}
			wg.Wait()
			created := 0
			for _, a := range answers {
				switch {
				case a.status == fiber.StatusCreated:
					created++
				case a.Code != "mail_task_draft.sent":
					t.Errorf("%s: %d %s", name, a.status, a.raw)
				}
			}
			if want := map[string]int{"the same key": 6, "their own": 1}[name]; created != want || w.sends()-before != 1 {
				t.Errorf("%s: %d answered 201 and %d sends, want %d and 1", name, created, w.sends()-before, want)
			}
		}
	})
}

func TestADraftWithATimeIsScheduled(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSend}
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	timed := map[string]any{"scheduled_at": later.Format(time.RFC3339)}

	for name, content := range map[string]map[string]any{
		"a list":  w.listSend(),
		"a group": with(w.listSend(), map[string]any{"mail_list_id": w.group}),
		"people":  w.peopleSend(ayseKaya, mehmetDemir),
	} {
		want := 1
		if name == "people" {
			want = 2
		}
		path := w.save(me, with(with(content, duyuruFields), timed))
		sent := w.send(me, path, "zamanli:"+strings.ReplaceAll(name, " ", "-"), 1)
		if sent.status != fiber.StatusCreated || len(sent.Tasks) != want {
			t.Fatalf("%s = %d %s, want %d sends", name, sent.status, sent.raw, want)
		}
		for _, task := range sent.Tasks {
			if task.Status != "scheduled" || task.ScheduledAt == nil || !task.ScheduledAt.Equal(later) {
				t.Errorf("%s answers %s, want scheduled for %s", name, sent.raw, later)
			}
			if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND schedule_state = 'scheduled' AND scheduled_at = $2
			                 AND NOT EXISTS (SELECT 1 FROM mail_queue q WHERE q.task_id = mail_tasks.id)`, task.ID, later); n != 1 {
				t.Errorf("%s: the send is not waiting for its time", name)
			}
		}
		if n := w.count(`SELECT count(*) FROM mail_task_drafts WHERE id = $1::uuid`, path[1:]); n != 0 {
			t.Errorf("%s: the draft is still there", name)
		}
	}

	// A time that has passed while the draft waited is told, and it stays.
	past := w.save(me, with(with(w.listSend(), duyuruFields), map[string]any{"scheduled_at": time.Now().Add(-time.Hour).Format(time.RFC3339)}))
	w.want("a time that has passed", w.send(me, past, "gecmis", 1), 400, "schedule.too_soon")
	w.want("its draft", w.ask(me, http.MethodGet, past, "", nil), 200, "")
	// Who could not cancel it afterwards does not schedule it.
	person := me.now(canPeople...)
	mine := w.save(person, with(with(w.peopleSend(ayseKaya), duyuruFields), timed))
	w.want("a time without the role to cancel", w.send(person, mine, "iptal", 1), 403, "schedule.not_allowed")
}

func TestWhatKeepsADraftFromBeingSent(t *testing.T) {
	w := newDraftWorld(t)
	me := draftPerson{uuid.NewString(), canSend}
	list := with(w.listSend(), duyuruFields)
	emptyList, err := w.store.CreateMailingList(t.Context(), "Boş liste")
	if err != nil {
		t.Fatal(err)
	}
	before := w.sends()

	// A role taken back: the draft is read, and not sent.
	path := w.save(me, list)
	for name, roles := range map[string][]string{"to people only": canPeople, "to submit only": canSubmit, "none": {"skynotify:access"}} {
		w.want("a list with the role "+name, w.send(me.now(roles...), path, "yetki", 1), 403, "server.forbidden")
		w.want("reading it", w.ask(me.now(roles...), http.MethodGet, path, "", nil), 200, "")
	}

	for name, tc := range map[string]struct {
		draft   map[string]any
		status  int
		code    string
		missing []any
	}{
		"an empty draft":  {map[string]any{}, 422, "mail_task_draft.incomplete", []any{"template_id", "audience"}},
		"no audience":     {map[string]any{"template_id": w.freeBasic.ID}, 422, "mail_task_draft.incomplete", []any{"audience"}},
		"no template now": {with(list, map[string]any{"template_id": uuid.New()}), 422, "mail_task_draft.template_unavailable", nil},
		"an empty list":   {with(list, map[string]any{"mail_list_id": emptyList.ID}), 422, "mail_task_draft.audience_unavailable", nil},
		"no such group":   {with(list, map[string]any{"mail_list_id": uuid.New()}), 422, "mail.audience_unavailable", nil},
		"no text yet": {with(list, map[string]any{"body_variables": map[string]any{"Heading": "Başlık"}}), 400, "schedule.variables_missing",
			[]any{"BodyHtml", "Subject"}},
		"no purpose's category": {with(list, map[string]any{"category": nil}), 400, "mail_task.category_required", nil},
	} {
		path := w.save(me, tc.draft)
		got := w.send(me, path, "eksik", 1)
		w.want(name, got, tc.status, tc.code)
		if tc.missing != nil && !reflect.DeepEqual(got.Params["missing"], tc.missing) {
			t.Errorf("%s misses %v, want %v", name, got.Params["missing"], tc.missing)
		}
		if kept := w.ask(me, http.MethodGet, path, "", nil); kept.status != fiber.StatusOK || kept.Rev != 1 {
			t.Errorf("%s: the draft after = %d %s, want it as it was", name, kept.status, kept.raw)
		}
	}
	w.core.mu.Lock()
	w.core.down = true
	w.core.mu.Unlock()
	w.want("core not answering", w.send(me, path, "core", 1), 503, "mail_task.preference_unavailable")
	if w.sends() != before {
		t.Errorf("%d sends were made of drafts that were refused", w.sends()-before)
	}
}

// A draft keeps where its send is to go and what the inbox is to say, and its
// send goes there by the send routes' own rules: one to the inbox alone queues
// no mail.
func TestADraftKeepsItsChannels(t *testing.T) {
	w := draftsOf(inboxGroupWorld(t, true), handlers.WithManualInbox(true))
	me := draftPerson{uuid.NewString(), canSend}
	want := []string{kutuAyse, kutuMehmet, kutuVeli}

	t.Run("the inbox alone", func(t *testing.T) {
		draft := w.groupSend("inbox")
		delete(draft, "body_variables")
		path := w.save(me, draft)
		if got := w.ask(me, http.MethodGet, path, "", nil); !strings.Contains(got.raw, `"channels":["inbox"]`) ||
			!strings.Contains(got.raw, `"inbox":{"title":"Buluşma cuma günü","summary":"Saat 18.00","link":"/events/1"}`) {
			t.Errorf("the draft reads %s", got.raw)
		}
		if list := w.ask(me, http.MethodGet, "", "", nil); !strings.Contains(list.raw, `"channels":["inbox"]`) || strings.Contains(list.raw, "Buluşma") {
			t.Errorf("my drafts = %s, want the channels without the text", list.raw)
		}
		sent := w.send(me, path, "kutu", 1)
		if sent.status != fiber.StatusCreated || len(sent.Tasks) != 1 {
			t.Fatalf("send = %d %s, want 201 with one send", sent.status, sent.raw)
		}
		if n := w.count(`SELECT count(*) FROM mail_queue`); n != 0 {
			t.Errorf("%d mails were queued", n)
		}
		if got := inboxPeople(t, w.store, sent.Tasks[0].ID); !slices.Equal(got, want) {
			t.Errorf("items to %v, want %v", got, want)
		}
		if again := w.send(me, path, "kutu", 1); again.status != fiber.StatusCreated || w.count(`SELECT count(*) FROM inbox_items`) != 3 {
			t.Errorf("the same send again = %d %s, want the first answer and no new item", again.status, again.raw)
		}
	})

	t.Run("both", func(t *testing.T) {
		sent := w.send(me, w.save(me, w.groupSend("email", "inbox")), "ikisi", 1)
		if sent.status != fiber.StatusCreated {
			t.Fatalf("send = %d %s", sent.status, sent.raw)
		}
		task := sent.Tasks[0].ID
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, task); n != 5 || !slices.Equal(inboxPeople(t, w.store, task), want) {
			t.Errorf("%d mails and items to %v, want 5 and %v", n, inboxPeople(t, w.store, task), want)
		}
	})

	t.Run("at a time", func(t *testing.T) {
		sent := w.send(me, w.save(me, with(w.groupSend("inbox"), map[string]any{"scheduled_at": at(time.Hour)})), "zamanli", 1)
		if sent.status != fiber.StatusCreated || sent.Tasks[0].Status != "scheduled" {
			t.Fatalf("send = %d %s", sent.status, sent.raw)
		}
		task := sent.Tasks[0].ID
		if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND channels = '{inbox}' AND inbox IS NOT NULL`, task); n != 1 || len(inboxPeople(t, w.store, task)) != 0 {
			t.Error("the send is not waiting to write its items")
		}
	})

	t.Run("a write that differs in them alone", func(t *testing.T) {
		draft := w.groupSend("inbox")
		path := w.save(me, draft)
		if again := w.ask(me, http.MethodPut, path, "", draft); again.status != fiber.StatusOK || again.Rev != 1 {
			t.Errorf("the same first write = %d %s, want the draft as it is", again.status, again.raw)
		}
		for name, other := range map[string]map[string]any{
			"channels": {"channels": []string{"email", "inbox"}}, "text": {"inbox": map[string]any{"title": "Başka"}},
		} {
			w.want("another "+name, w.ask(me, http.MethodPut, path, "", with(draft, other)), 409, "mail_task_draft.changed")
		}
	})

	t.Run("refused", func(t *testing.T) {
		text := map[string]any{"channels": []string{"inbox"}, "inbox": map[string]any{"title": "x"}}
		before := w.sends()
		for name, tc := range map[string]struct {
			draft map[string]any
			code  string
		}{
			"to a list":       {with(with(w.listSend(), duyuruFields), text), "send.inbox_needs_accounts"},
			"to people":       {with(with(w.peopleSend(ayseKaya), duyuruFields), text), "send.inbox_needs_accounts"},
			"without a text":  {with(w.groupSend("inbox"), map[string]any{"inbox": nil}), "send.inbox_invalid"},
			"to no channel":   {with(w.groupSend(), map[string]any{"channels": []string{}}), "send.channels_invalid"},
			"a text for mail": {with(w.groupSend("email"), map[string]any{"inbox": map[string]any{"title": "x"}}), "send.inbox_unused"},
		} {
			path := w.save(me, tc.draft)
			w.want(name, w.send(me, path, "red", 1), 400, tc.code)
			if kept := w.ask(me, http.MethodGet, path, "", nil); kept.status != fiber.StatusOK || kept.Rev != 1 {
				t.Errorf("%s: the draft after = %d %s, want it as it was", name, kept.status, kept.raw)
			}
		}
		if n := w.sends() - before; n != 0 {
			t.Errorf("%d sends were made of them", n)
		}
	})

	// Turned off, a draft that names the inbox is neither written nor sent, and
	// one that does not is what it was.
	t.Run("off", func(t *testing.T) {
		waiting := w.save(me, w.groupSend("inbox"))
		off := draftsOf(w.scheduleWorld, handlers.WithManualInbox(false))
		before := w.sends()
		off.want("a new draft", off.ask(me, http.MethodPut, "/"+uuid.NewString(), "", off.groupSend("inbox")), 400, "send.inbox_not_enabled")
		off.want("the waiting one's send", off.send(me, waiting, "kapali", 1), 400, "send.inbox_not_enabled")
		off.want("the waiting one", off.ask(me, http.MethodGet, waiting, "", nil), 200, "")
		if n := off.sends() - before; n != 0 {
			t.Errorf("%d sends were made", n)
		}
		if sent := off.send(me, off.save(me, off.groupSend("email")), "posta", 1); sent.status != fiber.StatusCreated {
			t.Errorf("a draft of a mail = %d %s", sent.status, sent.raw)
		}
	})
}
