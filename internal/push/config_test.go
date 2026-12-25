package push

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
)

func TestPushConfigOff(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		cfg, err := ConfigFromEnv(func(name string) string {
			if name != "SKYNOTIFY_PUSH" {
				t.Fatal("off read provider settings")
			}
			return mode
		})
		if err != nil || cfg.Mode() != Off || cfg.prepareClient != nil {
			t.Fatal("off configured a sender")
		}
		cfg.Run(t.Context(), nil, nil, nil, nil)
	}
}

func TestPushConfigInvalid(t *testing.T) {
	for _, tc := range []struct {
		mode, project, raw, field string
	}{
		{"unknown-mode", "", "", "SKYNOTIFY_PUSH"},
		{"validate", "", "", "SKYNOTIFY_FCM_PROJECT_ID"},
		{"on", "wrong/project", "", "SKYNOTIFY_FCM_PROJECT_ID"},
		{"on", "12345678", "", "SKYNOTIFY_FCM_PROJECT_ID"},
		{"validate", "sample-project", "", "SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON"},
		{"on", "sample-project", "   ", "SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON"},
		{"on", "sample-project", "invalid-json", "SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON"},
		{"validate", "sample-project", "invalid-json", "SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON"},
	} {
		env := map[string]string{
			"SKYNOTIFY_PUSH": tc.mode, "SKYNOTIFY_FCM_PROJECT_ID": tc.project,
			"SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON": tc.raw,
		}
		cfg, err := ConfigFromEnv(func(name string) string { return env[name] })
		if err == nil || !strings.Contains(err.Error(), tc.field) || cfg.Mode().Writes() || cfg.prepareClient != nil {
			t.Errorf("expected startup failure naming %s", tc.field)
			continue
		}
		for _, value := range []string{"unknown-mode", tc.project, strings.TrimSpace(tc.raw)} {
			if value != "" && strings.Contains(err.Error(), value) {
				t.Fatal("configuration error included an input value")
			}
		}
	}
}

func TestPushConfigLazyProvider(t *testing.T) {
	for _, mode := range []Mode{Validate, On} {
		t.Run(string(mode), func(t *testing.T) {
			env := map[string]string{
				"SKYNOTIFY_PUSH": string(mode), "SKYNOTIFY_FCM_PROJECT_ID": "sample-project",
				"SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON": "synthetic",
			}
			setups, prepares, calls := 0, 0, 0
			provider := func(project, raw string) (func(context.Context) (http.RoundTripper, error), error) {
				setups++
				if project != "sample-project" || raw != "synthetic" {
					t.Fatal("wrong local configuration")
				}
				return func(ctx context.Context) (http.RoundTripper, error) {
					prepares++
					if ctx.Err() != nil {
						return nil, errors.New("private provider detail")
					}
					return fcmTrip(func(r *http.Request) (*http.Response, error) {
						calls++
						var req struct {
							ValidateOnly *bool `json:"validate_only"`
						}
						if r.URL.Path != "/v1/projects/sample-project/messages:send" || json.NewDecoder(r.Body).Decode(&req) != nil {
							t.Fatal("unexpected FCM request")
						}
						if mode == On && req.ValidateOnly != nil || mode == Validate && (req.ValidateOnly == nil || !*req.ValidateOnly) {
							t.Fatal("wrong delivery mode")
						}
						return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
					}), nil
				}, nil
			}
			cfg, err := configFromEnv(func(name string) string { return env[name] }, provider)
			if err != nil || cfg.Mode() != mode || setups != 1 || prepares != 0 || calls != 0 {
				t.Fatal("startup must only validate settings locally")
			}
			s := testDeliveries()
			s.lease.Mode = mode
			s.lease.LeaseUntil = time.Now().Add(time.Minute)
			s.target.Input.ExpiresAt = s.lease.LeaseUntil
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			s.onFinish = func(context.Context) { cancel() }
			cfg.run(ctx, s, testRecipientEnabled, testPreferences(nil), &ResultMetrics{})
			want := "sent"
			if mode == Validate {
				want = "validated"
			}
			if s.finished.Status != want || s.claims != 1 || prepares != 1 || calls != 1 {
				t.Fatal("configured worker did not complete one delivery")
			}
			if _, err := cfg.prepareClient(ctx); err != errFCMClient {
				t.Fatal("provider error escaped")
			}
		})
	}
}

// Feed the same recipient's successive deliveries to one running worker.
type recipientSequence struct {
	*fakeDeliveries
	outcomes []deliveryResult
	cancel   context.CancelFunc
}

func (s *recipientSequence) Finish(ctx context.Context, l lease, r deliveryResult) (string, error) {
	status, err := s.fakeDeliveries.Finish(ctx, l, r)
	s.outcomes = append(s.outcomes, r)
	s.claims = 0 // make the next delivery available
	if s.cancel != nil && len(s.outcomes) == 3 {
		s.cancel()
	}
	return status, err
}

func TestPushConfigRecipientChanges(t *testing.T) {
	calls, lookups := 0, 0
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := &recipientSequence{fakeDeliveries: testDeliveries(), cancel: cancel}
	s.lease.LeaseUntil = time.Now().Add(time.Minute)
	s.target.Input.ExpiresAt = time.Now().Add(time.Hour)
	cfg := Config{mode: On, prepareClient: func(context.Context) (*fcmClient, error) {
		return newFCMClient("sample-project", fcmTrip(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}), time.Second)
	}}
	people := testRecipientResolver(func(ctx context.Context, id string) (*gocloak.User, error) {
		if id != s.target.UserID.String() || ctx.Err() != nil {
			t.Fatal("expected the delivery recipient and a live context")
		}
		lookups++
		if lookups == 3 {
			return nil, errors.New("private directory details")
		}
		enabled := lookups == 1
		return &gocloak.User{ID: &id, Enabled: &enabled}, nil
	})
	cfg.run(ctx, s, people, testPreferences(nil), &ResultMetrics{})
	if calls != 1 || lookups != 3 || len(s.outcomes) != 3 {
		t.Fatal("only the enabled recipient should reach FCM")
	}
	for i, want := range []struct{ status, code string }{
		{"sent", ""},
		{"failed", "refused"},
		{"pending", "directory_unavailable"},
	} {
		if s.outcomes[i].Status != want.status || s.outcomes[i].ErrorCode != want.code {
			t.Fatalf("unexpected FCM attempt or directory decision at step %d", i+1)
		}
	}
}
