package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

const (
	eventUUID  = "aaaabbbb-1111-4111-8111-111111111111"
	ticketUUID = "ccccdddd-2222-4222-8222-222222222222"
)

func TestPushEventThread(t *testing.T) {
	for _, tc := range []struct {
		name, link, kind, ref, want string
	}{
		{"event link", "/events/" + eventUUID, "", "", eventUUID},
		{"ticket source", "/events/" + eventUUID, "ticket", ticketUUID, eventUUID},
		{"same event", "/events/" + eventUUID, "event", eventUUID, eventUUID},
		{"different event", "/events/" + eventUUID, "event", ticketUUID, ""},
		{"source only", "", "event", eventUUID, eventUUID},
		{"ticket only", "", "ticket", ticketUUID, ""},
		{"person only", "", "person", ticketUUID, ""},
		{"other path", "/tickets/" + ticketUUID, "", "", ""},
		{"query", "/events/" + eventUUID + "?id=test", "", "", ""},
		{"noncanonical", "/events/AAAABBBB-1111-4111-8111-111111111111", "", "", ""},
		{"nil", "/events/00000000-0000-0000-0000-000000000000", "", "", ""},
		{"bad source", "", "event", "sample", ""},
	} {
		if got := eventThread(tc.link, tc.kind, tc.ref); got != tc.want {
			t.Errorf("%s: wrong event thread", tc.name)
		}
	}
}

func TestPushIOSThread(t *testing.T) {
	for _, tc := range []struct {
		name, typ, link, kind, ref, want string
	}{
		{"event link", "event.updated", "/events/" + eventUUID, "", "", eventUUID},
		{"event source", "event.reminder", "", "event", eventUUID, eventUUID},
		{"ticket only", "event.ticket-created", "/tickets/" + ticketUUID, "ticket", ticketUUID, "event_updates"},
		{"person only", "core.feedback-request", "", "person", ticketUUID, "event_reminders"},
		{"web link", "event.updated", "https://my.yildizskylab.com/x", "", "", "event_updates"},
		{"malformed event link", "event.updated", "/events/AAAABBBB-1111-4111-8111-111111111111", "", "", ""},
		{"bad event source", "event.updated", "", "event", "sample", ""},
		{"conflicting events", "event.updated", "/events/" + eventUUID, "event", ticketUUID, ""},
	} {
		if got := iosThread(tc.typ, tc.link, tc.kind, tc.ref); got != tc.want {
			t.Errorf("%s: wrong iOS thread %q", tc.name, got)
		}
	}
}

func TestPushRetryAt(t *testing.T) {
	got := retryAt(sampleNow, sampleNow.Add(time.Hour), 1, time.Minute, nil)
	if delay := got.Sub(sampleNow); delay <= time.Minute || delay > 75*time.Second {
		t.Fatal("jitter must increase, never shorten, the server minimum")
	}
	for _, tc := range []struct {
		name             string
		attempt          int
		floor, ttl, want time.Duration
	}{
		{"first", 1, 0, time.Hour, 31 * time.Second},
		{"second", 2, 0, time.Hour, 61 * time.Second},
		{"third", 3, time.Minute, time.Hour, 121 * time.Second},
		{"server floor", 1, 3 * time.Minute, time.Hour, 181 * time.Second},
		{"large attempt", math.MaxInt32, 0, time.Hour, 601 * time.Second},
		{"floor beyond expiry", 2, math.MaxInt64, 72 * time.Hour, 0},
		{"floor at expiry", 2, time.Hour, time.Hour, 0},
		{"jitter at expiry", 1, 0, 31 * time.Second, 0},
		{"past expiry", 1, 0, -time.Second, 0},
	} {
		jitter := func(time.Duration) time.Duration { return time.Second }
		got := retryAt(sampleNow, sampleNow.Add(tc.ttl), tc.attempt, tc.floor, jitter)
		if tc.want == 0 && !got.IsZero() || tc.want != 0 && !got.Equal(sampleNow.Add(tc.want)) {
			t.Errorf("%s: incorrect retry deadline", tc.name)
		}
	}
}

type fakeDeliveries struct {
	lease                      lease
	target                     preparedDelivery
	claims, prepares, finishes int
	ownerChanged               bool
	finished                   deliveryResult
	storedStatus               string
	onPrepare                  func()
	onFinish                   func(context.Context)
	fail                       string
	waiting                    []uuid.UUID
}

type testRecipientResolver func(context.Context, string) (*gocloak.User, error)

func (f testRecipientResolver) GetUser(ctx context.Context, id string) (*gocloak.User, error) {
	return f(ctx, id)
}

var testRecipientEnabled = testRecipientResolver(func(_ context.Context, id string) (*gocloak.User, error) {
	enabled := true
	return &gocloak.User{ID: &id, Enabled: &enabled}, nil
})

func testWorker(store deliveryStore, c *fcmClient) worker {
	return worker{mode: On, store: store, recipients: testRecipientEnabled, preferences: testPreferences(nil), now: c.now, prepareClient: func(context.Context) (*fcmClient, error) { return c, nil }}
}

func testDeliveries() *fakeDeliveries {
	in := sampleMessage()
	in.ExpiresAt = sampleNow.Add(time.Hour)
	return &fakeDeliveries{
		lease:  lease{ID: uuid.MustParse(eventUUID), Mode: On, Attempts: 1, LeaseUntil: sampleNow.Add(time.Minute)},
		target: preparedDelivery{Input: in, UserID: uuid.MustParse(ticketUUID), DeviceID: uuid.MustParse(eventUUID), Fresh: true},
	}
}

func (s *fakeDeliveries) Claim(ctx context.Context, mode Mode) (lease, bool, error) {
	s.claims++
	if s.fail == "claim" {
		return lease{}, false, errors.New("private claim details")
	}
	return s.lease, s.claims == 1, nil
}

func (s *fakeDeliveries) Prepare(ctx context.Context, l lease, mode Mode) (preparedDelivery, bool, error) {
	s.prepares++
	if s.fail == "prepare" || s.fail == "confirm" && s.prepares == 2 {
		return preparedDelivery{}, false, errors.New("private prepare details")
	}
	if s.onPrepare != nil {
		s.onPrepare()
	}
	return s.target, !s.ownerChanged && l == s.lease && mode == l.Mode, nil
}

func (s *fakeDeliveries) Waiting(ctx context.Context, mode Mode, kind string, limit int) ([]uuid.UUID, error) {
	if s.fail == "waiting" {
		return nil, errors.New("private waiting details")
	}
	return s.waiting, nil
}

func (s *fakeDeliveries) Finish(ctx context.Context, l lease, r deliveryResult) (string, error) {
	s.finishes++
	if s.fail == "finish" {
		return "", errors.New("private finish details")
	}
	if s.onFinish != nil {
		s.onFinish(ctx)
	}
	if l != s.lease {
		return "", nil
	}
	s.finished = r
	if s.storedStatus != "" {
		return s.storedStatus, nil
	}
	return r.Status, nil
}

func TestPushWorkerGates(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		mode, saved                Mode
		paused, cancelled, changed bool
		claims, prepares           int
	}{
		{"off", Off, On, false, false, false, 0, 0},
		{"unset", "", On, false, false, false, 0, 0},
		{"paused", On, On, true, false, false, 0, 0},
		{"cancelled", On, On, false, true, false, 0, 0},
		{"validation never becomes live", On, Validate, false, false, false, 1, 0},
		{"live never becomes validation", Validate, On, false, false, false, 1, 0},
		{"missing saved mode", On, "", false, false, false, 1, 0},
		{"account changed", On, On, false, false, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			s.lease.Mode, s.ownerChanged = tc.saved, tc.changed
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("blocked request reached transport")
				return nil, nil
			})
			w := testWorker(s, c)
			w.mode, w.paused = tc.mode, tc.paused
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			_, _ = w.step(ctx)
			if s.claims != tc.claims || s.prepares != tc.prepares || s.finishes != 0 {
				t.Fatal("unexpected store calls")
			}
		})
	}
}

func TestPushWorkerStoreErrors(t *testing.T) {
	for _, stage := range []string{"claim", "prepare", "confirm", "finish"} {
		s := testDeliveries()
		s.fail = stage
		c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
			if stage != "finish" {
				t.Fatal("sent without a prepared delivery")
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		w := testWorker(s, c)
		if applied, err := w.step(t.Context()); applied || err != errDeliveryStore || stage == "confirm" && s.finishes != 0 {
			t.Fatal("store errors must return only a fixed class")
		}
	}
}

func TestPushWorkerMissingResolver(t *testing.T) {
	for _, mode := range []Mode{On, Validate} {
		for _, r := range []RecipientResolver{nil, testRecipientResolver(nil), (*testRecipientResolver)(nil)} {
			s := testDeliveries()
			w := testWorker(s, testFCMClient(t, nil))
			w.mode, w.recipients = mode, r
			w.Run(t.Context())
			if applied, err := w.step(t.Context()); applied || err != errDirectoryUnavailable || s.claims != 0 {
				t.Fatal("worker without recipient lookup must not claim")
			}
		}
	}
}

func TestPushWorkerRecipient(t *testing.T) {
	for _, tc := range []struct {
		name, status, code, metric string
		err                        error
	}{
		{"enabled", "sent", "", "sent", nil},
		{"disabled", "failed", "refused", "refused", nil},
		{"deleted", "failed", "refused", "refused", nil},
		{"missing flag", "failed", "refused", "refused", nil},
		{"missing ID", "failed", "refused", "refused", nil},
		{"other account", "failed", "refused", "refused", nil},
		{"validation disabled", "failed", "refused", "refused", nil},
		{"empty owner", "failed", "refused", "refused", nil},
		{"invalid payload", "failed", "invalid_input", "failed", nil},
		{"unavailable", "pending", "directory_unavailable", "retry", errDirectoryUnavailable},
		{"cannot retry", "expired", "directory_unavailable", "expired", errDirectoryUnavailable},
		{"expired at finish", "pending", "directory_unavailable", "expired", errDirectoryUnavailable},
		{"cancelled", "", "", "", context.Canceled},
		{"reclaimed", "", "", "", nil},
		{"write failed", "", "", "", errDeliveryStore},
		{"permission changed", "", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := testDeliveries()
			now := sampleNow
			switch tc.name {
			case "empty owner":
				s.target.UserID = uuid.Nil
			case "invalid payload":
				s.target.Input.Title = ""
			case "cannot retry":
				s.target.Input.ExpiresAt = now.Add(20 * time.Second)
			case "validation disabled":
				s.lease.Mode = Validate
			}
			reads, sends := 0, 0
			c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
				sends++
				body, err := io.ReadAll(r.Body)
				if reads != 1 || s.prepares != 2 || err != nil || !bytes.Contains(body, []byte(`"ttl":"3599s"`)) {
					t.Fatal("dispatch requires fresh account, device and TTL")
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			c.now = func() time.Time { return now }
			w := testWorker(s, c)
			w.mode, w.metrics = s.lease.Mode, new(ResultMetrics)
			w.jitter = func(time.Duration) time.Duration { return time.Second }
			w.recipients = testRecipientResolver(func(ctx context.Context, id string) (*gocloak.User, error) {
				reads++
				if id != ticketUUID || s.prepares != 1 || ctx.Err() != nil {
					t.Fatal("account lookup must follow the initial target read")
				}
				now = now.Add(time.Second)
				u, _ := testRecipientEnabled(ctx, id)
				switch tc.name {
				case "deleted":
					return nil, nil
				case "missing flag":
					u.Enabled = nil
				case "missing ID":
					u.ID = nil
				case "other account":
					*u.ID = eventUUID
				case "reclaimed", "disabled", "validation disabled", "write failed":
					*u.Enabled = false
					if tc.name == "reclaimed" {
						s.lease.Attempts++
					}
					if tc.name == "write failed" {
						s.fail = "finish"
					}
				case "permission changed":
					s.ownerChanged = true
				case "cancelled":
					cancel()
					return nil, ctx.Err()
				case "unavailable", "cannot retry", "expired at finish":
					if tc.name == "expired at finish" {
						s.storedStatus = "expired"
					}
					return u, errors.New("private directory details")
				}
				return u, nil
			})
			applied, err := w.step(ctx)
			if err != tc.err || applied != (tc.status != "") || s.finished.Status != tc.status || s.finished.ErrorCode != tc.code ||
				s.finished.Unregistered != nil || (sends == 1) != (tc.status == "sent") || sends > 1 {
				t.Fatal("incorrect account decision, error class or dispatch")
			}
			if reads > 1 || (reads == 0) != (tc.name == "invalid payload" || tc.name == "empty owner") ||
				(tc.name == "cancelled" || tc.name == "permission changed") && s.finishes != 0 {
				t.Fatal("unexpected account lookup or result write")
			}
			if tc.status == "pending" && !s.finished.NextAttemptAt.Equal(now.Add(31*time.Second)) {
				t.Fatal("directory failures must use the retry schedule")
			}
			got := w.metrics.Prometheus()
			if tc.metric == "" {
				if got != new(ResultMetrics).Prometheus() {
					t.Fatal("uncommitted account result counted")
				}
			} else if strings.Count(got, "} 1\n") != 1 || !strings.Contains(got, `skynotify_push_deliveries_total{result="`+tc.metric+`"} 1`+"\n") {
				t.Fatal("expected one committed result")
			}
		})
	}
}

func TestPushWorkerRecipientDeadline(t *testing.T) {
	for _, tc := range []struct {
		name                string
		lease, ttl, elapsed time.Duration
		status              string
	}{
		{"lookup limit", time.Minute, time.Hour, 3 * time.Second, "pending"},
		{"delivery expired", time.Minute, time.Second, time.Second, "expired"},
		{"lease expired", time.Second, time.Hour, time.Second, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				s := testDeliveries()
				s.lease.LeaseUntil = start.Add(tc.lease)
				s.target.Input.ExpiresAt = start.Add(tc.ttl)
				c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
					t.Fatal("lookup timed out before sending")
					return nil, nil
				})
				c.now = time.Now
				w := testWorker(s, c)
				w.recipients = testRecipientResolver(func(ctx context.Context, id string) (*gocloak.User, error) {
					<-ctx.Done()
					return testRecipientEnabled(ctx, id) // even a late positive reply is unusable
				})
				applied, err := w.step(t.Context())
				if time.Since(start) != tc.elapsed || s.finished.Status != tc.status || applied != (tc.status != "") ||
					applied && err != errDirectoryUnavailable || !applied && s.finishes != 0 {
					t.Fatal("lookup outlived its deadline or used a stale response")
				}
			})
		})
	}
}

func TestPushWorkerRecipientBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testDeliveries()
		s.lease.LeaseUntil = time.Now().Add(time.Minute)
		s.target.Input.ExpiresAt = time.Now().Add(time.Hour)
		c := testFCMClient(t, nil)
		c.now = time.Now
		w := testWorker(s, c)
		w.recipients = testRecipientResolver(func(context.Context, string) (*gocloak.User, error) {
			return nil, errors.New("private details")
		})
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		w.Run(ctx)
		if s.claims != 2 || s.finishes != 1 || s.finished.Status != "pending" {
			t.Fatal("expected a pause before the next claim after a directory failure")
		}
	})
}

func TestPushWorkerResult(t *testing.T) {
	const gone = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
	const apple = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`
	const mismatch = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`
	for _, tc := range []struct {
		name                     string
		mode                     Mode
		status                   int
		body, header, want, code string
		wait                     time.Duration
	}{
		{"live", On, 200, "", "", "sent", "", 0},
		{"dry", Validate, 200, "", "", "validated", "", 0},
		{"gone", On, 404, gone, "", "failed", "unregistered", 0},
		{"validation gone", Validate, 404, gone, "", "failed", "unregistered", 0},
		{"bare not found", On, 404, "UNREGISTERED", "", "failed", "fcm_unknown", 0},
		{"apple", On, 401, apple, "", "failed", "third_party_auth_error", 0},
		{"bad input", On, 400, gone, "", "failed", "fcm_rejected", 0},
		{"unauthorized", On, 401, "", "", "pending", "fcm_retry", 31 * time.Second},
		{"forbidden", On, 403, gone, "", "pending", "fcm_forbidden", 5*time.Minute + time.Second},
		{"other sender", On, 403, mismatch, "", "failed", "sender_id_mismatch", 0},
		{"gateway", On, 502, "", "90", "pending", "fcm_retry", 91 * time.Second},
		{"gateway timeout", On, 504, "", "", "pending", "fcm_retry", 31 * time.Second},
		{"rate", On, 429, "", "10", "pending", "fcm_retry", 61 * time.Second},
		{"busy", On, 500, "", "90", "pending", "fcm_retry", 91 * time.Second},
		{"unavailable", Validate, 503, "", "", "pending", "fcm_retry", 31 * time.Second},
		{"network", On, 0, "", "", "pending", "fcm_retry", 31 * time.Second},
		{"too late", On, 429, "", "999999999999999999999", "expired", "fcm_retry", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			s.lease.Mode = tc.mode
			s.target.LastSeenAt = sampleNow.Add(-time.Hour)
			s.target.Input.Platform, s.target.Input.Unseen = "ios", new(int)
			calls := 0
			c := testFCMClient(t, func(req *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(req.Body)
				if err != nil || bytes.Contains(body, []byte(`"validate_only":true`)) != (tc.mode == Validate) {
					t.Fatal("wrong mode")
				}
				if tc.status == 0 {
					return nil, errors.New("private transport failure")
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {tc.header}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			w := testWorker(s, c)
			w.mode, w.jitter = tc.mode, func(time.Duration) time.Duration { return time.Second }
			applied, err := w.step(t.Context())
			r := s.finished
			if err != nil || !applied || calls != 1 || s.finishes != 1 || r.Status != tc.want || r.ErrorCode != tc.code {
				t.Fatal("unexpected delivery result")
			}
			if tc.wait == 0 && !r.NextAttemptAt.IsZero() || tc.wait != 0 && !r.NextAttemptAt.Equal(sampleNow.Add(tc.wait)) {
				t.Fatal("wrong retry time")
			}
			if tc.name == "gone" {
				in := s.target.Input
				want := deviceTarget{
					UserID: s.target.UserID, DeviceID: s.target.DeviceID, LastSeenAt: s.target.LastSeenAt,
					Platform: in.Platform, TokenKind: in.TokenKind, Token: in.Target,
				}
				if r.Unregistered == nil || *r.Unregistered != want {
					t.Fatal("missing target guard")
				}
			} else if r.Unregistered != nil {
				t.Fatal("unexpected unregistered device")
			}
		})
	}
}

// What FCM says about the project or the account holds the whole queue back,
// not only the delivery that met it, and is counted and warned about.
func TestPushWorkerPause(t *testing.T) {
	const mismatch = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`
	reply := func(status int, after, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {after}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	for _, tc := range []struct {
		name         string
		replies      []*http.Response // one a delivery; nil: no token
		pause        time.Duration
		event, cause string
	}{
		{"sent", []*http.Response{reply(200, "", "")}, 0, "", ""},
		{"no token", []*http.Response{nil}, time.Minute, "push_fcm_auth_unavailable", "fcm_auth_unavailable"},
		{"token refused once", []*http.Response{reply(401, "", "")}, 0, "", ""},
		{"new token refused too", []*http.Response{reply(401, "", ""), reply(503, "", ""), reply(401, "", "")}, time.Minute, "push_fcm_auth_unavailable", "fcm_auth_unavailable"},
		{"new token taken", []*http.Response{reply(401, "", ""), reply(200, "", ""), reply(401, "", "")}, 0, "", ""},
		{"rate", []*http.Response{reply(429, "", "")}, time.Minute, "", ""},
		{"rate with a time", []*http.Response{reply(429, "120", "")}, 2 * time.Minute, "", ""},
		{"very long", []*http.Response{reply(429, "86400", "")}, 10 * time.Minute, "", ""},
		{"unavailable", []*http.Response{reply(503, "", "")}, 0, "", ""},
		{"gateway with a time", []*http.Response{reply(502, "30", "")}, 30 * time.Second, "", ""},
		{"forbidden", []*http.Response{reply(403, "", "")}, 5 * time.Minute, "push_fcm_forbidden", "fcm_forbidden"},
		{"other sender", []*http.Response{reply(403, "", mismatch)}, 0, "push_fcm_forbidden", "fcm_forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				asked := 0
				c := testFCMClient(t, func(*http.Request) (*http.Response, error) { return tc.replies[asked-1], nil })
				c.now = time.Now
				s := &recipientSequence{fakeDeliveries: testDeliveries()}
				s.lease.LeaseUntil = start.Add(time.Hour)
				s.target.Input.ExpiresAt = start.Add(72 * time.Hour)
				w := testWorker(s, c)
				w.preferences = testPreferences(func(context.Context, string, []uuid.UUID) (map[uuid.UUID]bool, error) { return nil, nil })
				w.prepareClient = func(context.Context) (*fcmClient, error) {
					if asked++; asked > len(tc.replies) {
						// The delivery after them: how long did it wait?
						if waited := time.Since(start); waited != tc.pause {
							t.Errorf("the next delivery waited %s, want %s", waited, tc.pause)
						}
						cancel()
						return nil, errFCMAuth
					}
					if tc.replies[asked-1] == nil {
						return nil, errFCMAuth
					}
					return c, nil
				}
				var logs bytes.Buffer
				logger := zerolog.New(&logs).Level(zerolog.WarnLevel)
				w.logger, w.metrics = &logger, new(ResultMetrics)
				w.Run(ctx)
				if got := logs.String(); (tc.event == "") != (got == "") || !strings.Contains(got, tc.event) || strings.Count(got, "\n") > 1 {
					t.Errorf("logged %q, want one %q", got, tc.event)
				}
				for _, cause := range resultCauses {
					want := " 0\n"
					if cause.name == tc.cause {
						want = " 1\n"
					}
					if !strings.Contains(w.metrics.Prometheus(), "\nskynotify_push_"+cause.name+"_total"+want) {
						t.Errorf("%s: want%s", cause.name, want)
					}
				}
			})
		})
	}
}

func TestPushWorkerPrepareAndExpiry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		adjust     func(*preparedDelivery)
		want, code string
	}{
		{"expired", func(d *preparedDelivery) { d.Input.ExpiresAt = sampleNow }, "expired", ""},
		{"invalid", func(d *preparedDelivery) { d.Input.Title = "" }, "failed", "invalid_input"},
		{"too large", func(d *preparedDelivery) { d.Input.Target = strings.Repeat("t", 4096) }, "failed", "payload_too_large"},
		{"conflicting events", func(d *preparedDelivery) {
			d.Input = sampleInput()
			d.Input.Platform, d.Input.Unseen, d.Input.EventID = "ios", new(int), eventUUID
			d.Input.Link = "/events/" + eventUUID
			d.SourceKind, d.SourceRef = "event", ticketUUID
		}, "failed", "invalid_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			tc.adjust(&s.target)
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("ineligible delivery reached transport")
				return nil, nil
			})
			w := testWorker(s, c)
			if applied, err := w.step(t.Context()); err != nil || !applied || s.finished.Status != tc.want || s.finished.ErrorCode != tc.code {
				t.Fatal("wrong local result")
			}
		})
	}
}

func TestPushWorkerTicketThread(t *testing.T) {
	s := testDeliveries()
	in := sampleInput()
	in.Platform, in.Unseen, in.EventID = "ios", new(int), ticketUUID
	in.Type, in.Link = "event.ticket-created", "/events/"+eventUUID
	s.target.Input = in
	s.target.SourceKind, s.target.SourceRef = "ticket", ticketUUID
	c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(body, []byte(`"thread-id":"`+eventUUID+`"`)) || bytes.Contains(body, []byte(ticketUUID)) {
			t.Fatal("wrong iOS thread")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	w := testWorker(s, c)
	if applied, err := w.step(t.Context()); err != nil || !applied || s.finished.Status != "sent" {
		t.Fatal("event thread not delivered")
	}
}

// A ticket or person source and a link outside /events/ name no event. iOS
// still gets the notification, grouped by its channel.
func TestPushWorkerThreadWithoutEvent(t *testing.T) {
	for _, tc := range []struct{ link, kind, ref string }{
		{"/tickets/" + ticketUUID, "ticket", ticketUUID},
		{"", "person", ticketUUID},
		{"https://my.yildizskylab.com/profile", "", ""},
	} {
		s := testDeliveries()
		in := sampleInput()
		in.Platform, in.Unseen, in.Type, in.Link = "ios", new(int), "event.ticket-created", tc.link
		s.target.Input = in
		s.target.SourceKind, s.target.SourceRef = tc.kind, tc.ref
		c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Contains(body, []byte(`"thread-id":"event_updates"`)) || bytes.Contains(body, []byte(`"thread-id":"`+ticketUUID)) {
				t.Fatal("expected the channel as the iOS thread")
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		w := testWorker(s, c)
		if applied, err := w.step(t.Context()); err != nil || !applied || s.finished.Status != "sent" {
			t.Fatalf("%q: a notification without an event was not sent", tc.link)
		}
	}
}

func TestPushWorkerLease(t *testing.T) {
	for _, tc := range []string{"concurrent", "expired during prepare", "expired during send", "reclaimed before finish"} {
		t.Run(tc, func(t *testing.T) {
			s := testDeliveries()
			now := sampleNow
			s.onPrepare = func() {
				if tc == "expired during prepare" {
					now = s.lease.LeaseUntil
				}
			}
			var second worker
			calls := 0
			c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				switch tc {
				case "concurrent":
					if applied, err := second.step(t.Context()); err != nil || applied {
						t.Fatal("second worker used same lease")
					}
				case "expired during send":
					now = s.lease.LeaseUntil
				case "reclaimed before finish":
					s.lease.Attempts++
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			c.now = func() time.Time { return now }
			w := testWorker(s, c)
			second = w
			applied, err := w.step(t.Context())
			if err != nil || applied != (tc == "concurrent") || calls > 1 || (s.finished.Status == "sent") != applied {
				t.Fatal("lease was not respected")
			}
			if tc == "expired during prepare" && calls != 0 || tc == "concurrent" && (calls != 1 || s.claims != 2) || tc == "reclaimed before finish" && s.finishes != 1 {
				t.Fatal("wrong attempt count")
			}
		})
	}
}

func TestPushWorkerLeaseAtDispatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
		send   bool
	}{
		{"still leased", -time.Second, true},
		{"equal", 0, false},
		{"past", time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			s.lease.LeaseUntil = sampleNow.Add(2 * time.Second)
			calls := 0
			c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Contains(body, []byte(`"ttl":"3599s"`)) {
					t.Fatal("TTL must include time spent checking the delivery")
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			// Advance the worker clock between payload construction and
			// RoundTrip, without advancing the context timer.
			c.now = func() time.Time {
				if s.prepares == 2 {
					return s.lease.LeaseUntil.Add(tc.offset)
				}
				return sampleNow
			}
			w := testWorker(s, c)
			applied, err := w.step(t.Context())
			if err != nil || applied != tc.send || (calls == 1) != tc.send || (s.finishes == 1) != tc.send {
				t.Fatal("transport and finish must both require a live lease")
			}
		})
	}
}

func TestPushWorkerShutdown(t *testing.T) {
	for _, tc := range []string{"acknowledged", "interrupted", "before send", "final check", "idle"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				s := testDeliveries()
				s.lease.LeaseUntil = time.Now().Add(time.Minute)
				s.target.Input.ExpiresAt = time.Now().Add(time.Hour)
				s.onFinish = func(ctx context.Context) {
					deadline, ok := ctx.Deadline()
					if !ok || ctx.Err() != nil || time.Until(deadline) > 3*time.Second {
						t.Fatal("unbounded or cancelled result write")
					}
				}
				if tc == "before send" {
					s.onPrepare = cancel
				}
				if tc == "final check" {
					s.onPrepare = func() {
						if s.prepares == 2 {
							cancel()
						}
					}
				}
				if tc == "idle" {
					s.claims = 1
					time.AfterFunc(1500*time.Millisecond, cancel)
				}
				calls := 0
				c := testFCMClient(t, func(r *http.Request) (*http.Response, error) {
					calls++
					cancel()
					if tc == "interrupted" {
						return nil, r.Context().Err()
					}
					return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
				})
				c.now = time.Now
				w := testWorker(s, c)
				w.Run(ctx)
				wantClaims := 1
				if tc == "idle" {
					wantClaims = 3
				}
				if s.claims != wantClaims || (s.finished.Status == "sent") != (tc == "acknowledged") || (calls == 1) != (tc == "acknowledged" || tc == "interrupted") {
					t.Fatal("worker continued after cancellation or lost a definite reply")
				}
				if tc != "acknowledged" && s.finishes != 0 {
					t.Fatal("uncertain result must return through lease expiry")
				}
			})
		})
	}
}

func TestPushWorkerFinalCheck(t *testing.T) {
	for name, change := range map[string]func(*fakeDeliveries){
		"lost permission":      func(s *fakeDeliveries) { s.ownerChanged = true },
		"mode changed":         func(s *fakeDeliveries) { s.lease.Mode = Validate },
		"reclaimed":            func(s *fakeDeliveries) { s.lease.Attempts++ },
		"owner":                func(s *fakeDeliveries) { s.target.UserID = uuid.Nil },
		"device":               func(s *fakeDeliveries) { s.target.DeviceID = uuid.Nil },
		"renewed same address": func(s *fakeDeliveries) { s.target.LastSeenAt = s.target.LastSeenAt.Add(time.Second) },
		"platform":             func(s *fakeDeliveries) { s.target.Input.Platform = "ios" },
		"target kind":          func(s *fakeDeliveries) { s.target.Input.TokenKind = "fcm_token" },
		"rotated address":      func(s *fakeDeliveries) { s.target.Input.Target = "replacement" },
		"inbox":                func(s *fakeDeliveries) { s.target.Input.InboxID = eventUUID },
		"deadline":             func(s *fakeDeliveries) { s.target.Input.ExpiresAt = sampleNow },
		"content":              func(s *fakeDeliveries) { s.target.Input.Body = "replacement" },
	} {
		t.Run(name, func(t *testing.T) {
			s := testDeliveries()
			s.onPrepare = func() {
				if s.prepares == 2 {
					change(s)
				}
			}
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				t.Fatal("stale delivery reached transport")
				return nil, nil
			})
			w := testWorker(s, c)
			applied, err := w.step(t.Context())
			if applied || err != nil || s.prepares != 2 || s.finishes != 0 {
				t.Fatal("stale attempt recorded a result")
			}
		})
	}
}

func TestPushWorkerClientSetup(t *testing.T) {
	for _, tc := range []struct {
		name            string
		prepares, calls int
		status          string
	}{
		{"ready", 2, 1, "sent"},
		{"setup error", 1, 0, "pending"},
		{"empty client", 1, 0, "pending"},
		{"too late to retry", 1, 0, "expired"},
		{"changed during setup", 1, 0, ""},
		{"cancelled", 0, 0, ""},
		{"lease elapsed", 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			now := sampleNow
			setups, calls := 0, 0
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				if setups != 1 || s.prepares != 2 {
					t.Fatal("transport called before verification")
				}
				calls++
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			c.now = func() time.Time { return now }
			w := testWorker(s, c)
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			w.logger, w.metrics = &logger, new(ResultMetrics)
			w.jitter = func(time.Duration) time.Duration { return time.Second }
			w.prepareClient = func(ctx context.Context) (*fcmClient, error) {
				setups++
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > time.Minute || s.claims != 1 || s.prepares != 0 {
					t.Fatal("setup must be inside the lease, before reading the target")
				}
				now = now.Add(10 * time.Second)
				switch tc.name {
				case "setup error":
					return c, errors.New("private setup details")
				case "empty client":
					return nil, nil
				case "too late to retry":
					s.target.Input.ExpiresAt = now.Add(15 * time.Second)
					return nil, errors.New("private setup details")
				case "changed during setup":
					s.ownerChanged = true
				case "cancelled":
					cancel()
				case "lease elapsed":
					now = s.lease.LeaseUntil
				}
				return c, nil
			}
			applied, err := w.step(ctx)
			if err != nil && err != context.Canceled || setups != 1 || s.prepares != tc.prepares || calls != tc.calls ||
				applied != (tc.status != "") || s.finished.Status != tc.status {
				t.Fatal("unexpected setup outcome")
			}
			if tc.status == "pending" && (s.finished.ErrorCode != "fcm_auth_unavailable" || !s.finished.NextAttemptAt.Equal(now.Add(31*time.Second))) {
				t.Fatal("setup failures should retry from the current time with their own error class")
			}
			if tc.status == "expired" && s.finished.ErrorCode != "fcm_auth_unavailable" {
				t.Fatal("an expired delivery must keep why it was not sent")
			}
			// A committed setup failure warns with fixed text and is counted
			// apart from FCM's own retries.
			failed := tc.status == "pending" || tc.status == "expired"
			var fields map[string]string
			if failed != (logs.Len() > 0) || failed && (json.Unmarshal(logs.Bytes(), &fields) != nil || len(fields) != 3 ||
				fields["level"] != "warn" || fields["event"] != "push_fcm_auth_unavailable" || strings.Contains(logs.String(), "private")) {
				t.Fatal("expected one static warning only for a committed setup failure")
			}
			if strings.Contains(w.metrics.Prometheus(), "skynotify_push_fcm_auth_unavailable_total 1\n") != failed {
				t.Fatal("setup failure counter did not match the committed outcome")
			}
		})
	}
	s := testDeliveries()
	w := worker{mode: On, store: s}
	if _, err := w.step(t.Context()); err != errFCMClient || s.claims != 0 {
		t.Fatal("missing preparer must not claim")
	}
}

// Each committed setup failure is counted. The warning repeats at most every
// five minutes per worker, independently of the Apple warning.
func TestPushWorkerFCMAuthWarning(t *testing.T) {
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	now := sampleNow
	c := testFCMClient(t, nil)
	c.now = func() time.Time { return now }
	w := testWorker(nil, c)
	w.logger, w.metrics = &logger, new(ResultMetrics)
	w.jitter = func(time.Duration) time.Duration { return time.Second }
	w.nextAppleWarning = sampleNow.Add(time.Hour)
	w.prepareClient = func(context.Context) (*fcmClient, error) { return nil, errFCMAuth }
	for _, tc := range []struct {
		offset time.Duration
		warn   bool
	}{
		{0, true}, {time.Minute, false}, {5*time.Minute - time.Nanosecond, false}, {5 * time.Minute, true}, {6 * time.Minute, false},
	} {
		now = sampleNow.Add(tc.offset)
		s := testDeliveries()
		s.lease.LeaseUntil = now.Add(time.Minute)
		s.target.Input.ExpiresAt = now.Add(time.Hour)
		w.store = s
		logs.Reset()
		if applied, err := w.step(t.Context()); err != nil || !applied || s.finished.ErrorCode != "fcm_auth_unavailable" {
			t.Fatal("expected a committed retry")
		}
		if tc.warn != strings.Contains(logs.String(), `"event":"push_fcm_auth_unavailable"`) || !tc.warn && logs.Len() != 0 {
			t.Fatalf("unexpected warning at %s", tc.offset)
		}
	}
	got := w.metrics.Prometheus()
	if !strings.Contains(got, "skynotify_push_fcm_auth_unavailable_total 5\n") ||
		!strings.Contains(got, `skynotify_push_deliveries_total{result="retry"} 5`+"\n") {
		t.Fatal("warning suppression affected the counters")
	}
}

func TestPushWorkerSetupDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testDeliveries()
		s.lease.LeaseUntil = time.Now().Add(2 * time.Second)
		w := worker{mode: On, store: s, recipients: testRecipientEnabled, prepareClient: func(ctx context.Context) (*fcmClient, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		applied, err := w.step(t.Context())
		if applied || err != context.DeadlineExceeded || s.prepares != 0 || s.finishes != 0 || !time.Now().Equal(s.lease.LeaseUntil) {
			t.Fatal("setup outlived its lease")
		}
	})
}
