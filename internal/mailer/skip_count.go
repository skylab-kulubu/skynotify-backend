package mailer

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// How many recipients of a send would get no mail, and why, counted before
// it is sent (POST /mail_tasks/skip-count; Notify's new send, its last step).
// The rules are the send's own, not a copy of them:
//
//   - What queueing decides (a reserved domain, a suppressed address, the
//     duyuru stream's unsubscribe record, core's preference, a mail that
//     does not render): the send is queued through the very path a send
//     takes (Enqueue for an internal list, EnqueueWithRecipients for a
//     Keycloak group or people), in a transaction that is always rolled
//     back, and its failed rows are counted. Nothing is written, nothing is
//     logged as queued, no tracking is planned, the dispatcher is not woken.
//   - What the dispatcher decides (a contact consent, consent_gate.go): its
//     rule (consentNeedOf) on each row that would be queued, decided from
//     what core said at most consentCacheTTL ago, in a cache the counts
//     share apart from the dispatcher's.
//
// A row's class is the failure class it would be written with
// (docs/delivery-failures.md): suppressed, preference (no consent included),
// reserved, render. Core not answering about preferences or consents leaves
// those uncounted and says so (Unknown); it never fails the count.

// SkipCountParams is a send to count, as its audience would queue it.
type SkipCountParams struct {
	SentBy     string
	TemplateID uuid.UUID
	// MailListID is an internal list (List true) or a Keycloak group; nil for
	// people.
	MailListID *uuid.UUID
	// List: MailListID is an internal list, read from the database as
	// Enqueue reads it. Otherwise Recipients are the group's members or the
	// people.
	List          bool
	Recipients    []RecipientInfo
	BodyVariables []byte
	Purpose       SendPurpose
	// Inbox is the send's inbox channel; nil for none, and for a List.
	Inbox *InboxSend
}

// SkipCount is a send's recipients who would get no mail, counted by class.
type SkipCount struct {
	// Recipients is how many rows the send would have.
	Recipients int
	// NotSent is how many of them would get no mail.
	NotSent int
	// Classes holds the four classes queueing and the consent gate write
	// (suppressed, preference, reserved, render), 0 included.
	Classes map[string]int
	// NoConsent is the part of Classes[preference] held for want of a
	// contact consent.
	NoConsent int
	// Unknown names what core did not answer about and is not counted:
	// preference, consent.
	Unknown []string
	// Inbox is what the send would write to inboxes; nil without the channel.
	Inbox *InboxCounts
}

// errCounted rolls the count's transaction back once its rows are read.
var errCounted = errors.New("skip count: rolled back")

// countLimit bounds the rows a count reads back: more than any list holds.
const countLimit = 1_000_000

func (m *mailerImpl) CountSkips(ctx context.Context, p SkipCountParams) (SkipCount, error) {
	count := SkipCount{Classes: map[string]int{FailureSuppressed: 0, FailurePreference: 0, FailureReserved: 0, FailureRender: 0}}
	list := database.CreateMailTaskParams{
		SentBy: p.SentBy, TemplateID: &p.TemplateID, MailListID: p.MailListID, BodyVariables: p.BodyVariables,
		Purpose: p.Purpose.Purpose, Category: p.Purpose.Category, TransactionalStatement: p.Purpose.TransactionalStatement,
		CommercialContentAbsent: p.Purpose.CommercialContentAbsent, OwnEventStatement: p.Purpose.OwnEventStatement,
	}
	var verdicts *PreferenceVerdicts
	var err error
	if p.List {
		verdicts, err = m.listVerdicts(ctx, list)
	} else {
		verdicts, err = m.ResolvePreferences(ctx, p.Purpose, p.Recipients)
	}
	switch {
	case errors.Is(err, ErrPreferenceUnavailable):
		count.Unknown = append(count.Unknown, FailurePreference)
	case err != nil:
		return SkipCount{}, err
	}

	var rows []database.GetMailQueueItemsByTaskIdRow
	var template database.GetMailTaskTemplateKeyRow
	var failed error
	quiet := zerolog.Nop()
	err = m.db.InTx(ctx, func(tx *database.Queries) error {
		q := m.queueOf(tx, PriorityBulk, verdicts)
		q.logger = &quiet
		q.tracking = &Tracking{}
		var task uuid.UUID
		if p.List {
			task, _, failed = q.enqueue(ctx, list)
		} else {
			var result queueResult
			task, result, failed = q.enqueueWithRecipients(ctx, EnqueueWithRecipientsParams{
				SentBy: p.SentBy, TemplateID: p.TemplateID, MailListID: p.MailListID, BodyVariables: p.BodyVariables,
				Recipients: p.Recipients, Purpose: p.Purpose, Inbox: p.Inbox,
			})
			count.Inbox = result.inbox
		}
		if failed != nil || task == uuid.Nil {
			return errCounted
		}
		if template, failed = tx.GetMailTaskTemplateKey(ctx, task); failed != nil {
			return errCounted
		}
		rows, failed = tx.GetMailQueueItemsByTaskId(ctx, database.GetMailQueueItemsByTaskIdParams{TaskID: task, Limit: countLimit})
		return errCounted
	})
	if failed != nil {
		return SkipCount{}, failed
	}
	if !errors.Is(err, errCounted) {
		return SkipCount{}, err
	}

	// The dispatcher's consent rule, on the rows that would be queued.
	accounts := map[string]bool{}
	for _, r := range p.Recipients {
		if r.Sub != nil {
			accounts[consent.NormalizeAddress(r.Email)] = true
		}
	}
	facts := consentFacts{
		promotional: isPromotional(p.Purpose),
		key:         template.Key, system: template.System, toList: p.List, purpose: p.Purpose.Purpose,
		ownEvent: p.MailListID != nil && p.Purpose.OwnEventStatement != nil && *p.Purpose.OwnEventStatement,
		priority: PriorityBulk,
	}
	var promotional, announcements []gatedRow
	for _, row := range rows {
		count.Recipients++
		if row.Status.Valid && row.Status.MailQueueStatus == database.MailQueueStatusFailed {
			count.NotSent++
			reason := ""
			if row.Error != nil {
				reason = *row.Error
			}
			// The class the row was written with (failure_class), as the send's report reads it.
			class := row.FailureClass
			if class == "" {
				class = failureClassOf(reason)
			}
			count.Classes[class]++
			if reason == noPromotionalConsentError || reason == noAnnouncementConsentError {
				count.NoConsent++
			}
			continue
		}
		address := consent.NormalizeAddress(row.RecipientEmail)
		facts.hasAccount = accounts[address]
		gated := gatedRow{id: row.ID, address: address}
		switch m.consentNeedOf(facts) {
		case consentPromotional:
			promotional = append(promotional, gated)
		case consentAnnouncement:
			announcements = append(announcements, gated)
		}
	}
	if len(promotional) == 0 && len(announcements) == 0 {
		return count, nil
	}
	v, err := m.consentsNow(ctx, promotional, announcements)
	if err != nil {
		m.logger.Warn().Err(err).Msg("Skip count: core did not say who consented; consents not counted")
		count.Unknown = append(count.Unknown, "consent")
		return count, nil
	}
	if len(v.waiting) > 0 {
		count.Unknown = append(count.Unknown, "consent")
	}
	held := len(v.held)
	count.NotSent += held
	count.NoConsent += held
	count.Classes[FailurePreference] += held
	return count, nil
}

// consentsNow is what the contact consents decide about rows no dispatcher
// has taken, core asked at once for what is not known. The callers share one
// cache (countConsents): one within consentCacheTTL of another asks core
// nothing it already said. A row still waiting is not known: another caller's
// answers went stale in between.
func (m *mailerImpl) consentsNow(ctx context.Context, promotional, announcements []gatedRow) (verdict, error) {
	cache := m.countConsents
	v := cache.decide(promotional, announcements)
	if len(v.waiting) == 0 {
		return v, nil
	}
	if err := m.fetchNeeds(ctx, cache); err != nil {
		return verdict{}, err
	}
	return cache.decide(promotional, announcements), nil
}

// fetchNeeds asks core at once for what cache noted.
func (m *mailerImpl) fetchNeeds(ctx context.Context, cache *consentCache) error {
	cache.mu.Lock()
	needs := cache.needs
	cache.needs = consentNeeds{}
	cache.mu.Unlock()
	return m.fetchInto(ctx, cache, needs)
}
