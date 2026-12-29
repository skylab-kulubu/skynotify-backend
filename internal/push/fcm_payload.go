package push

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const maxFCMRequestBytes = 4096

var (
	errFCMInput    = errors.New("invalid or unsupported push input")
	errFCMExpired  = errors.New("push delivery expired")
	errFCMTooLarge = errors.New("push request exceeds 4096 bytes")
)

// The delivery already has the inbox text (body shortened to 240 characters)
// and optional link. Whitespace around the title and body is never sent. EventID and the current unseen count are separate iOS
// inputs. A missing count must not be mistaken for a zero badge.
type fcmInput struct {
	Platform, TokenKind, Target   string
	NotificationID, InboxID, Type string
	Title, Body, Link             string
	ExpiresAt                     time.Time
	EventID                       string
	Unseen                        *int
}

// Organizer messages show the queued inbox title and preview on the lock
// screen. Never log the input or request.
func fcmPayload(mode Mode, in fcmInput, now time.Time) ([]byte, error) {
	// Match the queue writer, which trims the same Unicode whitespace. Rows
	// written by older versions may still have it.
	in.Title, in.Body = strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	if body := FixedBody(in.Type); body != "" {
		in.Body = body
	}
	if numbered(in.Type) {
		in.Link = ownNotifications
	}
	channel := eventChannel(in.Type)
	threadID := in.EventID
	isMessage := in.Type == "event.message"
	if isMessage {
		// Older deliveries can contain the full message and an event link.
		// Only the recipient's inbox item may be used to open the message.
		if !validMessageID(in.InboxID) || !validMessageID(in.NotificationID) || utf8.RuneCountInString(in.Title) > 200 {
			return nil, errFCMInput
		}
		in.Link = ""
		threadID = channel
	}
	if !mode.Writes() || channel == "" || in.Target == "" || now.IsZero() || in.ExpiresAt.IsZero() ||
		strings.TrimSpace(in.NotificationID) == "" || strings.TrimSpace(in.InboxID) == "" ||
		strings.TrimSpace(in.Title) == "" {
		return nil, errFCMInput
	}
	// Use the delivery deadline on every attempt. Never renew its lifetime.
	left := min(in.ExpiresAt.Sub(now), 72*time.Hour)
	if left <= 0 {
		return nil, errFCMExpired
	}
	for _, r := range in.Target {
		if r < '!' || r > '~' {
			return nil, errFCMInput
		}
	}
	// encoding/json would silently replace invalid UTF-8.
	for _, s := range []string{in.NotificationID, in.InboxID, in.Title, in.Body, in.Link} {
		if !utf8.ValidString(s) {
			return nil, errFCMInput
		}
	}

	data := map[string]string{"type": in.Type, "inbox_id": in.InboxID}
	if in.Link != "" {
		data["link"] = in.Link
	}
	text := map[string]string{"title": in.Title}
	if isMessage && utf8.RuneCountInString(in.Body) > 240 {
		// Match InsertPushDeliveries even if given the full inbox summary.
		in.Body = strings.TrimRightFunc(string([]rune(in.Body)[:239]), unicode.IsSpace) + "…"
	}
	if !isMessage || in.Body != "" {
		text["body"] = in.Body
	}
	message := map[string]any{"notification": text, "data": data}
	switch in.TokenKind {
	case "fid":
		message["fid"] = in.Target
	case "fcm_token":
		message["token"] = in.Target
	default:
		return nil, errFCMInput
	}

	switch in.Platform {
	case "android":
		message["android"] = map[string]any{
			"ttl":          strconv.FormatInt(int64(left/time.Second), 10) + "s",
			"notification": map[string]string{"channel_id": channel, "tag": in.NotificationID},
		}
	case "ios":
		if !utf8.ValidString(threadID) || strings.TrimSpace(threadID) == "" || in.Unseen == nil || *in.Unseen < 0 {
			return nil, errFCMInput
		}
		// Less than one second left means immediate delivery only on both platforms.
		expiration := "0"
		if left >= time.Second {
			expiration = strconv.FormatInt(now.Add(left).Unix(), 10)
		}
		// APNs payload can override the common notification. Use the same alert.
		message["apns"] = map[string]any{
			"headers": map[string]string{"apns-collapse-id": in.NotificationID, "apns-expiration": expiration},
			"payload": map[string]any{"aps": map[string]any{
				"alert": text, "thread-id": threadID, "badge": *in.Unseen,
			}},
		}
	default:
		return nil, errFCMInput
	}

	request := map[string]any{"message": message}
	if mode == Validate {
		request["validate_only"] = true
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, errFCMInput
	}
	// Count the whole encoded request, including JSON escapes and the target.
	if len(body) <= maxFCMRequestBytes {
		return body, nil
	}
	if !isMessage || in.Body == "" {
		return nil, errFCMTooLarge
	}
	return fitEventPreview(request, text)
}

// The APNs alert and notification share text. Search by code point, measuring
// the whole request each time to account for JSON escaping and both copies.
func fitEventPreview(request map[string]any, text map[string]string) ([]byte, error) {
	runes := []rune(text["body"])
	delete(text, "body")
	best, err := json.Marshal(request)
	if err != nil {
		return nil, errFCMInput
	}
	if len(best) > maxFCMRequestBytes {
		return nil, errFCMTooLarge
	}
	for lo, hi := 1, len(runes)-1; lo <= hi; {
		mid := (lo + hi) / 2
		prefix := strings.TrimRightFunc(string(runes[:mid]), unicode.IsSpace)
		if prefix == "" {
			lo = mid + 1
			continue
		}
		text["body"] = prefix + "…"
		candidate, err := json.Marshal(request)
		if err != nil {
			return nil, errFCMInput
		}
		if len(candidate) > maxFCMRequestBytes {
			hi = mid - 1
		} else {
			best = candidate
			lo = mid + 1
		}
	}
	return best, nil
}

// Accept only the canonical UUID form written by PostgreSQL.
func validMessageID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

// Sends says whether push can carry the type: the phone app has a notification
// channel, and core a preference, for these alone. For the account's and the
// tasks' types core allows push only while its phone preferences are on.
func Sends(typ string) bool { return eventChannel(typ) != "" }

func eventChannel(typ string) string {
	switch typ {
	case "event.ticket-created", "event.ticket-cancelled", "event.waitlist-promoted",
		"event.updated", "event.changed", "core.event-cancelled", "core.event-reinstated",
		"event.door-staff-added", "core.event-co-organizer-added", "core.event-co-organizer-removed",
		"core.certificate", "core.award-certificate", "core.certificate-revoked",
		"competition.entry-added", "competition.entry-removed":
		return "event_updates"
	case "event.reminder", "core.feedback-request", "core.feedback-reminder":
		return "event_reminders"
	case "event.message":
		return "event_messages"
	case "club.team-membership", "club.role-membership", "club.group-membership", "club.app-role", "club.management-term":
		return "account_membership"
	case "account.security-alert":
		return "account_security"
	case "team.task.assigned", "team.task.returned", "team.task.reviewed", "team.task.due-soon", "team.task.changed":
		return teamTasks
	}
	return ""
}

// teamTasks is the phone's channel of a team's tasks.
const teamTasks = "team_tasks"

// ownNotifications is the person's own notifications in Account center, behind
// their login: the item there still opens the certificate itself.
const ownNotifications = "https://my.yildizskylab.com/notifications"

// numbered reports whether the inbox item's link carries a certificate's
// verification number, which does not go through Google and Apple.
func numbered(typ string) bool {
	switch typ {
	case "core.certificate", "core.award-certificate", "core.certificate-revoked":
		return true
	}
	return false
}

// FixedBody is what the phone shows under the title instead of the inbox
// item's summary, for the types whose summary is text somebody typed (a
// task's title); empty for every other type.
func FixedBody(typ string) string {
	if eventChannel(typ) == teamTasks {
		return "Ekibinde bir görev güncellendi."
	}
	return ""
}
