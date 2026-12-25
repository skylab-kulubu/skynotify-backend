package requests_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// A scheduled send's body is the send's own with a time, which the send's own
// body only takes to refuse. The server reads bodies with sonic, the tests'
// apps with encoding/json: in both the time is the schedule's.
func TestAScheduledSendsTimeIsReadAsTheSchedules(t *testing.T) {
	const body = `{"recipient_email":"ayse@example.com","mail_list_id":"20000000-0000-4000-8000-000000000001","scheduled_at":"2026-12-24T10:00:00+03:00"}`
	want := time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC)
	for name, decode := range map[string]func([]byte, any) error{"sonic": sonic.Unmarshal, "encoding/json": json.Unmarshal} {
		var list requests.ScheduleMailTask
		var single requests.ScheduleSingleMail
		if err := errors.Join(decode([]byte(body), &list), decode([]byte(body), &single)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if list.ScheduledAt == nil || !list.ScheduledAt.Equal(want) || list.CreateMailTask.ScheduledAt != nil || list.MailListID.String() != "20000000-0000-4000-8000-000000000001" {
			t.Errorf("%s reads a list send at %v (its own body's %v)", name, list.ScheduledAt, list.CreateMailTask.ScheduledAt)
		}
		if single.ScheduledAt == nil || !single.ScheduledAt.Equal(want) || single.SendSingleMail.ScheduledAt != nil || single.RecipientEmail != "ayse@example.com" {
			t.Errorf("%s reads a single mail at %v (its own body's %v)", name, single.ScheduledAt, single.SendSingleMail.ScheduledAt)
		}

		var now requests.SendSingleMail
		if err := decode([]byte(body), &now); err != nil || now.ScheduledAt == nil {
			t.Errorf("%s: a mail sent at once does not see the time it must refuse (%v)", name, err)
		}
	}
}

// Its fields are named in a validation error as the send's own are, and its
// time is required.
func TestAScheduledSendIsValidatedAsTheSendIs(t *testing.T) {
	fields := func(body any) []string {
		t.Helper()
		var invalid validator.ValidationErrors
		if err := validator.NewStructValidator().Validate(body); !errors.As(err, &invalid) {
			t.Fatalf("%T is valid: %v", body, err)
		}
		var names []string
		for _, field := range validator.ParseValidationErrors(invalid) {
			names = append(names, field.Field+" "+field.Code)
		}
		return names
	}
	for _, tc := range []struct{ now, later any }{
		{&requests.CreateMailTask{}, &requests.ScheduleMailTask{}},
		{&requests.SendSingleMail{TemplateKey: "!"}, &requests.ScheduleSingleMail{SendSingleMail: requests.SendSingleMail{TemplateKey: "!"}}},
	} {
		if now, later := fields(tc.now), fields(tc.later); !slices.Equal(later, append(now, "scheduled_at required")) {
			t.Errorf("%T: %v, want %v and scheduled_at", tc.later, later, now)
		}
	}
}
