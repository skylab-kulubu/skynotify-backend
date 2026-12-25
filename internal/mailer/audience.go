package mailer

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// Queueing a send is two steps. Opening it (openToList, openSingle,
// openToRecipients) writes the send: who sends which template with which
// variables, to whom, and how it is tracked. Resolving its audience
// (queueAudience) decides for each recipient, as things are then, whether the
// mail goes to them, and writes a queue row each: account erasure,
// suppressions, unsubscribes, preferences and tracking are all read here and
// not when the send is opened. A send that goes out now takes both in one
// transaction (enqueue, enqueueSingle, enqueueWithRecipients).

// openedSend is a send whose row is written and whose recipients are not:
// what resolving its audience needs to know of it.
type openedSend struct {
	taskID    uuid.UUID
	variables []byte
	// The template's content as the send renders it.
	subject, html, plainText string
	// purpose is mail_tasks.purpose: which stream's unsubscribe record
	// applies (unsubscribe.go).
	purpose *string
	// sourceRef is a News send's news:<slug> (EnqueueWithRecipientsParams).
	sourceRef *string
	selfTest  bool
	// eraseAfterSend: the send keeps no record of its recipient (core's
	// account deletion notices), so it goes to an erased person too.
	eraseAfterSend bool
	kind           trackingKind
	// accountsByAddress: a recipient known only by address gets the account
	// Keycloak found for it (TrackingPreferences), if any, as the row's
	// recipient_sub.
	accountsByAddress bool
	// strict: a mail that does not render is the send failing, and its
	// caller is told: a single mail has one recipient, and its caller (a
	// login code, a Forms confirmation) is waiting for it. Otherwise it is
	// that recipient's failed row, and the others are queued.
	strict bool
	// inbox is the send's inbox channel (inbox_channel.go); nil for none.
	inbox *InboxSend
}

// openToList opens a send to an internal list. pgx.ErrNoRows, with nothing
// written, when the template or the list is archived or not there.
func (q *queue) openToList(ctx context.Context, arg database.CreateMailTaskParams) (openedSend, error) {
	kind := q.tracking.trackingOf(arg.TrackingRequested, false)
	arg.TrackingRequested = kind != trackNone
	task, err := q.q.CreateMailTask(ctx, arg)
	if err != nil {
		return openedSend{}, err
	}
	return openedSend{
		taskID:    task.TaskID,
		variables: task.BodyVariables,
		subject:   task.TemplateSubject,
		html:      task.HtmlContent,
		plainText: task.PlainTextContent,
		purpose:   arg.Purpose,
		kind:      kind,
	}, nil
}

// listAudience is everyone on the internal list now.
func (q *queue) listAudience(ctx context.Context, listID uuid.UUID) ([]RecipientInfo, error) {
	rows, err := q.q.ListMailingListAudience(ctx, listID)
	if err != nil {
		return nil, err
	}
	audience := make([]RecipientInfo, len(rows))
	for i, row := range rows {
		audience[i] = RecipientInfo{FullName: row.FullName, Email: row.Email}
	}
	return audience, nil
}

// openSingle opens a mail to one person; system says it is a service's
// (enqueueSingle).
func (q *queue) openSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, system bool) (openedSend, error) {
	kind := q.tracking.trackingOf(arg.TrackingRequested, system)
	arg.TrackingRequested = kind != trackNone
	task, err := q.q.CreateSingleMailTask(ctx, arg)
	if err != nil {
		return openedSend{}, err
	}
	return openedSend{
		taskID:            task.TaskID,
		variables:         task.BodyVariables,
		subject:           task.TemplateSubject,
		html:              task.HtmlContent,
		plainText:         task.PlainTextContent,
		purpose:           arg.Purpose,
		eraseAfterSend:    arg.EraseAfterSend,
		kind:              kind,
		accountsByAddress: kind != trackNone,
		strict:            true,
	}, nil
}

// openToRecipients opens a send to people its caller already named: a
// Keycloak group's members, a Forms source's respondents, a News audience.
func (q *queue) openToRecipients(ctx context.Context, params EnqueueWithRecipientsParams) (openedSend, error) {
	// Without mail there is nothing to track.
	kind := q.tracking.trackingOf(params.Tracking && !params.Inbox.only(), params.System)
	task, err := q.q.InsertMailTask(ctx, database.InsertMailTaskParams{
		SentBy:                  params.SentBy,
		TemplateID:              &params.TemplateID,
		MailListID:              params.MailListID,
		FormSourceID:            params.FormSourceID,
		BodyVariables:           params.BodyVariables,
		TrackingRequested:       kind != trackNone,
		Purpose:                 params.Purpose.Purpose,
		Category:                params.Purpose.Category,
		TransactionalStatement:  params.Purpose.TransactionalStatement,
		CommercialContentAbsent: params.Purpose.CommercialContentAbsent,
		OwnEventStatement:       params.Purpose.OwnEventStatement,
		SelfTest:                params.SelfTest,
		TestSend:                params.SelfTest,
	})
	if err != nil {
		return openedSend{}, err
	}
	if err := q.openInbox(ctx, task.ID, params.Inbox); err != nil {
		return openedSend{}, err
	}
	template, err := q.q.GetTemplateById(ctx, *task.TemplateID)
	if err != nil {
		return openedSend{}, err
	}
	return openedSend{
		taskID:    task.ID,
		variables: params.BodyVariables,
		subject:   template.Subject,
		html:      template.HtmlContent,
		plainText: template.PlainTextContent,
		purpose:   params.Purpose.Purpose,
		sourceRef: params.SourceRef,
		selfTest:  params.SelfTest,
		kind:      kind,
		// A person's send to people known by address (a Forms source's
		// respondents) with SKYNOTIFY_TRACKING_OPERATOR on: the account
		// Keycloak found for the address, if any, is the row's, as for one
		// person (openSingle).
		accountsByAddress: kind == trackOperator,
		inbox:             params.Inbox,
	}, nil
}

// queueAudience writes a queue row for each of audience (renderAndQueue), as
// Keycloak and core answered about them before the transaction: preferences
// for tracking, the queue's verdicts for the bulk preference check. A send with
// an inbox channel writes its items first, and one to the inbox alone queues
// no row.
func (q *queue) queueAudience(ctx context.Context, send openedSend, audience []RecipientInfo, preferences *TrackingPreferences) (queueResult, error) {
	rows := make([]commonMailRow, len(audience))
	for i, r := range audience {
		sub := r.Sub
		if sub == nil && send.accountsByAddress {
			sub, _ = preferences.accountOf(r.Email)
		}
		rows[i] = commonMailRow{
			TaskID:                send.taskID,
			BodyVariables:         send.variables,
			TemplateSubject:       send.subject,
			HtmlContent:           send.html,
			PlainTextContent:      send.plainText,
			RecipientFullName:     r.FullName,
			RecipientEmail:        r.Email,
			RecipientSub:          sub,
			UnsubscribeURL:        r.UnsubscribeURL,
			RecipientVariables:    r.Variables,
			SourceRef:             send.sourceRef,
			UnsubscribeInBodyOnly: r.UnsubscribeInBodyOnly,
			Purpose:               send.purpose,
			SelfTest:              send.selfTest,
			EraseAfterSend:        send.eraseAfterSend,
			InboxOnly:             r.InboxOnly || r.Email == "",
			TurnedOnAt:            q.turnedOnAt(sub, r),
		}
	}
	if send.inbox == nil {
		return q.renderAndQueue(ctx, rows, send.strict, send.kind, preferences)
	}
	inbox, err := q.writeInbox(ctx, send.taskID, send.inbox, rows)
	if err != nil || send.inbox.Only {
		return queueResult{inbox: inbox}, err
	}
	rows = slices.DeleteFunc(rows, func(row commonMailRow) bool { return row.InboxOnly })
	result, err := q.renderAndQueue(ctx, rows, send.strict, send.kind, preferences)
	result.inbox = inbox
	return result, err
}
