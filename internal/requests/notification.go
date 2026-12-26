package requests

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// MaxNotificationRecipients is how many people one POST /v1/notifications
// may name.
const MaxNotificationRecipients = 1000

// SendNotification is POST /v1/notifications: what happened (type), to whom
// (recipients, people by their Keycloak sub), the variables its text needs
// and where it came from. SkyNotify picks each person's channels.
type SendNotification struct {
	// The notification type's key (GET /notification_types), the Template key's alphabet.
	Type string `json:"type" validate:"required,templatekey" example:"event.cancelled"`
	// The people, each once (a sub named again is counted in duplicates and left out).
	Recipients []NotificationRecipient `json:"recipients" validate:"required,min=1,max=1000,dive"`
	// The variables the type's texts read, the same for every recipient; each recipient's own name and address are .FullName and .Email.
	Variables map[string]interface{} `json:"variables"`
	// Where the notification came from, kept with it.
	Source *NotificationSource `json:"source"`
	// When what the notification is about ends (an event that is over): its inbox items go then rather than after 90 days. Must be in the future; left out, 90 days.
	ExpiresAt *time.Time `json:"expires_at,omitempty" example:"2026-11-01T18:00:00Z"`
	// Mail attachments (ADR 0082), only with exactly one recipient (else 400 attachment.single_recipient_only): at most 2, PDF or PNG, 2 MB decoded in all. Only the e-mail carries them; the inbox ignores them. Kept only until the mail is sent or fails for good. Not part of the Idempotency-Key's request digest: a retry with a file drawn again is the same notification.
	Attachments []MailAttachment `json:"attachments,omitempty"`
}

// NotificationRecipient is one person a notification goes to.
type NotificationRecipient struct {
	// The person's Keycloak subject. Left out only for somebody without an account, known by email alone: for an optional type of the bulk lane that goes by e-mail (else 400 notification.sub_required); they get the e-mail and nothing else (skipped unknown_person on the other channels). Their mail carries SkyNotify's own unsubscribe link.
	Sub uuid.UUID `json:"sub" validate:"required_without=Email" example:"31ef736f-72da-4a40-8791-d523199cf9f0"`
	// The address to e-mail, when the caller knows it; left out, SkyNotify reads the person's primary e-mail from Keycloak.
	Email string `json:"email" validate:"omitempty,email,max=254" example:"ayse@example.com"`
	// The name the mail greets; left out, the name in Keycloak.
	Name string `json:"name" validate:"max=200" example:"Ayşe Kaya"`
	// The channels the person's preferences allow for this notification, as core resolved them. Required for an optional type (a person with [] gets nothing); a required type ignores it for email and inbox. push goes only to a person whose list holds push, for a required type too.
	AllowedChannels *[]string `json:"allowed_channels" validate:"omitempty,dive,oneof=email inbox push sms" example:"email"`
	// The person's one-click unsubscribe link as core signed it (core's /v1/communication-preferences/unsubscribe?t=…), for an optional type of the bulk lane only: the e-mail renders it as .UnsubscribeUrl and, while SKYNOTIFY_LIST_UNSUBSCRIBE is on, carries it in List-Unsubscribe and List-Unsubscribe-Post from the duyuru mailbox. An https URL of visible ASCII, at most 960 characters, without < > , or ".
	UnsubscribeURL string `json:"unsubscribe_url,omitempty" validate:"omitempty,max=960" example:"https://api.yildizskylab.com/v1/communication-preferences/unsubscribe?t=AQEB"`
	// The account's verified addresses, for an optional type of the bulk lane: the person gets no e-mail (skipped unsubscribed) once one of them left the duyuru stream through SkyNotify's link, as before they had the account, unless turned_on_at is later.
	AccountAddresses []string `json:"account_addresses,omitempty" validate:"omitempty,max=10,dive,email,max=254" example:"ayse@example.com"`
	// When the person last turned the notification's category on themselves in the Account Center, as core keeps it: an address that left before then gets the e-mail again.
	TurnedOnAt *time.Time `json:"turned_on_at,omitempty" example:"2027-09-20T09:00:00Z"`
}

// NotificationSource is where a notification came from.
type NotificationSource struct {
	Kind string `json:"kind" validate:"required,max=64" example:"event"`
	Ref  string `json:"ref" validate:"max=200" example:"6f1c2d3e-0000-4000-8000-000000000000"`
}

// PutNotificationType is the Template seed's statement of a notification type.
type PutNotificationType struct {
	// The preference category the type belongs to; null when none.
	Category *string `json:"category" validate:"omitempty,max=64" example:"events"`
	// A required type does not look at preferences (a login code, a ticket, a certificate).
	Required bool `json:"required"`
	// The channels the type goes by: email, inbox, push. inbox goes whatever the person's preferences say; push needs inbox and says what the inbox item says.
	DefaultChannels []string `json:"default_channels" validate:"required,min=1,unique,dive,oneof=email inbox push" example:"email,inbox"`
	// The queue lane: system (never waits behind a bulk send) or bulk.
	Lane string `json:"lane" validate:"required,oneof=system bulk" example:"bulk"`
	// The type's inbox text: required when default_channels holds inbox, refused otherwise.
	Inbox *InboxVariant `json:"inbox,omitempty"`
	// One notification's variables as an example: the names an operator's inbox text may use, and what a preview is rendered with. Never a real person's values. Left out, the type has none.
	SampleVariables map[string]interface{} `json:"sample_variables,omitempty"`
}

// PatchNotificationType is an operator's change of a notification type.
type PatchNotificationType struct {
	// The type's revision the change was made from (GET /notification_types/{key}); another one now answers 409.
	Revision *int `json:"revision" validate:"required" example:"3"`
	// The channels the type goes by: email, inbox, push, at least one; left out, as they are. A required type keeps email; push needs inbox.
	DefaultChannels []string `json:"default_channels,omitempty" validate:"omitempty,min=1,unique,dive,oneof=email inbox push" example:"email,inbox"`
	// The type's inbox text; left out, as it is. It may be given while the channels do not hold inbox: it is kept and not used.
	Inbox *InboxVariant `json:"inbox,omitempty"`
	// What only the Template seed writes; named here so that sending one is refused rather than ignored.
	Category        json.RawMessage `json:"category" swaggerignore:"true"`
	Required        json.RawMessage `json:"required" swaggerignore:"true"`
	Lane            json.RawMessage `json:"lane" swaggerignore:"true"`
	SampleVariables json.RawMessage `json:"sample_variables" swaggerignore:"true"`
}

// RestoreNotificationType is an operator's restore of a notification type's
// earlier revision.
type RestoreNotificationType struct {
	// The type's revision now, as read (GET /notification_types/{key}); another one answers 409.
	Revision *int `json:"revision" validate:"required" example:"5"`
}

// PreviewInbox is an inbox text to render without sending it.
type PreviewInbox struct {
	// The text; left out, the type's own.
	Inbox *InboxVariant `json:"inbox,omitempty"`
	// The variables to render it with, at most 64 KB of JSON; left out, the type's sample_variables.
	Variables map[string]interface{} `json:"variables,omitempty"`
}

// InboxVariant is a notification type's text in the in-app inbox: Go
// text/template over the notification's variables (not the person's name or
// address), rendered once per notification. Plain text; clients never read
// it as HTML.
type InboxVariant struct {
	// The item's title; must not render empty, at most 200 characters rendered.
	Title string `json:"title" validate:"required,max=1000"`
	// A line or two under it; at most 1000 characters rendered.
	Summary string `json:"summary" validate:"max=4000"`
	// What the item opens: an in-app path (/events/..., /news/...; one / first) or an https address on yildizskylab.com or a subdomain, its host written out (a variable may fill the path, never the host). Empty: no link.
	Link string `json:"link" validate:"max=2048"`
}
