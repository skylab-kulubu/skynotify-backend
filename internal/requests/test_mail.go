package requests

import "github.com/google/uuid"

// SendTestMail is a send not made yet, to look at in a real mailbox: its
// template, its variables and its purpose, rendered for one of its recipients
// and sent to a few addresses.
type SendTestMail struct {
	TemplateID uuid.UUID `json:"template_id" validate:"required"`
	// The template's version to send, a draft too; left out, the one published now. A discarded one is refused (404 mail_test.version_unavailable).
	TemplateVersionID *uuid.UUID             `json:"template_version_id"`
	BodyVariables     map[string]interface{} `json:"body_variables"`
	// The recipient of the send the mail is rendered for: their name and address fill FullName and Email. Nothing is sent to them. Left out, you are, with your token's name and address.
	SampleRecipient *TestMailSample `json:"sample_recipient"`
	// The addresses the test goes to, at most 5. One named twice gets it once.
	Recipients []string `json:"recipients" validate:"required,min=1,max=5,dive,required,email"`
	SendPurpose
}

// TestMailSample is the recipient a test mail is rendered for.
type TestMailSample struct {
	FullName string `json:"full_name"`
	Email    string `json:"email" validate:"omitempty,email"`
}
