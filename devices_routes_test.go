package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/accessgate"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/migrations"
	"github.com/skylab-kulubu/skynotify-backend/internal/testpostgres"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// /v1/me/devices through the chain and the configuration production uses, on
// a real database: a person registers, lists and deletes their own phones.

type deviceWorld struct {
	t     *testing.T
	store *database.Store
	app   *fiber.App
}

func newDeviceWorld(t *testing.T) *deviceWorld {
	t.Helper()
	postgres := testpostgres.StartDatabase(t)
	if _, err := migrations.Run(context.Background(), postgres.URL, 0); err != nil {
		t.Fatal(err)
	}
	store := database.NewStore(postgres.Pool)
	app := fiber.New(newFiberConfig(validator.NewStructValidator(), nil))
	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	registerDeviceRoutes(app, auth, nil, handlers.NewDeviceHandler(store))
	protectedAPI(app, auth, nil)
	return &deviceWorld{t: t, store: store, app: app}
}

func (w *deviceWorld) call(token, method, path, body string) (int, string, http.Header) {
	w.t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(raw), response.Header
}

// device is a PUT body: an iPhone with token, changed fields over it.
func device(token string, changed ...map[string]any) string {
	body := map[string]any{"app": "skyapp", "platform": "ios", "token_kind": "fid", "token": token,
		"os_permission": "granted", "app_version": "0.2.0", "locale": "tr"}
	for _, fields := range changed {
		for k, v := range fields {
			body[k] = v
		}
	}
	raw, _ := json.Marshal(body)
	return string(raw)
}

func (w *deviceWorld) put(person, id uuid.UUID, body string) handlers.Device {
	w.t.Helper()
	status, raw, header := w.call(personToken(w.t, person, "skynotify"), http.MethodPut, "/v1/me/devices/"+id.String(), body)
	var got handlers.Device
	if status != fiber.StatusOK || json.Unmarshal([]byte(raw), &got) != nil || header.Get("Cache-Control") != "no-store" {
		w.t.Fatalf("PUT %s: %d %s", id, status, raw)
	}
	return got
}

// ids are the person's devices as GET lists them.
func (w *deviceWorld) ids(person uuid.UUID) []uuid.UUID {
	w.t.Helper()
	status, raw, header := w.call(personToken(w.t, person, "skynotify"), http.MethodGet, "/v1/me/devices", "")
	var list handlers.DeviceList
	if status != fiber.StatusOK || json.Unmarshal([]byte(raw), &list) != nil || header.Get("Cache-Control") != "no-store" {
		w.t.Fatalf("GET: %d %s", status, raw)
	}
	ids := make([]uuid.UUID, len(list.Items))
	for i, item := range list.Items {
		ids[i] = item.ID
	}
	return ids
}

func (w *deviceWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *deviceWorld) count(sql string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.store.Conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// A person registers, refreshes, lists and deletes their own phone; another
// person neither sees nor deletes it, and is not told it is there.
func TestAPersonRegistersRefreshesAndDeletesTheirOwnDevice(t *testing.T) {
	w := newDeviceWorld(t)
	if _, raw, _ := w.call(personToken(t, personAyse, "skynotify"), http.MethodGet, "/v1/me/devices", ""); raw != `{"items":[]}` {
		t.Errorf("no device: %s", raw)
	}
	phone := uuid.New()
	first := w.put(personAyse, phone, device("ayse-fid"))
	if first.ID != phone || first.App != "skyapp" || first.Platform != "ios" || first.OSPermission != "granted" || first.AppVersion != "0.2.0" ||
		first.CreatedAt.IsZero() || !first.LastSeenAt.Equal(first.CreatedAt) {
		t.Errorf("registered %+v", first)
	}
	// As if the app was last opened a month ago.
	w.exec(`UPDATE device_registrations SET created_at = created_at - interval '30 days', last_seen_at = last_seen_at - interval '30 days'`)
	again := w.put(personAyse, phone, device("ayse-fid-2", map[string]any{"os_permission": "denied", "app_version": "0.3.0"}))
	if again.OSPermission != "denied" || again.AppVersion != "0.3.0" || again.LastSeenAt.Before(first.LastSeenAt) ||
		!again.CreatedAt.Equal(first.CreatedAt.Add(-30*24*time.Hour)) {
		t.Errorf("refreshed %+v, first %+v", again, first)
	}
	if n := w.count(`SELECT count(*) FROM device_registrations WHERE user_id = $1 AND token = 'ayse-fid-2'`, personAyse); n != 1 {
		t.Errorf("rows with the new token = %d, want 1", n)
	}

	if got := w.ids(personMehmet); len(got) != 0 {
		t.Errorf("Mehmet sees %v", got)
	}
	path := "/v1/me/devices/" + phone.String()
	if status, raw, _ := w.call(personToken(t, personMehmet, "skynotify"), http.MethodDelete, path, ""); status != fiber.StatusNoContent || raw != "" {
		t.Errorf("DELETE of another's device: %d %s", status, raw)
	}
	if got := w.ids(personAyse); !reflect.DeepEqual(got, []uuid.UUID{phone}) {
		t.Fatalf("Ayşe's devices after Mehmet's DELETE: %v", got)
	}
	for range 2 {
		if status, raw, _ := w.call(personToken(t, personAyse, "skynotify"), http.MethodDelete, path, ""); status != fiber.StatusNoContent || raw != "" {
			t.Errorf("DELETE: %d %s", status, raw)
		}
	}
	if n := w.count(`SELECT count(*) FROM device_registrations`); n != 0 {
		t.Errorf("%d rows left", n)
	}
}

// The same phone with another account, by its id or by its token, is the new
// account's and no longer the old one's; the new one does not learn when the
// old one registered it.
func TestADeviceThatChangesAccountsLeavesTheOldOne(t *testing.T) {
	w := newDeviceWorld(t)
	phone, other := uuid.New(), uuid.New()
	w.put(personAyse, phone, device("same-token"))
	w.exec(`UPDATE device_registrations SET created_at = created_at - interval '30 days'`)

	moved := w.put(personMehmet, phone, device("new-token"))
	if time.Since(moved.CreatedAt) > time.Hour {
		t.Errorf("Mehmet is told when Ayşe registered the phone: %s", moved.CreatedAt)
	}
	if ayse, mehmet := w.ids(personAyse), w.ids(personMehmet); len(ayse) != 0 || !reflect.DeepEqual(mehmet, []uuid.UUID{phone}) {
		t.Fatalf("same id: Ayşe %v, Mehmet %v", ayse, mehmet)
	}

	// Reinstalled: a new id, the token as before.
	w.put(personZeynep, other, device("new-token"))
	if mehmet, zeynep := w.ids(personMehmet), w.ids(personZeynep); len(mehmet) != 0 || !reflect.DeepEqual(zeynep, []uuid.UUID{other}) {
		t.Fatalf("same token: Mehmet %v, Zeynep %v", mehmet, zeynep)
	}
	if n := w.count(`SELECT count(*) FROM device_registrations`); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}

	// Several accounts at once: one of them has the phone, and nobody an error.
	var wg sync.WaitGroup
	for _, person := range []uuid.UUID{personAyse, personMehmet, personZeynep, personGone} {
		token := personToken(t, person, "skynotify")
		wg.Go(func() {
			if status, raw, _ := w.call(token, http.MethodPut, "/v1/me/devices/"+uuid.NewString(), device("new-token")); status != fiber.StatusOK {
				t.Errorf("concurrent PUT: %d %s", status, raw)
			}
		})
	}
	wg.Wait()
	if n := w.count(`SELECT count(*) FROM device_registrations`); n != 1 {
		t.Errorf("%d rows after concurrent PUTs, want 1", n)
	}
}

// The eleventh device takes the place of the one unseen the longest.
func TestAPersonHasAtMostTenDevices(t *testing.T) {
	w := newDeviceWorld(t)
	var phones []uuid.UUID
	for i := range database.DevicesPerPerson {
		id := uuid.New()
		phones = append(phones, id)
		w.put(personAyse, id, device(fmt.Sprintf("token-%d", i)))
		w.exec(`UPDATE device_registrations SET last_seen_at = now() - $2 * interval '1 day' WHERE id = $1`, id, 20-i)
	}
	w.put(personMehmet, uuid.New(), device("mehmet"))
	w.put(personAyse, phones[0], device("token-0")) // seen now: phones[1] is the longest unseen
	eleventh := uuid.New()
	w.put(personAyse, eleventh, device("token-11"))

	got := w.ids(personAyse)
	if len(got) != database.DevicesPerPerson || got[0] != eleventh || got[1] != phones[0] {
		t.Fatalf("devices %v", got)
	}
	for _, id := range got {
		if id == phones[1] {
			t.Errorf("the longest unseen device stayed")
		}
	}
	if got := w.ids(personMehmet); len(got) != 1 {
		t.Errorf("Mehmet's devices %v", got)
	}
}

// What is not a device is refused with the field that is wrong, and neither
// an answer nor a log line ever holds the token.
func TestADeviceIsCheckedAndItsTokenIsNeverShown(t *testing.T) {
	sink := &lockedBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(sink)
	t.Cleanup(func() { log.Logger = previous })
	w := newDeviceWorld(t)
	token := personToken(t, personAyse, "skynotify")
	const secret = "gizli-belirtec"
	path := "/v1/me/devices/" + uuid.NewString()
	var shown strings.Builder

	for name, c := range map[string]struct{ path, body, field string }{
		"app":               {path, device(secret, map[string]any{"app": "baska"}), "app"},
		"platform":          {path, device(secret, map[string]any{"platform": "web"}), "platform"},
		"token kind":        {path, device(secret, map[string]any{"token_kind": "apns"}), "token_kind"},
		"no token":          {path, device(""), "token"},
		"a space in token":  {path, device(secret + " x"), "token"},
		"a letter like ş":   {path, device(secret + "ş"), "token"},
		"a control letter":  {path, device(secret + "\n"), "token"},
		"a long token":      {path, device(strings.Repeat("x", 4097)), "token"},
		"permission":        {path, device(secret, map[string]any{"os_permission": "maybe"}), "os_permission"},
		"app version":       {path, device(secret, map[string]any{"app_version": strings.Repeat("1", 65)}), "app_version"},
		"locale":            {path, device(secret, map[string]any{"locale": strings.Repeat("t", 36)}), "locale"},
		"a malformed id":    {"/v1/me/devices/telefon", device(secret), "id"},
		"the nil id":        {"/v1/me/devices/" + uuid.Nil.String(), device(secret), "id"},
		"a number as token": {path, `{"app":"skyapp","locale":"` + secret + `","token":5}`, "body"},
		"broken JSON":       {path, `{"token":"` + secret + `",`, "body"},
		"no body":           {path, "", "body"},
	} {
		status, raw, _ := w.call(token, http.MethodPut, c.path, c.body)
		shown.WriteString(raw)
		var problem struct {
			Code   string `json:"code"`
			Params struct {
				Field string `json:"field"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(raw), &problem)
		if status != fiber.StatusBadRequest || problem.Code != "device.invalid" || problem.Params.Field != c.field {
			t.Errorf("%s: %d %s, want 400 device.invalid %s", name, status, raw, c.field)
		}
	}
	if status, raw, _ := w.call(token, http.MethodDelete, "/v1/me/devices/telefon", ""); status != fiber.StatusBadRequest {
		t.Errorf("DELETE of a malformed id: %d %s", status, raw)
	}
	if n := w.count(`SELECT count(*) FROM device_registrations`); n != 0 {
		t.Errorf("%d rows written", n)
	}

	// The longest token is kept, over a B-tree entry's size; the version and
	// the language may be left out.
	status, raw, _ := w.call(token, http.MethodPut, path, device(secret))
	shown.WriteString(raw)
	if status != fiber.StatusOK {
		t.Fatalf("PUT: %d %s", status, raw)
	}
	long := make([]byte, 0, 4096)
	for len(long) < 4096 {
		long = append(long, uuid.NewString()...)
	}
	w.put(personAyse, uuid.New(), device(string(long[:4096]), map[string]any{"app_version": "", "locale": ""}))
	_, raw, _ = w.call(token, http.MethodGet, "/v1/me/devices", "")
	shown.WriteString(raw)

	// A database that fails is logged without the token too.
	w.exec(`ALTER TABLE device_registrations ADD CONSTRAINT broken CHECK (token <> '` + secret + `-2')`)
	status, raw, _ = w.call(token, http.MethodPut, path, device(secret+"-2"))
	shown.WriteString(raw)
	if status != fiber.StatusInternalServerError {
		t.Errorf("a failing database: %d %s", status, raw)
	}
	if strings.Contains(shown.String(), secret) || strings.Contains(shown.String(), `"token":`) {
		t.Errorf("an answer holds the token: %s", shown.String())
	}
	if strings.Contains(sink.String(), secret) || !strings.Contains(sink.String(), "server error") {
		t.Errorf("log: %s", sink.String())
	}
}

// Only a person's own token issued for SkyNotify opens the routes; every one
// runs the person check, then the account access gate, then its handler, and
// never /v1's chain.
func TestDeviceRoutesRunThePersonCheckAndTheGateOnly(t *testing.T) {
	t.Parallel()
	routes := []struct{ method, path string }{
		{fiber.MethodGet, "/v1/me/devices"}, {fiber.MethodPut, "/v1/me/devices/" + uuid.NewString()}, {fiber.MethodDelete, "/v1/me/devices/" + uuid.NewString()},
	}
	for _, decision := range []accessgate.Decision{accessgate.Allowed, accessgate.Blocked, accessgate.Unavailable} {
		for _, route := range routes {
			order := []string{}
			auth := &routeTestAuth{subject: personAyse.String(), order: &order}
			gate := &routeTestGate{decision: decision, order: &order}
			app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
			registerDeviceRoutes(app, auth, gate, recordingDevices{order: &order})
			protectedAPI(app, auth, gate)

			response, err := app.Test(httptest.NewRequest(route.method, route.path, nil))
			if err != nil {
				t.Fatal(err)
			}
			want, wantOrder := fiber.StatusNoContent, []string{"person", "gate", "handler"}
			switch decision {
			case accessgate.Blocked:
				want, wantOrder = fiber.StatusUnauthorized, []string{"person", "gate"}
			case accessgate.Unavailable:
				want, wantOrder = fiber.StatusServiceUnavailable, []string{"person", "gate"}
			}
			if response.StatusCode != want || !reflect.DeepEqual(order, wantOrder) || auth.permissionCalls != 0 {
				t.Errorf("%s %s %s: status %d order %v, want %d %v", decision, route.method, route.path, response.StatusCode, order, want, wantOrder)
			}
		}
	}

	auth := middlewares.NewAuthMiddleware("skynotify", claimsUserinfo(t), middlewares.AudienceOff)
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	registerDeviceRoutes(app, auth, nil, recordingDevices{order: &[]string{}})
	for token, want := range map[string]int{
		personToken(t, personAyse, "skynotify"): fiber.StatusNoContent,
		personToken(t, personAyse, "account"):   fiber.StatusUnauthorized,
		serviceToken(t, "skynotify"):            fiber.StatusForbidden,
	} {
		request := httptest.NewRequest(http.MethodGet, "/v1/me/devices", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Errorf("status %d, want %d", response.StatusCode, want)
		}
	}
}

// recordingDevices is a DeviceHandler that only says it ran.
type recordingDevices struct{ order *[]string }

func (r recordingDevices) ran(c fiber.Ctx) error {
	*r.order = append(*r.order, "handler")
	return c.SendStatus(fiber.StatusNoContent)
}
func (r recordingDevices) List(c fiber.Ctx) error   { return r.ran(c) }
func (r recordingDevices) Put(c fiber.Ctx) error    { return r.ran(c) }
func (r recordingDevices) Delete(c fiber.Ctx) error { return r.ran(c) }

// A person blocked after the gate let their request in keeps no device: the
// erasure may already have passed over the table.
func TestAPersonBlockedWhileRegisteringKeepsNoDevice(t *testing.T) {
	w := newDeviceWorld(t)
	w.put(personMehmet, uuid.New(), device("mehmet"))
	if err := accessgate.BlockErasure(context.Background(), w.store.Conn, personAyse.String(), accessgate.SourceErasureCommand, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, raw, header := w.call(personToken(t, personAyse, "skynotify"), http.MethodPut, "/v1/me/devices/"+uuid.NewString(), device("ayse"))
	if status != fiber.StatusUnauthorized || header.Get("WWW-Authenticate") != `Bearer error="invalid_token"` {
		t.Errorf("PUT of a blocked person: %d %s", status, raw)
	}
	if n := w.count(`SELECT count(*) FROM device_registrations WHERE user_id = $1`, personAyse); n != 0 {
		t.Errorf("%d devices kept", n)
	}
	if got := w.ids(personMehmet); len(got) != 1 {
		t.Errorf("Mehmet's devices %v", got)
	}
}

// The sweep beside the inbox's deletes what was not seen for 270 days and
// logs the count alone.
func TestTheSweepDeletesDevicesNotSeenFor270Days(t *testing.T) {
	sink := &lockedBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(sink)
	t.Cleanup(func() { log.Logger = previous })
	w := newDeviceWorld(t)
	kept, gone := uuid.New(), uuid.New()
	w.put(personAyse, kept, device("kept"))
	w.put(personAyse, gone, device("gone"))
	w.exec(`UPDATE device_registrations SET last_seen_at = now() - CASE WHEN id = $1 THEN interval '269 days' ELSE interval '271 days' END`, kept)

	ctx, stop := context.WithCancel(context.Background())
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		sweepInbox(ctx, w.store, time.Hour)
	}()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(sink.String(), "device_sweep") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	<-swept
	if got := w.ids(personAyse); !reflect.DeepEqual(got, []uuid.UUID{kept}) {
		t.Errorf("devices after the sweep %v, want %v", got, kept)
	}
	if text := sink.String(); !strings.Contains(text, `"event":"device_sweep","devices":1`) || strings.Contains(text, gone.String()) || strings.Contains(text, personAyse.String()) {
		t.Errorf("log: %s", text)
	}
}
