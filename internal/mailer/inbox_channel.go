package mailer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// The inbox channel of a send made by hand (docs/inbox.md, "Elle gönderim"):
// beside its mail, or instead of it, the send writes one item to the in-app
// inbox of each person of its audience whose account it knows. The items are
// written with the queue rows, in one transaction, and by the rules of the
// mail as far as they are about the person: who turned the category off, left
// the duyuru stream or has no active account gets no item either. What only
// keeps a mail back (no address, a suppressed or a reserved one) does not
// keep the item back. A retry of the send's failures queues mail again and
// writes no item.

// ChannelInbox is the inbox among a send's channels, beside ChannelEmail.
const ChannelInbox = "inbox"

// The type keys the items carry (inbox_items.notification_type).
const (
	InboxTypeNews     = "news.sent"
	InboxTypeOperator = "operator.send"
)

// InboxMessage is what a send's items say, the same to everyone: plain text,
// no variables.
type InboxMessage struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// An in-app path or an https address on the club's domain; null for none.
	Link *string `json:"link" extensions:"x-nullable"`
}

// InboxSend asks a send for inbox items.
type InboxSend struct {
	Type    string
	Message InboxMessage
	// Only: the send goes to the inbox and queues no mail.
	Only bool
	// Received are the people another send of the same News record wrote an
	// item to; they get no second one.
	Received map[uuid.UUID]bool
	// Accounts is whose the addresses of a send to a Forms source's
	// respondents are (ResolveInboxAccounts); nil for a send that knows its
	// people's accounts itself.
	Accounts *InboxAccounts
}

// personOf is whose item a row's is (uuid.Nil: no account is known), and why
// the row gets none, as far as the send's inbox channel knows.
func (s *InboxSend) personOf(row commonMailRow) (sub uuid.UUID, refused string) {
	switch {
	case s.Accounts != nil:
		account := s.Accounts.of(row.RecipientEmail)
		return account.sub, account.refused
	case row.RecipientSub != nil:
		return *row.RecipientSub, ""
	}
	return uuid.Nil, ""
}

func (s *InboxSend) only() bool { return s != nil && s.Only }

func (s *InboxSend) channels() []string {
	if s.only() {
		return []string{ChannelInbox}
	}
	return []string{ChannelEmail, ChannelInbox}
}

// StoredInbox reads what mail_tasks keeps of a send's inbox channel: nil when
// it has none. ok is false when it had one whose text is gone.
func StoredInbox(kind string, channels []string, message []byte) (send *InboxSend, ok bool, err error) {
	if !slices.Contains(channels, ChannelInbox) {
		return nil, true, nil
	}
	if len(message) == 0 {
		return nil, false, nil
	}
	send = &InboxSend{Type: kind, Only: !slices.Contains(channels, ChannelEmail)}
	if err := json.Unmarshal(message, &send.Message); err != nil {
		return nil, false, fmt.Errorf("read the send's inbox text: %w", err)
	}
	return send, true, nil
}

// InboxCounts are a send's inbox items (mail_tasks.inbox_counts).
type InboxCounts struct {
	Written int          `json:"written"`
	Skipped InboxSkipped `json:"skipped"`
}

// InboxSkipped counts who of the audience got no item, by why.
type InboxSkipped struct {
	// No account is known for the recipient.
	NoAccount int `json:"no_account"`
	// The person turned the category off or left the duyuru stream.
	Preference int `json:"preference"`
	// A duyuru to a Forms source: the respondent's announcement consent is missing, and nothing exempts them from it.
	NoConsent int `json:"no_consent"`
	// The account is disabled or being erased.
	Disabled int `json:"disabled"`
	// Another send of the same News record wrote them its item.
	AlreadyReceived int `json:"already_received"`
}

// ErrInboxNobody refuses a send to the inbox alone that would write no item.
var ErrInboxNobody = apperrors.New("send.inbox_no_recipients",
	"Nobody in the audience would get an inbox item: params.counts says why. Nothing was sent.", http.StatusUnprocessableEntity)

// WithInboxWritten has written called with how many inbox items a send wrote,
// after its transaction committed. A send queued in a caller's transaction
// (Queue) is its caller's to count.
func WithInboxWritten(written func(n int)) Option {
	return func(m *mailerImpl) { m.inboxWritten = written }
}

func (m *mailerImpl) wroteInbox(counts *InboxCounts) {
	if m.inboxWritten != nil && counts != nil && counts.Written > 0 {
		m.inboxWritten(counts.Written)
	}
}

// openInbox writes on the send that it goes to the inbox, and what it says.
func (q *queue) openInbox(ctx context.Context, taskID uuid.UUID, inbox *InboxSend) error {
	if inbox == nil {
		return nil
	}
	message, err := json.Marshal(inbox.Message)
	if err != nil {
		return err
	}
	return q.q.SetMailTaskInbox(ctx, database.SetMailTaskInboxParams{ID: taskID, Channels: inbox.channels(), Inbox: message})
}

// writeInbox writes the send's items to rows' people, and the numbers on the
// send. rows are its whole audience, those without an address too.
func (q *queue) writeInbox(ctx context.Context, taskID uuid.UUID, inbox *InboxSend, rows []commonMailRow) (*InboxCounts, error) {
	var counts InboxCounts
	var people []uuid.UUID
	if len(rows) > 0 {
		unsubscribed, err := q.unsubscribesOf(ctx, rows)
		if err != nil {
			return nil, err
		}
		gated, err := q.gated(ctx, rows)
		if err != nil {
			return nil, err
		}
		// Whoever answered a form with two addresses gets the item when the
		// mail may go to one of them, and none when they left or turned the
		// category off: that is the person's no, as it is for the mail.
		type decision struct {
			refused   string
			personsNo bool
		}
		outcome := make(map[uuid.UUID]decision, len(rows))
		var order []uuid.UUID
		for _, row := range rows {
			sub, refused := inbox.personOf(row)
			if sub == uuid.Nil {
				counts.Skipped.NoAccount++
				continue
			}
			if refused == "" && gated {
				refused = q.preferenceOf(row.RecipientSub, row.RecipientEmail).skip
			}
			personsNo := refused != "" && refused != noAnnouncementConsentError
			// Of a form's respondents Accounts says who left (settlePersons):
			// a closed address of someone it lets through only gets no mail
			// itself, as without the bulk preference check, which alone knows
			// they turned the category on since.
			if refused == "" && row.unsubscribed(unsubscribed) {
				refused, personsNo = unsubscribedError, inbox.Accounts == nil
			}
			before, seen := outcome[sub]
			if !seen {
				order = append(order, sub)
			}
			if !seen || !before.personsNo && (personsNo || refused == "") {
				outcome[sub] = decision{refused, personsNo}
			}
		}
		for _, sub := range order {
			switch refused := outcome[sub].refused; {
			case refused == preferenceErrorPrefix+consent.ReasonInactive:
				counts.Skipped.Disabled++
			case refused == noAnnouncementConsentError:
				counts.Skipped.NoConsent++
			case refused != "":
				counts.Skipped.Preference++
			case inbox.Received[sub]:
				counts.Skipped.AlreadyReceived++
			default:
				people = append(people, sub)
			}
		}
	}
	if len(people) > 0 {
		written, err := q.q.InsertSendInboxItems(ctx, database.InsertSendInboxItemsParams{
			TaskID: taskID, NotificationType: inbox.Type,
			Title: inbox.Message.Title, Summary: inbox.Message.Summary, Link: inbox.Message.Link, UserIds: people,
		})
		if err != nil {
			return nil, err
		}
		counts.Written = int(written)
		// The accounts being erased.
		counts.Skipped.Disabled += len(people) - int(written)
	}
	stored, err := json.Marshal(counts)
	if err != nil {
		return nil, err
	}
	if err := q.q.SetMailTaskInboxCounts(ctx, database.SetMailTaskInboxCountsParams{ID: taskID, InboxCounts: stored}); err != nil {
		return nil, err
	}
	q.logger.Info().Str("event", "send_inbox_written").Str("task_id", taskID.String()).Int("written", counts.Written).
		Int("no_account", counts.Skipped.NoAccount).Int("preference", counts.Skipped.Preference).Int("no_consent", counts.Skipped.NoConsent).
		Int("disabled", counts.Skipped.Disabled).Int("already_received", counts.Skipped.AlreadyReceived).
		Msg("A send's inbox items are written")
	return &counts, nil
}

// inboxNobody refuses a send to the inbox alone that wrote no item: its
// transaction is rolled back.
func inboxNobody(inbox *InboxSend, result queueResult) error {
	if !inbox.only() || (result.inbox != nil && result.inbox.Written > 0) {
		return nil
	}
	return ErrInboxNobody.WithParams(map[string]interface{}{"counts": result.inbox})
}

// Addressed are the recipients a mail can go to. A send to the inbox names
// people without an address too.
func Addressed(recipients []RecipientInfo) []RecipientInfo {
	return slices.DeleteFunc(slices.Clone(recipients), func(r RecipientInfo) bool { return r.InboxOnly || r.Email == "" })
}
