package requests

import "github.com/google/uuid"

// SkipCount is a send to count before it is sent, filled in the way the
// send is: a template, and either a mailing list (an internal list or a
// Keycloak group, as POST /mail_tasks takes it) or 1..100 people; never both.
type SkipCount struct {
	TemplateID uuid.UUID `json:"template_id" validate:"required"`
	// An internal mailing list or a Keycloak group. Choose exactly one of this or recipients.
	MailListID *uuid.UUID `json:"mail_list_id"`
	// The people, 1..100, as POST /mail_approvals takes them. Omit for a mailing list.
	Recipients    []MailApprovalRecipient `json:"recipients" validate:"omitempty,max=100,dive"`
	BodyVariables map[string]interface{}  `json:"body_variables"`
	// The purpose the send would go with (as POST /mail_tasks takes it).
	SendPurpose
	// The channels the send would go to; only with a Keycloak group may inbox be among them, and the answer then carries inbox.
	SendChannels
}
