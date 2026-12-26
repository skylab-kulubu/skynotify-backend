package requests

import "slices"

// SendChannels is where a send goes: mail, the in-app inbox of the people of
// its audience, or both (docs/inbox.md, "Elle gönderim").
type SendChannels struct {
	// email, inbox, or both; left out, email. inbox writes one item to the in-app inbox (Bildirimlerim, sky-app) of each person of the audience whose account is known, by the mail's own rules about the person (a category turned off, an unsubscribe, an inactive account, a Forms respondent's missing announcement consent), and to who has no usable address too. ["inbox"] alone queues no mail. Only while SkyNotify's inbox channel is on (MANUAL_INBOX_CHANNEL; GET /mail_tasks/tracking-mode inbox_available); off, asking for it is 400 send.inbox_not_enabled.
	Channels []string `json:"channels" enums:"email,inbox"`
	// What the items say; only with inbox among the channels.
	Inbox *InboxText `json:"inbox" extensions:"x-nullable"`
}

// AsksInbox says the send names the inbox at all.
func (s SendChannels) AsksInbox() bool {
	return s.Inbox != nil || slices.Contains(s.Channels, "inbox")
}

// InboxText is the text of a send's inbox items, the same to everyone.
type InboxText struct {
	// Plain text, at most 200 characters, no variables; no e-mail address, mobile number or web address off yildizskylab.com. Required, but on a News send, which takes the record's title.
	Title string `json:"title"`
	// Plain text, at most 1000 characters, by the title's rules; empty: none, on a News send the record's summary.
	Summary string `json:"summary"`
	// What the item opens: an in-app path (/events/…) or an https address on yildizskylab.com or a subdomain; empty: none, on a News send the mail's "Devamını oku".
	Link string `json:"link"`
}

// ChannelsEdit is an approver's edit of where a request goes and what its
// inbox items say. A part left out stays as the request has it.
type ChannelsEdit struct {
	// Where the send goes, whole: email, inbox, or both, by the rules of a submission. Left out, the request's own. Adding inbox takes inbox too, unless the request has a text already; taking inbox out drops its text. Adding email to a request for the inbox alone takes a value for every Required variable.
	Channels []string `json:"channels" enums:"email,inbox"`
	// What the inbox items say, whole: it takes the place of the request's text. Only with inbox among the channels.
	Inbox *InboxText `json:"inbox" extensions:"x-nullable"`
}

// Asked says the edit names a channel or a text at all.
func (e ChannelsEdit) Asked() bool { return e.Channels != nil || e.Inbox != nil }

// InboxUnsupported is a send that has no inbox channel. Its fields are read
// only to refuse them: a caller who asked for the inbox must not have the
// mail go out alone. Left out of the JSON when they are not set: the
// Idempotency-Key's digest of a mail is what it was before.
type InboxUnsupported struct {
	// Only ["email"], which is what leaving it out means: a send here has no inbox channel, and asking for it is refused with 400.
	Channels []string `json:"channels,omitempty"`
	// Not supported here: refused with 400.
	Inbox *InboxText `json:"inbox,omitempty" extensions:"x-nullable"`
}

// AsksInbox says the send names the inbox at all.
func (s InboxUnsupported) AsksInbox() bool { return SendChannels(s).AsksInbox() }
