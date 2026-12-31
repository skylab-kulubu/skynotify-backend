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
	causes  map[string]uint64
}

// resultCauses are the counters of what holds deliveries back, apart from
// their results: skynotify_push_<name>_total.
var resultCauses = []struct{ name, help string }{
	{"fcm_auth_unavailable", "Committed attempts without FCM authorization, also counted as retry or expired."},
	{"fcm_forbidden", "Committed attempts FCM answered 403: the service account's permission, or a device of another sender."},
	{"preference_unavailable", "Committed attempts that waited for core's push preference, also counted as retry or expired."},
	{"core_channel_refused", "Questions core refused because it does not know the push channel."},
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
		case "refused", "unregistered", "core_category_refused":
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

// recordCause counts one of resultCauses.
func (m *ResultMetrics) recordCause(name string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.causes == nil {
		m.causes = make(map[string]uint64)
	}
	m.causes[name]++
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
	for _, result := range []string{"sent", "validated", "retry", "failed", "expired", "unregistered", "refused", "core_category_refused"} {
		fmt.Fprintf(&b, "skynotify_push_deliveries_total{result=%q} %d\n", result, m.results[result])
	}
	b.WriteString("# HELP skynotify_push_apple_auth_errors_total Committed iOS third-party authentication failures.\n")
	b.WriteString("# TYPE skynotify_push_apple_auth_errors_total counter\n")
	fmt.Fprintf(&b, "skynotify_push_apple_auth_errors_total %d\n", m.apple)
	for _, cause := range resultCauses {
		name := "skynotify_push_" + cause.name + "_total"
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", name, cause.help, name, name, m.causes[cause.name])
	}
	return b.String()
}
