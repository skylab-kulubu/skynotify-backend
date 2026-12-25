package handlers

import (
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/ptr"
)

// An approved request's opens and clicks are summed over its tracked sends,
// whoever reads them: a send
// in the system lane is summed as any other, whatever the number of tracked
// recipients.
func TestApprovalTrackingSumsTheSends(t *testing.T) {
	const submitter = "6d3c3a52-1f1b-4c1e-9d6a-1d0c9b7e2a10"
	send := func(tracked, opened, clicked int) trackedSend {
		return trackedSend{
			task:   database.TrackingTaskAccessRow{SentBy: submitter},
			report: &TrackingAggregate{TrackedRecipients: tracked, UniqueOpens: opened + 1, UniqueLikelyHumanOpens: opened, UniqueClickers: &clicked},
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
	system.task.SystemMail = true
	gone := send(1, 0, 0)
	gone.report = nil
	// A send whose links could not be told from the theme's: no click sum.
	unnamed := send(5, 2, 1)
	unnamed.report.UniqueClickers = nil
	want := func(tracked, opened, clicked int) *MailApprovalTracking {
		return &MailApprovalTracking{TrackedRecipients: tracked, Opened: opened, Clicked: &clicked}
	}

	for _, tt := range []struct {
		name  string
		sends []trackedSend
		want  *MailApprovalTracking
	}{
		{"no tracked send", nil, nil},
		{"one list send of 12", []trackedSend{send(12, 7, 3)}, want(12, 7, 3)},
		{"one list send of 9", []trackedSend{send(9, 7, 3)}, want(9, 7, 3)},
		{"one list send of 1", []trackedSend{send(1, 1, 0)}, want(1, 1, 0)},
		{"12 people, one send each", people(12), want(12, 6, 4)},
		{"9 people, one send each", people(9), want(9, 4, 3)},
		{"Teams of 20 and 3", []trackedSend{send(20, 8, 2), send(3, 1, 1)}, want(23, 9, 3)},
		{"Teams of 20, 5 and 5", []trackedSend{send(20, 8, 2), send(5, 1, 1), send(5, 2, 0)}, want(30, 11, 3)},
		{"system lane", []trackedSend{system}, want(40, 20, 5)},
		{"system lane among others", []trackedSend{send(20, 8, 2), system}, want(60, 28, 7)},
		{"a send's totals are gone", []trackedSend{send(20, 8, 2), gone}, nil},
		{"a send's links unnamed", []trackedSend{send(20, 8, 2), unnamed}, &MailApprovalTracking{TrackedRecipients: 25, Opened: 10}},
	} {
		got := approvalTracking(tt.sends)
		if (got == nil) != (tt.want == nil) || (got != nil && (got.TrackedRecipients != tt.want.TrackedRecipients ||
			got.Opened != tt.want.Opened || !ptr.Equal(got.Clicked, tt.want.Clicked))) {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// A Leader's seat is told the opens and clicks of ten still tracked people or more;
// of fewer it is told only that they are few, and of nobody nothing.
func TestWithholdFewTrackedPeople(t *testing.T) {
	for still, want := range map[int]struct{ given, withheld bool }{
		0: {false, false}, 1: {false, true}, 9: {false, true}, 10: {true, false},
	} {
		result := MailApprovalResult{Sent: 12, Tracking: &MailApprovalTracking{TrackedRecipients: 14}}
		result.withholdFew(still)
		if (result.Tracking != nil) != want.given || result.TrackingWithheld != want.withheld || result.Sent != 12 ||
			(want.given && result.Tracking.TrackedRecipients != still) {
			t.Errorf("%d still tracked: %+v", still, result)
		}
	}
	untracked := MailApprovalResult{Sent: 3}
	if untracked.withholdFew(3); untracked.TrackingWithheld {
		t.Error("untracked reads as few")
	}
}

// A Leader's seat is told why someone got no inbox item only when ten people
// or more were to get one; how many got none always.
func TestApprovalInboxWithholdsTheReasonsOfFew(t *testing.T) {
	counts := func(written int) *mailer.InboxCounts {
		return &mailer.InboxCounts{Written: written, Skipped: mailer.InboxSkipped{NoAccount: 1, Preference: 2, Disabled: 1}}
	}
	for _, tt := range []struct {
		written  int
		few, why bool
	}{{0, true, false}, {5, true, false}, {6, true, true}, {0, false, true}} {
		got := approvalInbox(counts(tt.written), tt.few)
		s := got.Skipped
		reasons := []*int{s.NoAccount, s.Preference, s.Disabled, s.AlreadyReceived}
		sum := s.ReasonWithheld
		for _, n := range reasons {
			if (n != nil) != tt.why {
				t.Errorf("%+v: reasons %v", tt, reasons)
			}
			if n != nil {
				sum += *n
			}
		}
		if got.Written != tt.written || sum != 4 || (s.ReasonWithheld == 0) != tt.why {
			t.Errorf("%+v: %+v, %d without an item", tt, got, sum)
		}
	}
	if approvalInbox(nil, true) != nil {
		t.Error("no inbox reads as one")
	}
}
