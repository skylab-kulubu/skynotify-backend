package push

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
)

// testPreferences answers like core. A nil one has nobody to answer about:
// the deliveries of that test are fresh.
type testPreferences func(ctx context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error)

func (f testPreferences) PushAllowed(ctx context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
	if f == nil {
		return nil, errors.New("asked about a fresh delivery")
	}
	return f(ctx, category, people)
}

func TestPushWorkerPreference(t *testing.T) {
	other := uuid.New()
	for _, tc := range []struct {
		name, status, code, metric string
		err                        error
	}{
		{"allowed", "sent", "", "sent", nil},
		{"turned off", "failed", "opted_out", "refused", nil},
		{"not answered about", "pending", "preference_unavailable", "retry", errPreferenceUnavailable},
		{"unavailable", "pending", "preference_unavailable", "retry", errPreferenceUnavailable},
		{"channel unknown to core", "pending", "core_channel_refused", "retry", errChannelRefused},
		{"waiting list unavailable", "", "", "", errDeliveryStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			s.target.Fresh, s.waiting = false, []uuid.UUID{other, s.target.UserID}
			if tc.name == "waiting list unavailable" {
				s.fail = "waiting"
			}
			sends := 0
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				sends++
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			w := testWorker(s, c)
			w.metrics = new(ResultMetrics)
			w.preferences = testPreferences(func(_ context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
				if category != "event:messages" || !slices.Equal(people, s.waiting) || s.prepares != 1 {
					t.Fatal("ask once about everyone waiting, before the last read of the delivery")
				}
				switch tc.name {
				case "turned off":
					return map[uuid.UUID]bool{other: true, s.target.UserID: false}, nil
				case "not answered about":
					return map[uuid.UUID]bool{other: true}, nil
				case "channel unknown to core":
					return nil, consent.ErrPushRefused
				case "unavailable":
					return map[uuid.UUID]bool{s.target.UserID: true}, errors.New("private core details")
				}
				return map[uuid.UUID]bool{s.target.UserID: true}, nil
			})
			applied, err := w.step(t.Context())
			if err != tc.err || applied != (tc.status != "") || s.finished.Status != tc.status || s.finished.ErrorCode != tc.code ||
				(sends == 1) != (tc.status == "sent") || sends > 1 {
				t.Fatalf("got %q %q after %d sends, error %v", s.finished.Status, s.finished.ErrorCode, sends, err)
			}
			if tc.metric != "" && !strings.Contains(w.metrics.Prometheus(), `skynotify_push_deliveries_total{result="`+tc.metric+`"} 1`+"\n") {
				t.Error("the result is not counted")
			}
			for cause, reason := range map[string]error{"preference_unavailable": errPreferenceUnavailable, "core_channel_refused": errChannelRefused} {
				if counted := strings.Contains(w.metrics.Prometheus(), "skynotify_push_"+cause+"_total 1\n"); counted != (tc.err == reason) {
					t.Errorf("%s counted: %v", cause, counted)
				}
			}
		})
	}
}

// A fresh delivery is not asked about, an old one at most once a minute, and
// one answer covers everyone waiting for the same kind.
func TestPushPreferenceIsAskedOnceAMinute(t *testing.T) {
	ayse, mehmet := uuid.New(), uuid.New()
	s := testDeliveries()
	s.waiting = []uuid.UUID{ayse, mehmet}
	var asked []string
	w := worker{mode: On, store: s}
	w.preferences = testPreferences(func(_ context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
		asked = append(asked, category)
		return map[uuid.UUID]bool{ayse: true, mehmet: false}, nil
	})
	check := func(person uuid.UUID, kind string, fresh bool, after time.Duration, want error, questions int) {
		t.Helper()
		d := preparedDelivery{UserID: person, Fresh: fresh, Input: fcmInput{Type: kind}}
		if err := w.checkPreference(t.Context(), d, sampleNow.Add(after)); err != want || len(asked) != questions {
			t.Fatalf("after %s: %v with %d questions, want %v with %d", after, err, len(asked), want, questions)
		}
	}
	check(mehmet, "event.message", true, 0, nil, 0)
	check(ayse, "event.message", false, 0, nil, 1)
	check(mehmet, "event.message", false, 59*time.Second, errOptedOut, 1)
	check(ayse, "event.reminder", false, 59*time.Second, nil, 2)
	check(ayse, "event.message", false, time.Minute, nil, 3)
	if want := []string{"event:messages", "event:reminders", "event:messages"}; !slices.Equal(asked, want) {
		t.Errorf("asked about %v, want %v", asked, want)
	}
	if len(w.allowed) != 4 {
		t.Errorf("%d answers kept, want only the usable four", len(w.allowed))
	}
}

// With no delivery at all, a core without the push channel is found at the
// start, and asked again until it takes it.
func TestPushPreferencesAreProbed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testDeliveries()
		s.claims = 1 // nothing to send
		asked := 0
		w := testWorker(s, testFCMClient(t, nil))
		w.mode, w.now, w.metrics = Validate, nil, new(ResultMetrics)
		var logs strings.Builder
		logger := zerolog.New(&logs)
		w.logger = &logger
		w.preferences = testPreferences(func(_ context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
			if category != "event:updates" || len(people) != 1 {
				t.Errorf("asked about %d people for %q", len(people), category)
			}
			switch asked++; asked {
			case 1:
				return nil, errors.New("private core details")
			case 2, 3:
				return nil, consent.ErrPushRefused
			}
			return nil, nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		w.Run(ctx)
		if asked != 4 || !strings.Contains(w.metrics.Prometheus(), "skynotify_push_core_channel_refused_total 2\n") {
			t.Errorf("asked %d times\n%s", asked, w.metrics.Prometheus())
		}
		var events []string
		for line := range strings.Lines(logs.String()) {
			_, event, _ := strings.Cut(line, `"event":"`)
			event, _, _ = strings.Cut(event, `"`)
			events = append(events, event)
		}
		if want := []string{"push_core_unavailable", "push_core_channel_refused", "push_core_ready"}; !slices.Equal(events, want) || strings.Contains(logs.String(), "private") {
			t.Errorf("logged %v, want %v", events, want)
		}
	})
}

func TestPushPreferenceDoesNotWaitForCore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testDeliveries()
		w := worker{mode: On, store: s}
		w.preferences = testPreferences(func(ctx context.Context, _ string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
			<-ctx.Done()
			return map[uuid.UUID]bool{people[0]: true}, nil // too late to be used
		})
		start := time.Now()
		d := preparedDelivery{UserID: uuid.New(), Input: fcmInput{Type: "event.message"}}
		if err := w.checkPreference(t.Context(), d, start); err != errPreferenceUnavailable || time.Since(start) != preferenceTimeout {
			t.Fatalf("got %v after %s", err, time.Since(start))
		}
	})
}

// The preference is read when the delivery goes, not only when it was
// written: whoever turned push off while it waited does not get it.
func TestPushDeliveryStorePreference(t *testing.T) {
	f := newQueueFixture(t)
	other := uuid.New()
	id := f.add(On, "event.message")
	f.exec(`UPDATE push_deliveries SET created_at = now() - interval '61 seconds' WHERE id = $1`, id)
	// Who else waits: only the due deliveries of the same type and mode.
	f.exec(`INSERT INTO device_registrations (id, user_id, app, platform, token_kind, token, os_permission)
		VALUES (gen_random_uuid(), $1, 'skyapp', 'ios', 'fid', 'other', 'granted')`, other)
	f.exec(`INSERT INTO push_deliveries (notification_id, device_id, user_id, title, body, data, delivery_mode, expires_at)
		SELECT p.notification_id, d.id, d.user_id, p.title, p.body, p.data, p.delivery_mode, p.expires_at
		FROM push_deliveries p, device_registrations d WHERE p.id = $1 AND d.user_id = $2`, id, other)
	f.add(Validate, "event.message")
	f.add(On, "event.reminder")
	for kind, want := range map[string]int{"event.message": 2, "event.reminder": 1, "event.updated": 0} {
		if people, err := f.Waiting(t.Context(), On, kind, 10); err != nil || len(people) != want {
			t.Fatalf("%s: %d people wait, want %d, error %v", kind, len(people), want, err)
		}
	}
	if people, err := f.Waiting(t.Context(), On, "event.message", 1); err != nil || len(people) != 1 {
		t.Fatalf("%d people within a limit of one, error %v", len(people), err)
	}

	f.exec(`UPDATE push_deliveries SET next_attempt_at = now() - interval '1 hour' WHERE id = $1`, id)
	c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("a delivery its recipient no longer wants reached the transport")
		return nil, nil
	})
	c.now = time.Now
	w := testWorker(f.deliveryQueue, c)
	w.preferences = testPreferences(func(_ context.Context, _ string, people []uuid.UUID) (map[uuid.UUID]bool, error) {
		if len(people) != 2 || !slices.Contains(people, f.user) || !slices.Contains(people, other) {
			t.Fatalf("asked about %d people", len(people))
		}
		return map[uuid.UUID]bool{f.user: false, other: true}, nil
	})
	if applied, err := w.step(t.Context()); !applied || err != nil {
		t.Fatalf("applied %v, error %v", applied, err)
	}
	f.expect(`SELECT status = 'failed' AND error_code = 'opted_out' AND lease_until IS NULL AND done_at IS NOT NULL
		FROM push_deliveries WHERE id = $1`, id)
}

func TestPushPreferenceCategories(t *testing.T) {
	const team = "0b6f1c1e-6a1a-4c55-9b0e-0f0f0f0f0f0f"
	task := "https://admin.yildizskylab.com/my-teams/" + team + "/tasks/" + ticketUUID
	for _, tc := range []struct{ typ, link, want string }{
		{"event.updated", "/events/" + eventUUID, "event:updates"},
		{"event.reminder", "", "event:reminders"},
		{"event.message", "", "event:messages"},
		{"core.certificate", "https://yildizskylab.com/sertifika/X", "event:updates"},
		{"competition.entry-added", "/events/" + eventUUID, "event:updates"},
		{"club.team-membership", "https://my.yildizskylab.com/permissions", "account:membership"},
		{"club.management-term", "", "account:membership"},
		{"account.security-alert", "", "account:security"},
		{"team.task.assigned", task, "team:" + team + ":calisma"},
		{"team.task.changed", "/my-teams/" + team + "/tasks/x", "team:" + team + ":calisma"},
		{"team.task.assigned", "", ""},
		{"team.task.assigned", "https://admin.yildizskylab.com/my-teams/" + team, ""},
		{"team.task.assigned", "https://admin.yildizskylab.com/my-teams/a:b/tasks/x", ""},
		{"news.decided", "", ""},
	} {
		if got := preferenceCategory(tc.typ, tc.link); got != tc.want {
			t.Errorf("%s of %q: %q, want %q", tc.typ, tc.link, got, tc.want)
		}
	}
}

// A core from before the new switches, or with them off, answers 400 for them.
// Their waiting push is closed unsent, as a type without a channel is, and it
// neither holds the queue nor counts as a core without the push channel. An
// Event's waits as it did.
func TestPushPreferenceOfAnOldCore(t *testing.T) {
	for _, tc := range []struct {
		typ, category, link, status, code string
		err                               error
	}{
		{"club.app-role", "account:membership", "", "failed", "core_category_refused", nil},
		{"account.security-alert", "account:security", "", "failed", "core_category_refused", nil},
		{"team.task.assigned", "team:" + eventUUID + ":calisma", "https://admin.yildizskylab.com/my-teams/" + eventUUID + "/tasks/x", "failed", "core_category_refused", nil},
		{"team.task.assigned", "", "", "failed", "invalid_input", nil},
		{"event.updated", "event:updates", "/events/" + eventUUID, "pending", "core_channel_refused", errChannelRefused},
	} {
		s := testDeliveries()
		s.target.Fresh, s.target.Input.Type, s.target.Input.Link = false, tc.typ, tc.link
		w := testWorker(s, testFCMClient(t, func(*http.Request) (*http.Response, error) {
			t.Errorf("%s was sent", tc.typ)
			return nil, errors.New("sent")
		}))
		w.metrics = new(ResultMetrics)
		w.preferences = testPreferences(func(_ context.Context, category string, _ []uuid.UUID) (map[uuid.UUID]bool, error) {
			if category != tc.category {
				t.Errorf("%s: asked about %q", tc.typ, category)
			}
			return nil, consent.ErrPushCategoryRefused
		})
		if applied, err := w.step(t.Context()); !applied || err != tc.err || s.finished.Status != tc.status || s.finished.ErrorCode != tc.code {
			t.Errorf("%s: %q %q, applied %v, error %v", tc.typ, s.finished.Status, s.finished.ErrorCode, applied, err)
		}
		if refused := strings.Contains(w.metrics.Prometheus(), "skynotify_push_core_channel_refused_total 1\n"); refused != (tc.err != nil) {
			t.Errorf("%s: channel refusal counted %v", tc.typ, refused)
		}
		if closed := strings.Contains(w.metrics.Prometheus(), `skynotify_push_deliveries_total{result="core_category_refused"} 1`+"\n"); closed != (tc.code == "core_category_refused") {
			t.Errorf("%s: category refusal counted %v", tc.typ, closed)
		}
	}
}

// Core's refusal of a category is asked about once a minute, whoever waits; a
// 400 that does not say so closes nothing.
func TestPushCategoryRefusalIsRemembered(t *testing.T) {
	refusal, asked := consent.ErrPushCategoryRefused, 0
	w := worker{mode: On, store: testDeliveries()}
	w.preferences = testPreferences(func(context.Context, string, []uuid.UUID) (map[uuid.UUID]bool, error) {
		asked++
		return nil, refusal
	})
	check := func(kind string, after time.Duration, want error, questions int) {
		t.Helper()
		d := preparedDelivery{UserID: uuid.New(), Input: fcmInput{Type: kind}}
		if err := w.checkPreference(t.Context(), d, sampleNow.Add(after)); err != want || asked != questions {
			t.Fatalf("%s after %s: %v with %d questions, want %v with %d", kind, after, err, asked, want, questions)
		}
	}
	check("club.app-role", 0, errCategoryRefused, 1)
	check("club.team-membership", 59*time.Second, errCategoryRefused, 1)
	check("account.security-alert", 59*time.Second, errCategoryRefused, 2)
	check("club.app-role", time.Minute, errCategoryRefused, 3)
	refusal = consent.ErrPushRefused
	check("club.app-role", 2*time.Minute, errPreferenceUnavailable, 4)
	check("club.app-role", 2*time.Minute, errPreferenceUnavailable, 5)
}
