package requests

import "time"

// SendTime is when a send is to go out. Left out of the JSON when it is not
// set: the Idempotency-Key's digest of a mail sent now is what it was before.
type SendTime struct {
	// Send later, at this time: RFC 3339 with its offset (2026-12-24T10:00:00+03:00), at least 10 minutes and at most 30 days ahead. The recipients are read then: who joined the list gets the mail, who left it, unsubscribed or turned the category off does not. The template version published now and body_variables go out as they are now. Leave it out to send at once.
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
}

// ScheduleUnsupported is a send that cannot be scheduled. Its field is read
// only to refuse it: a caller who asked for later must not have the mail go
// out now.
type ScheduleUnsupported struct {
	// Not supported here: any value is refused (409 schedule.not_supported).
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
}

// EditSchedule changes a scheduled send before it goes out. A field left out
// stays as it is. The audience and the template do not change: cancel the send
// and make another.
type EditSchedule struct {
	// The new time, by the rules of a new schedule.
	ScheduledAt *time.Time `json:"scheduled_at"`
	// The variables as they are to be, whole.
	BodyVariables map[string]interface{} `json:"body_variables"`
	// Open and click tracking, as POST /mail_tasks takes it.
	Tracking *bool `json:"tracking"`
}
