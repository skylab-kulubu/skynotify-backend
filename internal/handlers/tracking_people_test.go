package handlers

import (
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// Who reads a send's people (Yusuf, 2026-11-24; ADR-0074 addendum 2026-11-24
// items 3 and 4): skynotify:mails:read always, mail the system sends included;
// the send's own sender without it, but never a service, nor the person mail
// the system sends names as its sender. The old tracking role opens nothing by
// itself.
func TestTrackingPeopleReadableByMailsReadAndTheSender(t *testing.T) {
	const sender = "6d3c3a52-1f1b-4c1e-9d6a-1d0c9b7e2a10"
	const other = "0b8a0f43-6f7e-4d3a-8f2b-5c1d2e3f4a50"
	person := database.TrackingTaskAccessRow{SentBy: sender}
	system := database.TrackingTaskAccessRow{SentBy: sender, SystemLane: true}
	reader := []string{"skynotify:access", MailsReadRole}
	access := []string{"skynotify:access"}
	oldRole := []string{"skynotify:access", "skynotify:mails:tracking:read"}
	for _, tt := range []struct {
		name    string
		caller  contentCaller
		service bool
		task    database.TrackingTaskAccessRow
		want    bool
	}{
		{"sender without mails:read", contentCaller{sub: sender, roles: access}, false, person, true},
		{"sender with mails:read", contentCaller{sub: sender, roles: reader}, false, person, true},
		{"mails:read, another's send", contentCaller{sub: other, roles: reader}, false, person, true},
		{"mails:read, system mail", contentCaller{sub: other, roles: reader}, false, system, true},
		{"mails:read, a service", contentCaller{sub: other, roles: reader}, true, system, true},
		{"another person without mails:read", contentCaller{sub: other, roles: access}, false, person, false},
		{"the old tracking role alone", contentCaller{sub: other, roles: oldRole}, false, person, false},
		{"no subject", contentCaller{roles: access}, false, database.TrackingTaskAccessRow{}, false},
		{"service sender without mails:read", contentCaller{sub: sender, roles: access}, true, person, false},
		{"system mail's named sender without mails:read", contentCaller{sub: sender, roles: access}, false, system, false},
	} {
		if got := trackingPeopleReadable(tt.caller, tt.service, tt.task); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
