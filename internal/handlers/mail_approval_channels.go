package handlers

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// The channels of a request for approval (docs/inbox.md, "Mail onayından
// geçen gönderim"): a request to a Keycloak group, to Teams or to a Forms
// source may go to the people's in-app inbox, beside its mail or instead of it, by the rules of a
// direct send. The approver sees where it goes and may change that and the
// inbox text; the approval writes the items with the sends, in its one
// transaction, so approving again writes none.

// approvalEdit is what an approver changes of a request; a part not given
// stays as the request has it.
type approvalEdit struct {
	variables map[string]interface{}
	channels  requests.ChannelsEdit
	// When it goes out: at, or at once with now; neither leaves its time.
	at  *time.Time
	now bool
}

func (e approvalEdit) asked() bool { return e.variables != nil || e.channels.Asked() }

// time is the time the edit asks for, nil for at once; asks says it names one.
func (e approvalEdit) time() (at *time.Time, asks bool) { return e.at, e.at != nil || e.now }

// submittedInbox is the inbox channel of a send as a submission names it; nil
// for none. Only a group's members, Teams' and a Forms source's respondents
// have accounts to write to (checkSend refuses an internal list).
func (h *mailApprovalHandlerImpl) submittedInbox(send approvalSend, asked requests.SendChannels) (*mailer.InboxSend, error) {
	inbox, err := operatorInbox(h.manualInbox, asked, send.purpose)
	if err != nil {
		return nil, err
	}
	if inbox != nil && send.mailListID == nil && send.formSourceID == nil {
		return nil, errInboxNeedsAccounts
	}
	return inbox, nil
}

func (s approvalSend) inboxOnly() bool { return s.inbox != nil && s.inbox.Only }

// approvalToAccounts says a request goes to people who may have accounts: a
// Keycloak group's members, Teams' or a Forms source's respondents.
func approvalToAccounts(view database.GetMailApprovalRow) bool {
	return view.MailApproval.FormSourceID != nil || view.MailApproval.MailListID != nil && !view.InternalMailList
}

// storedChannels is what mail_approvals keeps of a send's channels.
func storedChannels(inbox *mailer.InboxSend) (channels []string, text []byte, err error) {
	if inbox == nil {
		return []string{ChannelEmail}, nil, nil
	}
	channels = []string{ChannelEmail, ChannelInbox}
	if inbox.Only {
		channels = []string{ChannelInbox}
	}
	text, err = json.Marshal(inbox.Message)
	return channels, text, err
}

// approvalChannels is where a request goes. One to an audience without
// accounts goes out as mail whatever it holds: an older image's resubmit
// changes the audience and leaves the channels.
func approvalChannels(a database.MailApproval, toAccounts bool) []string {
	if !toAccounts {
		return []string{ChannelEmail}
	}
	return a.Channels
}

// inboxToSend is the inbox channel a request's send goes out with, asked an
// approver's edit of it; nil for none. A request that names the inbox is not
// sent without it: with the channel off, or its text gone, it is refused until
// an approver takes the inbox out or writes the text.
func (h *mailApprovalHandlerImpl) inboxToSend(a database.MailApproval, toAccounts bool, asked requests.ChannelsEdit) (*mailer.InboxSend, error) {
	if asked.Asked() {
		return h.editedInbox(a, toAccounts, asked)
	}
	inbox, ok, err := mailer.StoredInbox(mailer.InboxTypeOperator, approvalChannels(a, toAccounts), a.Inbox)
	switch {
	case err != nil:
		return nil, err
	case (!ok || inbox != nil) && !h.manualInbox:
		return nil, atSend(errInboxNotEnabled)
	case !ok:
		return nil, errInboxMessageInvalid.WithParams(map[string]interface{}{"part": "title", "reason": "empty"})
	}
	return inbox, nil
}

// editedInbox is a request's inbox channel with an approver's edit applied,
// checked as a submission's is.
func (h *mailApprovalHandlerImpl) editedInbox(a database.MailApproval, toAccounts bool, asked requests.ChannelsEdit) (*mailer.InboxSend, error) {
	edited := requests.SendChannels(asked)
	if edited.Channels == nil {
		edited.Channels = approvalChannels(a, toAccounts)
	}
	if edited.Inbox == nil && slices.Contains(edited.Channels, ChannelInbox) {
		edited.Inbox = inboxOf[requests.InboxText](a.Inbox)
	}
	if edited.AsksInbox() && !h.manualInbox {
		return nil, errInboxNotEnabled
	}
	// The channels are checked with the switch off too: an edit is never
	// half taken.
	inbox, err := operatorInbox(true, edited, storedPurpose(a))
	if err != nil {
		return nil, err
	}
	if inbox != nil && !toAccounts {
		return nil, errInboxNeedsAccounts
	}
	return inbox, nil
}

// channelChanges is what differs between two of a request's channels and
// inbox texts, as its history records it.
func channelChanges(channels []string, text []byte, nowChannels []string, nowText []byte) []MailApprovalChange {
	// Never nil: an event records its changes as an array.
	changes := []MailApprovalChange{}
	if !slices.Equal(channels, nowChannels) {
		before, _ := json.Marshal(channels)
		after, _ := json.Marshal(nowChannels)
		changes = append(changes, MailApprovalChange{Field: "channels", Before: before, After: after})
	}
	if len(text) == 0 && len(nowText) == 0 || bytesEqualJSON(text, nowText) {
		return changes
	}
	return append(changes, MailApprovalChange{Field: "inbox", Before: text, After: nowText})
}

func sameInboxChannel(a, b *mailer.InboxSend) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Only == b.Only)
}

// approvalInboxCounts sums what a request's sends wrote to inboxes; nil when
// none goes there.
func approvalInboxCounts(ctx context.Context, q *database.Queries, taskIDs []uuid.UUID) (*mailer.InboxCounts, error) {
	stored, err := q.ListMailTasksInboxCounts(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	var sum *mailer.InboxCounts
	for _, raw := range stored {
		counts := inboxOf[mailer.InboxCounts](raw)
		if counts == nil {
			continue
		}
		if sum == nil {
			sum = &mailer.InboxCounts{}
		}
		sum.Written += counts.Written
		sum.Skipped.NoAccount += counts.Skipped.NoAccount
		sum.Skipped.Preference += counts.Skipped.Preference
		sum.Skipped.NoConsent += counts.Skipped.NoConsent
		sum.Skipped.Disabled += counts.Skipped.Disabled
		sum.Skipped.AlreadyReceived += counts.Skipped.AlreadyReceived
	}
	return sum, nil
}

// reachOf is how many of a group's members a request reaches, whom it leaves
// out, and how many each of its channels reaches.
func reachOf(members []*gocloak.User, channels []string) (*int64, *GroupSkipped, ChannelCounts) {
	toInbox := slices.Contains(channels, ChannelInbox)
	reached, skipped := groupAudience(members, toInbox)
	total, mails, items := int64(len(reached)), int64(len(mailer.Addressed(reached))), int64(0)
	for _, r := range reached {
		if r.Sub != nil {
			items++
		}
	}
	var counts ChannelCounts
	if slices.Contains(channels, ChannelEmail) {
		counts.Email = &mails
	}
	if toInbox {
		counts.Inbox = &items
	}
	return &total, skipped, counts
}

// approvalInboxMessage is a request's inbox text as it reads.
func approvalInboxMessage(a database.MailApproval, toAccounts bool) *mailer.InboxMessage {
	if !slices.Contains(approvalChannels(a, toAccounts), ChannelInbox) {
		return nil
	}
	return inboxOf[mailer.InboxMessage](a.Inbox)
}

// channelsText is the two notifications' Channels.
func channelsText(channels []string) string {
	email, inbox := slices.Contains(channels, ChannelEmail), slices.Contains(channels, ChannelInbox)
	switch {
	case email && inbox:
		return "E-posta ve uygulama içi kutu"
	case inbox:
		return "Uygulama içi kutu"
	}
	return "E-posta"
}

// wroteInbox is how many items an approved request to the inbox alone wrote,
// for the notification; nil when it cannot be read.
func (h *mailApprovalHandlerImpl) wroteInbox(ctx context.Context, view database.GetMailApprovalRow) *int64 {
	counts, err := approvalInboxCounts(ctx, h.db.Queries, view.TaskIds)
	if err != nil {
		log.Warn().Ctx(ctx).Err(err).Str("approval_id", view.MailApproval.ID.String()).Msg("could not count the inbox items an approved request wrote")
		return nil
	}
	written := int64(inboxWritten(counts))
	return &written
}
