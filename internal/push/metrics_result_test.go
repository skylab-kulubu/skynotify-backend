package push

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestPushResultMetrics(t *testing.T) {
	if (*ResultMetrics)(nil).Prometheus() != "" {
		t.Fatal("disabled counters returned output")
	}
	m := new(ResultMetrics)
	check := func(results map[string]string, apple string) {
		t.Helper()
		body := m.Prometheus()
		if strings.Count(body, "skynotify_push_deliveries_total{") != 8 ||
			!strings.Contains(body, "skynotify_push_apple_auth_errors_total "+apple+"\n") ||
			!strings.Contains(body, "skynotify_push_fcm_auth_unavailable_total 0\n") ||
			strings.Contains(body, "private") {
			t.Fatal("unexpected series")
		}
		for _, result := range []string{"sent", "validated", "retry", "failed", "expired", "unregistered", "refused", "core_category_refused"} {
			want := results[result]
			if want == "" {
				want = "0"
			}
			if !strings.Contains(body, `skynotify_push_deliveries_total{result="`+result+`"} `+want+"\n") {
				t.Errorf("wrong %s counter", result)
			}
		}
	}
	check(nil, "0")
	m.record("private", "private")
	for _, status := range []string{"sent", "validated", "expired", "pending", "failed"} {
		m.record(status, "private")
	}
	m.record("failed", "unregistered")
	m.record("failed", "refused")
	m.record("failed", "core_category_refused")
	m.record("failed", "third_party_auth_error")
	check(map[string]string{"sent": "1", "validated": "1", "retry": "1", "failed": "2", "expired": "1", "unregistered": "1", "refused": "1", "core_category_refused": "1"}, "1")
}

func TestPushWorkerMetrics(t *testing.T) {
	const apple = `{"error":{"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`
	for _, tc := range []struct {
		name   string
		result string
	}{
		{"committed", "failed"}, {"write failed", ""}, {"lost lease", ""}, {"refused initially", "refused"},
		{"refused finally", "refused"}, {"expired during prepare", "expired"}, {"retry expired during write", "expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testDeliveries()
			s.target.Input.Platform, s.target.Input.Unseen = "ios", new(int)
			s.onPrepare = func() {
				switch tc.name {
				case "refused initially":
					s.ownerChanged = true
					s.target.refusalStatus = "failed"
				case "refused finally":
					if s.prepares == 2 {
						s.ownerChanged = true
						s.target.refusalStatus = "failed"
					}
				case "expired during prepare":
					s.ownerChanged = true
					s.target.refusalStatus = "expired"
				}
			}
			c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
				switch tc.name {
				case "write failed":
					s.fail = "finish"
				case "lost lease":
					s.lease.Attempts++
				case "retry expired during write":
					s.storedStatus = "expired"
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(apple))}, nil
			})
			w := testWorker(s, c)
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			w.logger = &logger
			w.metrics = new(ResultMetrics)
			before := w.metrics.Prometheus()
			_, err := w.step(t.Context())
			if (err != nil) != (tc.name == "write failed") {
				t.Fatal("unexpected store outcome")
			}
			if (logs.Len() > 0) != (tc.name == "committed") {
				t.Fatal("only a committed Apple authorization error should warn")
			}
			got := w.metrics.Prometheus()
			if tc.result == "" {
				if got != before {
					t.Fatal("uncommitted write counted")
				}
				return
			}
			if !strings.Contains(got, `skynotify_push_deliveries_total{result="`+tc.result+`"} 1`+"\n") || strings.Count(got, "} 1\n") != 1 ||
				strings.Contains(got, "skynotify_push_apple_auth_errors_total 1\n") != (tc.name == "committed") {
				t.Fatal("metric did not match the committed outcome")
			}
		})
	}
}

func TestPushWorkerAppleWarning(t *testing.T) {
	const apple = `{"error":{"message":"private response","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	var reply string
	now := sampleNow
	c := testFCMClient(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	c.now = func() time.Time { return now }
	w := testWorker(nil, c)
	w.logger, w.metrics = &logger, new(ResultMetrics)
	for _, tc := range []struct {
		offset         time.Duration
		platform, body string
		warn           bool
	}{
		{0, "ios", "{}", false},
		{0, "ios", apple, true},
		{0, "android", apple, false},
		{0, "ios", apple, false},
		{5*time.Minute - time.Nanosecond, "ios", apple, false},
		{5 * time.Minute, "ios", apple, true},
		{5*time.Minute + time.Second, "ios", apple, false},
	} {
		now, reply = sampleNow.Add(tc.offset), tc.body
		s := testDeliveries()
		s.lease.LeaseUntil = now.Add(time.Minute)
		s.target.Input.Platform = tc.platform
		if tc.platform == "ios" {
			s.target.Input.Unseen = new(int)
		}
		w.store = s
		logs.Reset()
		if applied, err := w.step(t.Context()); err != nil || !applied || (s.finished.Status == "failed") != (tc.platform == "ios" && tc.body == apple) {
			t.Fatal("only a confirmed Apple error fails its delivery")
		}
		if !tc.warn {
			if logs.Len() != 0 {
				t.Fatalf("unexpected warning for %s at %s", tc.platform, tc.offset)
			}
			continue
		}
		var fields map[string]string
		if json.Unmarshal(logs.Bytes(), &fields) != nil || len(fields) != 3 ||
			fields["level"] != "warn" || fields["event"] != "push_apple_auth_error" ||
			fields["message"] != "FCM rejected iOS authorization. Check the APNs configuration." {
			t.Fatal("expected one static Apple authorization warning")
		}
	}
	got := w.metrics.Prometheus()
	if !strings.Contains(got, "skynotify_push_apple_auth_errors_total 5\n") ||
		!strings.Contains(got, `skynotify_push_deliveries_total{result="failed"} 5`+"\n") {
		t.Fatal("warning suppression affected recorded failures")
	}
}
