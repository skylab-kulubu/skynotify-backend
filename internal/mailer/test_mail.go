package mailer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
)

// A test mail (POST /mail_tasks/test; docs/test-postasi.md): the mail one
// recipient of a send not made yet would get, sent to a few addresses its
// sender picks to look at it in a real mailbox.
//
//   - It is the send's mail: the template version, the variables and the
//     sample recipient's name and address, in the purpose's stream, with
//     [TEST] before its subject. It is rendered once, before anything is
//     written: a mail that does not render is refused.
//   - It is no send: no list, count, file or report has it
//     (mail_tasks.test_send), it is never tracked, and its row is erased when
//     its outcome is written (mail_tasks.erase_after_send).
//   - It asks less of an address and holds more. A test is nobody's own
//     transaction, so an address a bounce suppressed or that left the duyuru
//     stream gets none, whatever the template or the purpose; a duyuru test
//     goes, as its send would, once the person turned the category on
//     themselves since. Core's
//     preference and, for a promotional mail, its consent hold it as they hold
//     the send's. An address without an account needs no announcement consent:
//     the sender picked it by hand. The dispatcher looks at all of it again
//     but the suppression list.
//   - Its way out is the sample link, which changes nothing, in the body
//     alone. The recipient's own link is never in it: whoever the test is
//     shown to could turn a real person's mail off with it. So no mail client
//     offers "unsubscribe" either.
//   - A person's tests in an hour are bounded (AllowTestMail), a News
//     record's among them, and each leaves a record without an address
//     (mail_test_sends).

// TestMailsPerHour is how many test mails a person may send in an hour.
const TestMailsPerHour = 20

// testSubjectPrefix opens a test mail's subject.
const testSubjectPrefix = "[TEST] "

// What a test mail was of (mail_test_sends.kind).
const (
	TestKindSend = "send"
	TestKindNews = "news"
)

// Why a test mail did not go to one of its addresses.
const (
	TestSkipDuplicate    = "duplicate"
	TestSkipReserved     = "reserved_domain"
	TestSkipSuppressed   = "suppressed"
	TestSkipUnsubscribed = "unsubscribed"
	TestSkipOptedOut     = consent.ReasonOptedOut
	TestSkipInactive     = consent.ReasonInactive
	TestSkipAmbiguous    = consent.ReasonAmbiguous
	TestSkipNoConsent    = "no_consent"
)

var (
	// ErrTestMailRate refuses a test mail past the hour's limit; Retry-After
	// is when the oldest of the hour's is an hour old.
	ErrTestMailRate = apperrors.New("mail_test.rate_limited",
		"At most 20 test mails an hour per person, those of News records included: try again after Retry-After. params.limit is the limit.",
		http.StatusTooManyRequests).WithParams(map[string]interface{}{"limit": TestMailsPerHour})
	// ErrTestMailVersion refuses a version the template does not have.
	ErrTestMailVersion = apperrors.New("mail_test.version_unavailable",
		"The template has no such version, or it was discarded.", http.StatusNotFound)
	// ErrTestMailContent refuses a test mail that does not render.
	ErrTestMailContent = apperrors.New("mail_test.content_invalid",
		"The template does not render with these variables. params.error is the renderer's message.", http.StatusUnprocessableEntity)
)

// TestMail is a test mail to send.
type TestMail struct {
	SentBy     string
	SentByName *string
	TemplateID uuid.UUID
	// TemplateVersionID is the template's version to send; nil, the one
	// published now.
	TemplateVersionID *uuid.UUID
	BodyVariables     []byte
	// Sample is the recipient the mail is rendered for, with the sample
	// unsubscribe link as its UnsubscribeURL.
	Sample RecipientInfo
	// Recipients are the addresses the test goes to.
	Recipients []string
	Purpose    SendPurpose
}

// TestMailResult is what became of a test mail.
type TestMailResult struct {
	Queued int
	// Remaining is how many more test mails the person may send this hour.
	Remaining int
	// Skipped is, for each of Recipients in their order, why the test does not
	// go to it (TestSkip...); "" when it was queued.
	Skipped []string
	// Missing are the variables a scheduled send of the same mail would be
	// refused for (ErrScheduleVariables), sorted.
	Missing []string
}

// AllowTestMail takes sub's turn among their own test mails until q's
// transaction ends, and says how many more they may send in this hour after
// this one: ErrTestMailRate when none is left, this one included. The caller
// records the test with RecordTestMail in the same transaction.
func AllowTestMail(ctx context.Context, q *database.Queries, sub string) (int, error) {
	if err := q.LockTestMails(ctx, sub); err != nil {
		return 0, err
	}
	return testMailsLeft(ctx, q, sub)
}

func testMailsLeft(ctx context.Context, q *database.Queries, sub string) (int, error) {
	recent, err := q.CountRecentTestMails(ctx, sub)
	if err != nil {
		return 0, err
	}
	if recent.Used >= TestMailsPerHour {
		return 0, ErrTestMailRate.WithRetryAfter(recent.RetryAfter)
	}
	return TestMailsPerHour - recent.Used - 1, nil
}

func (m *mailerImpl) SendTest(ctx context.Context, p TestMail) (TestMailResult, error) {
	// Before core is asked anything; counted again in the transaction.
	if _, err := testMailsLeft(ctx, m.db.Queries, p.SentBy); err != nil {
		return TestMailResult{}, err
	}
	template, err := m.db.GetTemplateById(ctx, p.TemplateID)
	if err != nil {
		return TestMailResult{}, err
	}
	if template, err = m.testVersion(ctx, template, p.TemplateVersionID); err != nil {
		return TestMailResult{}, err
	}
	rendered, err := m.renderTest(p, template)
	if err != nil {
		return TestMailResult{}, err
	}
	missing, err := testMissing(p, template)
	if err != nil {
		return TestMailResult{}, err
	}

	recipients := make([]RecipientInfo, len(p.Recipients))
	for i, address := range p.Recipients {
		recipients[i] = RecipientInfo{Email: address}
	}
	verdicts, err := m.ResolvePreferences(ctx, p.Purpose, recipients)
	if err != nil {
		return TestMailResult{}, err
	}
	noConsent, err := m.withoutPromotionalConsent(ctx, p.Purpose, p.Recipients)
	if err != nil {
		return TestMailResult{}, err
	}

	var result TestMailResult
	var task *uuid.UUID
	err = m.db.InTx(ctx, func(q *database.Queries) error {
		result, task = TestMailResult{Missing: missing}, nil
		var err error
		if result.Remaining, err = AllowTestMail(ctx, q, p.SentBy); err != nil {
			return err
		}
		if result.Skipped, err = m.testSkips(ctx, q, p.Recipients, verdicts, noConsent); err != nil {
			return err
		}
		var items []database.CreateMailQueueItemsParams
		for i, skipped := range result.Skipped {
			if skipped != "" {
				continue
			}
			item := database.CreateMailQueueItemsParams{RecipientEmail: p.Recipients[i], Subject: rendered.Subject,
				Body: rendered.PlainText, BodyHtml: &rendered.HTML, Priority: int16(PriorityBulk)}
			// Asked about again by the dispatcher, as a send's row is.
			if answer, ok := verdicts.of(nil, p.Recipients[i]); ok && answer.Matched {
				item.PreferenceCheckedAt = &verdicts.at
			}
			items = append(items, item)
		}
		result.Queued = len(items)
		if len(items) > 0 {
			sent, err := q.InsertMailTask(ctx, database.InsertMailTaskParams{
				SentBy: p.SentBy, TemplateID: &p.TemplateID,
				// The mail is rendered: the send keeps no variables.
				BodyVariables: []byte(`{}`),
				Purpose:       p.Purpose.Purpose, Category: p.Purpose.Category,
				TransactionalStatement: p.Purpose.TransactionalStatement, CommercialContentAbsent: p.Purpose.CommercialContentAbsent,
				TestSend: true, EraseAfterSend: true,
			})
			if err != nil {
				return err
			}
			task = &sent.ID
			for i := range items {
				items[i].TaskID = sent.ID
			}
			if _, err := q.CreateMailQueueItems(ctx, items); err != nil {
				return err
			}
		}
		return q.RecordTestMail(ctx, database.RecordTestMailParams{
			Kind: TestKindSend, TaskID: task, TemplateID: p.TemplateID, TemplateVersionID: template.PublishedVersionID,
			Recipients: len(p.Recipients), Queued: len(items), ActorSub: p.SentBy, ActorName: p.SentByName,
		})
	})
	if err != nil {
		return TestMailResult{}, err
	}
	event := m.logger.Info().Str("event", "mail_test_queued").Str("template_id", p.TemplateID.String()).
		Int("recipients", len(p.Recipients)).Int("queued", result.Queued)
	if task != nil {
		event = event.Str("task_id", task.String())
	}
	event.Msg("Test mail")
	m.wakeIf(result.Queued > 0)
	return result, nil
}

// testVersion is template as its version id has it, that version in
// PublishedVersionID; id nil is the template as it is published.
func (m *mailerImpl) testVersion(ctx context.Context, template database.Template, id *uuid.UUID) (database.Template, error) {
	if id == nil {
		return template, nil
	}
	version, err := m.db.GetTemplateVersion(ctx, database.GetTemplateVersionParams{TemplateID: template.ID, ID: *id})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && version.TemplateVersionSummary.DiscardedAt != nil {
		return database.Template{}, ErrTestMailVersion
	}
	if err != nil {
		return database.Template{}, err
	}
	template.Subject = version.TemplateVersionSummary.Subject
	template.HtmlContent, template.PlainTextContent = version.HtmlContent, version.PlainTextContent
	template.PublishedVersionID = id
	return template, nil
}

// renderTest is the mail as the sample recipient would get it: with the sample
// link where the send's mail would have the recipient's own (in the template's
// {{.UnsubscribeUrl}}, else in the line footer.go adds), and with no link
// where it would have none.
func (m *mailerImpl) renderTest(p TestMail, template database.Template) (Rendered, error) {
	link := p.Sample.UnsubscribeURL
	promotional := isPromotional(p.Purpose)
	linked := m.gatedPurpose(p.Purpose.Purpose) &&
		LaneOf(m.lanes.purposeOf(p.Purpose.Purpose), template.Key, template.System, PriorityBulk) == LaneDuyuru
	if !linked {
		p.Sample.UnsubscribeURL = ""
	}
	rendered, err := Render(template.Subject, template.PlainTextContent, template.HtmlContent, p.BodyVariables, p.Sample)
	if err != nil {
		return Rendered{}, ErrTestMailContent.WithParams(map[string]interface{}{"error": err.Error()})
	}
	switch {
	case promotional:
		rendered.PlainText = plainWithFooterLine(rendered.PlainText, link, promotionalFooterText, promotionalFooterLinkLabel)
		rendered.HTML = htmlWithFooterLine(rendered.HTML, link, promotionalFooterText, promotionalFooterLinkLabel)
	case linked:
		rendered.PlainText = PlainWithUnsubscribeFooter(rendered.PlainText, link)
		rendered.HTML = HTMLWithUnsubscribeFooter(rendered.HTML, link)
	}
	rendered.Subject = testSubjectPrefix + rendered.Subject
	return rendered, nil
}

// testMissing is what the mail lacks, by the rule a scheduled send is held to.
// A test goes all the same: its sender is there to look at it.
func testMissing(p TestMail, template database.Template) ([]string, error) {
	var vars map[string]interface{}
	if err := json.Unmarshal(p.BodyVariables, &vars); err != nil {
		return nil, err
	}
	return missingVariables(template.Subject, template.HtmlContent, vars, RequiredNames(template))
}

// isPromotional says a send of p is promotional: a duyuru whose main purpose
// is stated to be promotion.
func isPromotional(p SendPurpose) bool {
	return isDuyuruPurpose(p.Purpose) && p.CommercialContentAbsent != nil && !*p.CommercialContentAbsent
}

// withoutPromotionalConsent is which of a promotional test's addresses gave no
// consent to promotional mail (normalized); none for any other test. Core not
// answering refuses the test: ErrPreferenceUnavailable.
func (m *mailerImpl) withoutPromotionalConsent(ctx context.Context, purpose SendPurpose, addresses []string) (map[string]bool, error) {
	if !isPromotional(purpose) {
		return nil, nil
	}
	rows := make([]gatedRow, len(addresses))
	for i, address := range addresses {
		rows[i] = gatedRow{id: uuid.New(), address: consent.NormalizeAddress(address)}
	}
	v, err := m.consentsNow(ctx, rows, nil)
	if err != nil || len(v.waiting) > 0 {
		m.logger.Warn().Err(err).Msg("Test mail: core did not say who consented to promotional mail: nothing queued")
		return nil, ErrPreferenceUnavailable
	}
	without := map[string]bool{}
	for _, row := range rows {
		if _, held := v.held[row.id]; held {
			without[row.address] = true
		}
	}
	return without, nil
}

// testSkips is why a test does not go to each of addresses, in their order;
// "" when it does.
func (m *mailerImpl) testSkips(ctx context.Context, q *database.Queries, addresses []string, verdicts *PreferenceVerdicts, noConsent map[string]bool) ([]string, error) {
	keys := make([]string, len(addresses))
	for i, address := range addresses {
		keys[i] = suppressionAddress(address)
	}
	bounced, err := q.GetSuppressedAddresses(ctx, keys)
	if err != nil {
		return nil, err
	}
	suppressed := map[string]bool{}
	for _, s := range bounced {
		suppressed[s.Address] = true
	}
	left, err := q.GetUnsubscribedAddresses(ctx, database.GetUnsubscribedAddressesParams{Stream: unsubscribe.StreamDuyuru, Addresses: keys})
	if err != nil {
		return nil, err
	}
	leftAt := map[string]time.Time{}
	for _, l := range left {
		leftAt[l.Address] = l.CreatedAt
	}
	skipped, seen := make([]string, len(addresses)), map[string]bool{}
	for i, address := range addresses {
		answer, _ := verdicts.of(nil, address)
		closedAt := leftAt[keys[i]]
		if at := verdicts.closedAt(nil, address); at.After(closedAt) {
			closedAt = at
		}
		switch {
		case seen[keys[i]]:
			skipped[i] = TestSkipDuplicate
		case m.refuseReserved && reservedDomain(address):
			skipped[i] = TestSkipReserved
		case suppressed[keys[i]]:
			skipped[i] = TestSkipSuppressed
		case !closedAt.IsZero() && unsubscribe.Closed(closedAt, answer.TurnedOnAt):
			skipped[i] = TestSkipUnsubscribed
		case answer.Matched && !answer.Allowed:
			skipped[i] = answer.Reason
		case noConsent[consent.NormalizeAddress(address)]:
			skipped[i] = TestSkipNoConsent
		}
		seen[keys[i]] = true
	}
	return skipped, nil
}
