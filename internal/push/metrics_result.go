package push

import (
	"fmt"
	"strings"
	"sync"
)

// ResultMetrics counts committed worker outcomes. The zero value is ready
// to use. The device address, content and raw errors never enter a series.
type ResultMetrics struct {
	mu      sync.Mutex
	results map[string]uint64
	apple   uint64
	fcmAuth uint64
}

func (m *ResultMetrics) record(status, code string) {
	if m == nil {
		return
	}
	result := status
	switch status {
	case "sent", "validated", "expired":
	case "pending":
		result = "retry"
	case "failed":
		switch code {
		case "refused", "unregistered":
			result = code
		case "opted_out":
			result = "refused"
		}
	default:
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.results == nil {
		m.results = make(map[string]uint64)
	}
	m.results[result]++
	if status == "failed" && code == "third_party_auth_error" {
		m.apple++
	}
}

// recordFCMAuth counts a committed attempt that never reached FCM because
// its authorization could not be prepared.
func (m *ResultMetrics) recordFCMAuth() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fcmAuth++
}

// Prometheus returns the fixed result series, including zero counts. Apple
// errors are also included in failed. A disabled worker supplies nil.
func (m *ResultMetrics) Prometheus() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	b.WriteString("# HELP skynotify_push_deliveries_total Committed push worker outcomes by result.\n")
	b.WriteString("# TYPE skynotify_push_deliveries_total counter\n")
	for _, result := range []string{"sent", "validated", "retry", "failed", "expired", "unregistered", "refused"} {
		fmt.Fprintf(&b, "skynotify_push_deliveries_total{result=%q} %d\n", result, m.results[result])
	}
	b.WriteString("# HELP skynotify_push_apple_auth_errors_total Committed iOS third-party authentication failures.\n")
	b.WriteString("# TYPE skynotify_push_apple_auth_errors_total counter\n")
	fmt.Fprintf(&b, "skynotify_push_apple_auth_errors_total %d\n", m.apple)
	b.WriteString("# HELP skynotify_push_fcm_auth_unavailable_total Committed attempts without FCM authorization, also counted as retry or expired.\n")
	b.WriteString("# TYPE skynotify_push_fcm_auth_unavailable_total counter\n")
	fmt.Fprintf(&b, "skynotify_push_fcm_auth_unavailable_total %d\n", m.fcmAuth)
	return b.String()
}
