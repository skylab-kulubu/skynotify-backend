package handlers

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// ManualInboxEnv lets a send made by hand (POST /mail_tasks to a Keycloak
// group, POST /news_sends) name the inbox among its channels: off (the
// default, also when unset) or on.
const ManualInboxEnv = "MANUAL_INBOX_CHANNEL"

// ManualInboxFromEnv reads MANUAL_INBOX_CHANNEL; anything but off or on stops
// startup.
func ManualInboxFromEnv(getenv func(string) string) (bool, error) {
	switch raw := strings.ToLower(strings.TrimSpace(getenv(ManualInboxEnv))); raw {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be off or on, not %q", ManualInboxEnv, raw)
	}
}

// WithManualInbox lets sends name the inbox channel (MANUAL_INBOX_CHANNEL).
func WithManualInbox(on bool) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.manualInbox = on }
}

// WithSendInboxMetrics counts the inbox items a send this handler queues in
// its own transaction wrote; the mailer counts the others.
func WithSendInboxMetrics(metrics *InboxMetrics) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.inboxMetrics = metrics }
}

var (
	errInboxNotEnabled = apperrors.New("send.inbox_not_enabled",
		"SkyNotify's inbox channel for sends made by hand is off (MANUAL_INBOX_CHANNEL): nothing was sent.", fiber.StatusBadRequest)
	errInboxNeedsAccounts = apperrors.New("send.inbox_needs_accounts",
		"The inbox needs the recipients' accounts: a Keycloak group, a Forms source or a News send. An internal list and people named by address hold addresses only.", fiber.StatusBadRequest)
	errInboxNotSupported = apperrors.New("send.inbox_not_supported",
		"This send has no inbox channel.", fiber.StatusBadRequest)
	errChannelsInvalid = apperrors.New("send.channels_invalid",
		"channels is email, inbox or both, each once.", fiber.StatusBadRequest)
	errInboxUnused = apperrors.New("send.inbox_unused",
		"inbox comes only with inbox among the channels.", fiber.StatusBadRequest)
	errInboxMessageInvalid = apperrors.New("send.inbox_invalid",
		"The inbox text cannot be used: params.part is title, summary or link; params.reason is empty, too_long, variable, contact, web_address, link_not_allowed or render.", fiber.StatusBadRequest)
	errInboxPromotional = apperrors.New("send.inbox_promotional",
		"A promotional send has no inbox channel: who consented to promotion is decided as each mail goes out.", fiber.StatusBadRequest)
)

// refuseInbox refuses a send that names the inbox where there is none.
func refuseInbox(on bool, asked requests.InboxUnsupported, refusal error) error {
	if !asked.AsksInbox() {
		return nil
	}
	if !on {
		return errInboxNotEnabled
	}
	return refusal
}

// asksInbox reads a send's channels: whether it goes to the inbox, and
// whether only there. While the channel is off a send that does not name the
// inbox is what it was before: its channels are not looked at.
func asksInbox(on bool, asked requests.SendChannels) (inbox, only bool, err error) {
	if !on {
		if asked.AsksInbox() {
			return false, false, errInboxNotEnabled
		}
		return false, false, nil
	}
	if asked.Channels == nil {
		if asked.Inbox != nil {
			return false, false, errInboxUnused
		}
		return false, false, nil
	}
	email := false
	for _, channel := range asked.Channels {
		switch {
		case channel == ChannelEmail && !email:
			email = true
		case channel == ChannelInbox && !inbox:
			inbox = true
		default:
			return false, false, errChannelsInvalid
		}
	}
	switch {
	case !email && !inbox:
		return false, false, errChannelsInvalid
	case !inbox && asked.Inbox != nil:
		return false, false, errInboxUnused
	}
	return inbox, inbox && !email, nil
}

// operatorInbox is the inbox channel of a send to a group or a Forms source;
// nil for none.
func operatorInbox(on bool, asked requests.SendChannels, purpose mailer.SendPurpose) (*mailer.InboxSend, error) {
	inbox, only, err := asksInbox(on, asked)
	if err != nil || !inbox {
		return nil, err
	}
	if purpose.CommercialContentAbsent != nil && !*purpose.CommercialContentAbsent {
		return nil, errInboxPromotional
	}
	message, err := inboxMessage(asked.Inbox, mailer.InboxMessage{})
	if err != nil {
		return nil, err
	}
	return &mailer.InboxSend{Type: mailer.InboxTypeOperator, Message: message, Only: only}, nil
}

// newsInbox is the inbox channel of a News send; nil for none. What the text
// leaves out is the record's.
func newsInbox(on bool, asked requests.SendChannels, record news.Record, readMore string) (*mailer.InboxSend, error) {
	inbox, only, err := asksInbox(on, asked)
	if err != nil || !inbox {
		return nil, err
	}
	message, err := inboxMessage(asked.Inbox, newsInboxDefaults(record, readMore))
	if err != nil {
		return nil, err
	}
	return &mailer.InboxSend{Type: mailer.InboxTypeNews, Message: message, Only: only}, nil
}

// newsInboxDefaults is what a News send's inbox items say when its sender
// writes nothing.
func newsInboxDefaults(record news.Record, readMore string) mailer.InboxMessage {
	defaults := mailer.InboxMessage{Title: firstRunes(record.Title, inboxTitleMax), Summary: firstRunes(record.Summary, inboxSummaryMax)}
	if link := news.ReadMoreURL(readMore, record); validLink(link) {
		defaults.Link = &link
	}
	return defaults
}

// inboxMessage is the text as it was asked, a part left empty taken from
// defaults.
func inboxMessage(asked *requests.InboxText, defaults mailer.InboxMessage) (mailer.InboxMessage, error) {
	message := defaults
	refused := func(part, reason string) error {
		return errInboxMessageInvalid.WithParams(map[string]interface{}{"part": part, "reason": reason})
	}
	if asked != nil {
		if title := strings.TrimSpace(asked.Title); title != "" {
			if reason := inboxTextProblem("title", title); reason != "" {
				return message, refused("title", reason)
			}
			message.Title = title
		}
		if summary := strings.TrimSpace(asked.Summary); summary != "" {
			if reason := inboxTextProblem("summary", summary); reason != "" {
				return message, refused("summary", reason)
			}
			message.Summary = summary
		}
		if link := strings.TrimSpace(asked.Link); link != "" {
			if !validLink(link) {
				return message, refused("link", "link_not_allowed")
			}
			message.Link = &link
		}
	}
	if message.Title == "" {
		return message, refused("title", "empty")
	}
	return message, nil
}

// What an operator's text to the inbox may not hold. The items go to many
// people's phones as they were typed: no one's address or number, and no
// address to click that is not the club's.
var (
	textEmail = regexp.MustCompile(`[^\s@<>(),;:]+@[^\s@<>(),;:]+\.\pL{2,}`)
	// A Turkish mobile number, with or without its country code.
	textMobile = regexp.MustCompile(`(?:^|\D)(?:(?:\+|00)?90|0)?[\s(-]*5\d{2}[\s)-]*\d{3}[\s-]*\d{2}[\s-]*\d{2}(?:\D|$)`)
	textWeb    = regexp.MustCompile(`(?i)(?:\b[a-z][a-z0-9+.-]*://|\bwww\.)[^\s<>"']*|\b(?:[a-z0-9-]+\.)+[a-z]{2,}/[^\s<>"']*`)
	textHost   = regexp.MustCompile(`(?i)^(?:(https)://)?([a-z0-9.-]+)(?:[/?#].*)?$`)
)

// inboxTextProblem is why a title or a summary an operator typed cannot be an
// item's; empty when it can.
func inboxTextProblem(part, text string) string {
	if reason := inboxFieldProblem(part, text); reason != "" {
		return reason
	}
	switch {
	case strings.Contains(text, "{{"):
		return "variable"
	case textEmail.MatchString(text), textMobile.MatchString(text):
		return "contact"
	}
	for _, address := range textWeb.FindAllString(text, -1) {
		host := textHost.FindStringSubmatch(strings.TrimRight(address, ".,;:!?)"))
		if host == nil || !clubHost(strings.ToLower(host[2])) {
			return "web_address"
		}
	}
	return ""
}

// inboxOf reads what a send keeps of its inbox channel (mail_tasks.inbox,
// inbox_counts); nil when it keeps nothing.
func inboxOf[T any](stored []byte) *T {
	if len(stored) == 0 {
		return nil
	}
	var value T
	if err := json.Unmarshal(stored, &value); err != nil {
		log.Error().Err(err).Msg("a send's inbox columns are not readable")
		return nil
	}
	return &value
}

func inboxWritten(counts *mailer.InboxCounts) int {
	if counts == nil {
		return 0
	}
	return counts.Written
}

func firstRunes(text string, most int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= most {
		return string(runes)
	}
	return strings.TrimSpace(string(runes[:most-1])) + "…"
}
