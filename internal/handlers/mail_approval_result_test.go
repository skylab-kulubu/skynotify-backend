package handlers

import (
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// An approved request's opens and clicks are summed over its tracked sends
// (hub ticket ekip-postasi 09) and never withheld (Yusuf, 2026-11-24): a send
// in the system lane is summed as any other, whatever the number of tracked
// recipients.
func TestApprovalTrackingSumsTheSends(t *testing.T) {
	const submitter = "6d3c3a52-1f1b-4c1e-9d6a-1d0c9b7e2a10"
	send := func(tracked, opened, clicked int) trackedSend {
		return trackedSend{
			task:   database.TrackingTaskAccessRow{SentBy: submitter},
			report: &TrackingAggregate{TrackedRecipients: tracked, UniqueOpens: opened + 1, UniqueLikelyHumanOpens: opened, UniqueClickers: clicked},
		}
	}
	people := func(n int) []trackedSend {
		out := make([]trackedSend, n)
		for i := range out {
			out[i] = send(1, i%2, i%3/2)
		}
		return out
	}
	system := send(40, 20, 5)
	system.task.SystemLane = true
	gone := send(1, 0, 0)
	gone.report = nil

	for _, tt := range []struct {
		name  string
		sends []trackedSend
		want  *MailApprovalTracking
	}{
		{"no tracked send", nil, nil},
		{"one list send of 12", []trackedSend{send(12, 7, 3)}, &MailApprovalTracking{12, 7, 3}},
		{"one list send of 9", []trackedSend{send(9, 7, 3)}, &MailApprovalTracking{9, 7, 3}},
		{"one list send of 1", []trackedSend{send(1, 1, 0)}, &MailApprovalTracking{1, 1, 0}},
		{"12 people, one send each", people(12), &MailApprovalTracking{12, 6, 4}},
		{"9 people, one send each", people(9), &MailApprovalTracking{9, 4, 3}},
		{"Teams of 20 and 3", []trackedSend{send(20, 8, 2), send(3, 1, 1)}, &MailApprovalTracking{23, 9, 3}},
		{"Teams of 20, 5 and 5", []trackedSend{send(20, 8, 2), send(5, 1, 1), send(5, 2, 0)}, &MailApprovalTracking{30, 11, 3}},
		{"system lane", []trackedSend{system}, &MailApprovalTracking{40, 20, 5}},
		{"system lane among others", []trackedSend{send(20, 8, 2), system}, &MailApprovalTracking{60, 28, 7}},
		{"a send's totals are gone", []trackedSend{send(20, 8, 2), gone}, nil},
	} {
		got := approvalTracking(tt.sends)
		if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}
