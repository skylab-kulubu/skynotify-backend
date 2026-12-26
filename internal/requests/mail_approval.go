package requests

import (
	"time"

	"github.com/google/uuid"
)

// SubmitMailApproval is a send submitted for Mail onayı, filled in the way a
// send is: a template, and either a mailing list — an internal list or a
// Keycloak group, as POST /mail_tasks takes it — or 1..100 people, each sent
// to on their own as POST /mail_tasks/single sends to one; never both.
type SubmitMailApproval struct {
	TemplateID uuid.UUID `json:"template_id" validate:"required"`
	// An internal mailing list or a Keycloak group. Choose exactly one of this,
	// manual recipients or form_source_id.
	MailListID *uuid.UUID `json:"mail_list_id"`
	// An immutable snapshot prepared by Forms for this caller. Never with a
	// list or browser-supplied recipients. Manual recipients retain max=100.
	FormSourceID *uuid.UUID `json:"form_source_id"`
	// Team mail (ADR-0067 addendum of 2026-11-08): Teams the caller leads, as GET /me/team_audiences lists them, 1..50. Choose exactly one of this, mail_list_id, recipients or form_source_id. No skynotify:lists:read is needed; a picked Sub-team of a picked Team is dropped; each remaining Team is its own send once approved, always duyuru with its own category team:<id>:duyuru (purpose may be omitted or duyuru, category omitted or one of the picked Teams'); a person in two picked Teams gets one mail. A Leader without skynotify:access sends only the free announcement (template free.basic).
	TeamIDs []uuid.UUID `json:"team_ids" validate:"omitempty,max=50"`
	// The people, 1..100, each address once (compared case-insensitively); each gets a send of their own. Omit for a mailing list or Forms source.
	Recipients []MailApprovalRecipient `json:"recipients" validate:"omitempty,max=100,dive"`
	// The recipients were brought from a form by Forms' older transfer, which names them by address and has no form_source_id: the send is islem only (400 mail_task.purpose_not_allowed), as is every later resubmission to people. Ignored for any other audience.
	FromForm      bool                   `json:"from_form"`
	BodyVariables map[string]interface{} `json:"body_variables"`
	// Open and click tracking for the send once approved (as POST /mail_tasks takes it). Ignored (and kept false) while SkyNotify's tracking is off and for a Forms source. A System or sensitive template (to people, a template that says nothing counts as sensitive) gets the pixel only, none of its links rewritten. People named here are looked up in Keycloak by address when the request is sent, as POST /mail_tasks/single does: one enabled account with that verified primary e-mail; an address without one is tracked too.
	Tracking bool `json:"tracking"`
	// The purpose of the send once approved (as POST /mail_tasks takes it): islem only to people or to a Forms source.
	SendPurpose
	SendChannels
	NoAttachments
	// When it is to go out, if not at its approval: RFC 3339 with its offset, at least 10 minutes and at most 30 days ahead. The approver may change it. It never goes out unapproved: one whose time comes first waits for an approval with another time, or to go out at once. Not for a Forms source.
	ScheduledAt *time.Time `json:"scheduled_at"`
}

// MailApprovalRecipient is one person a request goes to.
type MailApprovalRecipient struct {
	Email string `json:"email" validate:"required,email"`
	// Empty when the submitter knows only the address.
	FullName string `json:"full_name"`
}

// ApproveMailApproval approves a pending request and sends it. With no
// body_variables, channels or inbox it goes out exactly as submitted; with any
// of them, the approver's edit goes out instead, recorded and told to the
// submitter.
type ApproveMailApproval struct {
	// The variables as the approver edited them, whole. Leave them out to send the request as it stands.
	BodyVariables map[string]interface{} `json:"body_variables"`
	ChannelsEdit
	// A word for the submitter, mailed with the decision.
	Note string `json:"note" validate:"max=2000"`
	// When it goes out, in place of the time it asks for; RFC 3339 with its offset, at least 10 minutes and at most 30 days ahead. Left out, a request that asks for a time goes out then.
	ScheduledAt *time.Time `json:"scheduled_at"`
	// Send it now, whatever time it asks for. Never with scheduled_at.
	SendNow bool `json:"send_now"`
	// The revision of the request you read, as reading it answers it: the decision is refused when the request has changed since (409 mail_approval.changed, params.revision), and nothing is decided. Send it always. Left out it is not compared, for now, and the event of the decision says so (seen_revision is null); a coming version requires it.
	Revision *int `json:"revision" validate:"omitempty,min=1"`
}

// ScheduleMailApproval changes when an approved request goes out: one of the
// two.
type ScheduleMailApproval struct {
	// Its new time: RFC 3339 with its offset, at least 10 minutes and at most 30 days ahead.
	ScheduledAt *time.Time `json:"scheduled_at"`
	// Send it now: it goes out within half a minute.
	SendNow bool `json:"send_now"`
}

// ReturnMailApproval hands an approver's edit of a pending request back to
// its submitter, who accepts it — and it goes out — or declines it.
type ReturnMailApproval struct {
	// The variables as the approver edited them, whole. Leave them out to edit only the channels or the inbox text: one of body_variables, channels and inbox is required, and something must differ from the request's.
	BodyVariables map[string]interface{} `json:"body_variables"`
	ChannelsEdit
	// A word for the submitter, mailed with the decision.
	Note string `json:"note" validate:"max=2000"`
	// The revision of the request you read, as reading it answers it: the decision is refused when the request has changed since (409 mail_approval.changed, params.revision), and nothing is decided. Send it always. Left out it is not compared, for now, and the event of the decision says so (seen_revision is null); a coming version requires it.
	Revision *int `json:"revision" validate:"omitempty,min=1"`
}

// RejectMailApproval refuses a pending request, with the reason the
// submitter is told.
type RejectMailApproval struct {
	Reason string `json:"reason" validate:"required,max=2000"`
	// The revision of the request you read, as reading it answers it: the decision is refused when the request has changed since (409 mail_approval.changed, params.revision), and nothing is decided. Send it always. Left out it is not compared, for now, and the event of the decision says so (seen_revision is null); a coming version requires it.
	Revision *int `json:"revision" validate:"omitempty,min=1"`
}

// AcceptMailApproval is a submitter taking an approver's returned edit.
type AcceptMailApproval struct {
	// The revision of the request you read, as reading it answers it: the decision is refused when the request has changed since (409 mail_approval.changed, params.revision), and nothing is decided. Send it always. Left out it is not compared, for now, and the event of the decision says so (seen_revision is null); a coming version requires it.
	Revision *int `json:"revision" validate:"omitempty,min=1"`
}

// DeclineMailApproval is a submitter refusing an approver's returned edit.
type DeclineMailApproval struct {
	// A word for the record: why the edit was not taken.
	Note string `json:"note" validate:"max=2000"`
	// The revision of the request you read, as reading it answers it: the decision is refused when the request has changed since (409 mail_approval.changed, params.revision), and nothing is decided. Send it always. Left out it is not compared, for now, and the event of the decision says so (seen_revision is null); a coming version requires it.
	Revision *int `json:"revision" validate:"omitempty,min=1"`
}
