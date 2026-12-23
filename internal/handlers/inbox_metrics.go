package handlers

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// inboxSource is what wrote an inbox item: a notification a service or an
// operator sent, Mail onayı telling its approvers and submitter, or a send
// made by hand with the inbox among its channels.
type inboxSource int

const (
	inboxFromNotification inboxSource = iota
	inboxFromApproval
	inboxFromSend
)

var inboxSources = [...]string{inboxFromNotification: "notification", inboxFromApproval: "approval", inboxFromSend: "send"}

// InboxMetrics counts the inbox items this process wrote, for /v1/metrics:
// counts by source, never a person or a notification's type. Nil counts
// nothing.
type InboxMetrics struct {
	written [len(inboxSources)]atomic.Int64
}

func (m *InboxMetrics) wrote(source inboxSource, n int) {
	if m != nil {
		m.written[source].Add(int64(n))
	}
}

// WroteSend counts the items a send made by hand wrote
// (mailer.WithInboxWritten).
func (m *InboxMetrics) WroteSend(n int) { m.wrote(inboxFromSend, n) }

// Prometheus is the inbox's series on /v1/metrics.
func (m *InboxMetrics) Prometheus() string {
	if m == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("# HELP skynotify_inbox_items_written_total Inbox items this process wrote, by what wrote them.\n")
	b.WriteString("# TYPE skynotify_inbox_items_written_total counter\n")
	for source, name := range inboxSources {
		fmt.Fprintf(&b, "skynotify_inbox_items_written_total{source=%q} %d\n", name, m.written[source].Load())
	}
	return b.String()
}
