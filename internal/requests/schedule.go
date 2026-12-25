package requests

import "time"

// ScheduleMailTask is a send to a list or a Keycloak group that goes out
// later: CreateMailTask with its time.
type ScheduleMailTask struct {
	CreateMailTask
	SendTime
}

// ScheduleSingleMail is a mail to one person that goes out later:
// SendSingleMail with its time.
type ScheduleSingleMail struct {
	SendSingleMail
	SendTime
}

// SendTime is when a scheduled send is to go out. Its field hides the one the
// send's own body refuses (NoSendTime).
type SendTime struct {
	// When it goes out: RFC 3339 with its offset (2026-12-24T10:00:00+03:00), at least 10 minutes and at most 30 days ahead. The recipients are read then: who joined the list gets the mail, who left it, unsubscribed or turned the category off does not. The template version published now and body_variables go out as they are now.
	ScheduledAt *time.Time `json:"scheduled_at" validate:"required"`
}

// NoSendTime is a send that goes out at once. A send is scheduled at an
// endpoint of its own, which a SkyNotify from before scheduling does not have:
// it would not know this field, and send at once what was asked for later. The
// field is read only to refuse it. Left out of the JSON when it is not set: the
// Idempotency-Key's digest of a mail is what it was before.
type NoSendTime struct {
	// Not taken here: this endpoint sends at once, and any value but null is refused with nothing sent (422 schedule.wrong_endpoint, params.endpoint the one that schedules).
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
}

// ScheduleUnsupported is a send that cannot be scheduled. Its field is read
// only to refuse it: a caller who asked for later must not have the mail go
// out now.
type ScheduleUnsupported struct {
	// Not supported here: any value but null is refused (409 schedule.not_supported).
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
}

// EditScheduledNews is what an edit changes of a scheduled News send, instead
// of its variables.
type EditScheduledNews struct {
	// A News send's subject, as POST /news_sends takes it: "" for the record's title.
	Subject *string `json:"subject" validate:"omitempty,max=200"`
	// Its preview text: "" for the record's summary.
	Preheader *string `json:"preheader" validate:"omitempty,max=300"`
	// full or summary.
	Format *string `json:"format" validate:"omitempty,oneof=full summary" enums:"full,summary"`
	// Take the record's version now in place of the one it was scheduled with. A subject, a preview text or an inbox text its sender wrote stays.
	RefreshSource bool `json:"refresh_source"`
}

// Asked says the edit names any of them.
func (e EditScheduledNews) Asked() bool {
	return e.Subject != nil || e.Preheader != nil || e.Format != nil || e.RefreshSource
}

// EditSchedule changes a scheduled send before it goes out. A field left out
// stays as it is. The audience and the template do not change: cancel the send
// and make another.
type EditSchedule struct {
	// The new time, by the rules of a new schedule.
	ScheduledAt *time.Time `json:"scheduled_at"`
	// The variables as they are to be, whole: every one the template's subject and HTML use, one left empty as "" (400 schedule.variables_missing).
	BodyVariables map[string]interface{} `json:"body_variables"`
	// Open and click tracking, as POST /mail_tasks takes it.
	Tracking *bool `json:"tracking"`
	EditScheduledNews
	// The schedule.revision you read the send at. The edit is refused when the send was edited since (409 schedule.changed); left out, it is not compared.
	Revision *int `json:"revision" validate:"omitempty,min=1"`
}
