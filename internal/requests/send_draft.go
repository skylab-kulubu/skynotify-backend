package requests

import (
	"time"

	"github.com/google/uuid"
)

// SaveMailTaskDraft is a send as its author left it: every field may be
// missing. What is missing or cannot go is said when it is sent.
type SaveMailTaskDraft struct {
	// The revision you read, or 0 for a new draft. The write is refused when the draft was written since (409 mail_task_draft.changed).
	Revision   int        `json:"revision" validate:"min=0"`
	TemplateID *uuid.UUID `json:"template_id"`
	// An internal mailing list or a Keycloak group; or recipients, never both.
	MailListID *uuid.UUID `json:"mail_list_id"`
	// The people, at most 100, each address once (compared case-insensitively); each gets a send of their own.
	Recipients    []MailApprovalRecipient `json:"recipients" validate:"omitempty,max=100,dive"`
	BodyVariables map[string]interface{}  `json:"body_variables"`
	// Open and click tracking, as POST /mail_tasks and /mail_tasks/single take it.
	Tracking bool `json:"tracking"`
	// Kept as given; checked when the draft is sent.
	SendPurpose
	// Where it is to go, and what its inbox items say, as POST /mail_tasks takes them. Kept as given and checked when the draft is sent, but while SkyNotify's inbox channel is off (MANUAL_INBOX_CHANNEL) a draft that names the inbox is refused like the send.
	SendChannels
	// When it is to go out; null to go at once when it is sent. A draft does not go out on its own: sending it schedules it, and the time is checked then.
	ScheduledAt *time.Time `json:"scheduled_at"`
}

// SendMailTaskDraft sends a draft as it was read.
type SendMailTaskDraft struct {
	// The revision you read: what is sent is what you saw (409 mail_task_draft.changed when the draft was written since).
	Revision int `json:"revision" validate:"required,min=1"`
}
