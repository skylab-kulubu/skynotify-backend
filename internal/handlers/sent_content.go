package handlers

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// MailsReadRole reads every send: its content, its recipients, their
// statuses and its tracking, person by person included. Nothing is masked
// from it, a login code or a one-time link included (Yusuf, 2026-11-24;
// ADR-0074 addendum 2026-11-24 item 3).
const MailsReadRole = "skynotify:mails:read"

// DefaultContentRetentionDays is how long a send's content is kept when
// MAIL_CONTENT_RETENTION_DAYS does not say: a year, what production is set
// to (it replaces Yusuf's 2026-10-12 "the longest allowed"). Sensitive content is kept as long.
const DefaultContentRetentionDays = 365

// ContentAccess is whether a send's content is shown, and if not, why. Whoever
// may read the send (MailsReadRole) reads its content as it is kept: as sent,
// or, for a sensitive send masked by an older release, masked.
type ContentAccess string

const (
	ContentAvailable ContentAccess = "available"
	// ContentMasked is a sensitive send's content as the content sweep kept
	// it until masking stopped (Yusuf, 2026-10-13: "kod/bağlantı maskeli, gerisi
	// açık"): every code, one-time link and IP address replaced by ••••••. The
	// raw value was not kept, so it stays masked. A send since is kept as sent
	// (Yusuf, 2026-11-24: nothing is masked).
	ContentMasked ContentAccess = "masked"
	// ContentPending, ContentSensitive and ContentRestricted are what an
	// older backend answered: a sensitive send not masked yet, a sensitive
	// send before masking, and a send the caller's roles did not open. This
	// one answers none of them: a sensitive send is shown as sent, to whoever
	// may read the send.
	ContentPending    ContentAccess = "pending"
	ContentSensitive  ContentAccess = "sensitive"
	ContentRestricted ContentAccess = "restricted"
	ContentExpired    ContentAccess = "expired"
	// ContentNotKept is a sensitive send whose content was emptied within the
	// retention period: from 2026-10-13 11:16 (skynotify-backend #61) until
	// sensitive content was kept masked, a sensitive send was emptied five
	// minutes after it went out, the sends from before that among them; and,
	// until masking stopped, a send the sweep could not mask for certain. It does
	// not come back.
	ContentNotKept ContentAccess = "not_kept"
	// ContentUnavailable is one recipient's mail that holds nothing within the
	// retention period: Account erasure emptied it, or it never rendered.
	ContentUnavailable ContentAccess = "unavailable"
)

// MailHandlerOption sets one of a mail handler's settings.
type MailHandlerOption func(*mailHandlerImpl)

// WithContentRetentionDays sets how long a send's content is shown after it
// was created; the content sweep empties it then.
func WithContentRetentionDays(days int) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.contentRetentionDays = days }
}

func (h *mailHandlerImpl) retention() time.Duration {
	days := h.contentRetentionDays
	if days <= 0 {
		days = DefaultContentRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// contentCaller is who asks: their subject and roles.
type contentCaller struct {
	sub   string
	roles []string
}

func contentCallerOf(c fiber.Ctx) contentCaller {
	caller := contentCaller{}
	caller.sub, _ = c.Locals("user_id").(string)
	caller.roles, _ = c.Locals("roles").([]string)
	return caller
}

func (c contentCaller) has(role string) bool {
	for _, r := range c.roles {
		if r == role {
			return true
		}
	}
	return false
}

// sendContent is what decides how a send's content is shown.
type sendContent struct {
	sensitive bool
	// since is when the retention begins (mail_task_content_since): when the
	// send was made, or when a scheduled one went out or is to.
	since     time.Time
	clearedAt *time.Time
	maskedAt  *time.Time
}

// contentAccess says whether a send's content is still kept, and if so
// whether as sent or masked. Who may ask is the route's (MailsReadRole):
// there is no rule by sender, kind or sensitivity (Yusuf, 2026-11-24).
// sensitive is mail_task_content_sensitive(), which counts the locked keys.
func (h *mailHandlerImpl) contentAccess(send sendContent) (ContentAccess, *time.Time) {
	expires := send.since.Add(h.retention())
	if !h.now().Before(expires) {
		return ContentExpired, nil
	}
	if send.clearedAt != nil {
		// Emptied within the retention period: a sensitive send by the sweep
		// that emptied those at once until 2026-10-13, or one it could not
		// mask; any other by a shorter MAIL_CONTENT_RETENTION_DAYS than now.
		if send.sensitive {
			return ContentNotKept, nil
		}
		return ContentExpired, nil
	}
	if send.maskedAt != nil {
		return ContentMasked, &expires
	}
	return ContentAvailable, &expires
}

// SentMailContent is one recipient's mail as it is kept: subject, plain text
// and HTML, each null unless access is available or masked.
type SentMailContent struct {
	ID     uuid.UUID     `json:"id"`
	TaskID uuid.UUID     `json:"task_id"`
	Access ContentAccess `json:"access" enums:"available,masked,expired,not_kept,unavailable"`
	// The subject as the recipient's inbox shows it.
	Subject *string `json:"subject"`
	// The plain-text part.
	PlainText *string `json:"plain_text"`
	// The HTML part: show it only in a sandboxed frame, with remote content
	// blocked unless the operator asks for it. Masked (a send masked by an
	// older release), each masked value in its text is
	// <mark data-skynotify-masked="">••••••</mark>.
	HTML *string `json:"html"`
	// When the content sweep empties it; null when it is not shown.
	ExpiresAt *time.Time `json:"expires_at"`
	// Masked content only: the send's variables masked, by their path (link,
	// code, answers[0].url), and how — variables (rendered again with them
	// masked) or patterns (every link, IP address, long number and code in the
	// stored mail masked). Null otherwise.
	MaskedVariables []string `json:"masked_variables"`
	MaskedBy        *string  `json:"masked_by" enums:"variables,patterns"`
}

// viewMaskedByNone is what a record of who opened a sensitive send's content
// (sent_content_views.masked_by) says of content opened as sent.
const viewMaskedByNone = "none"

// GetQueueItemContent godoc
//
//	@Summary		Get one recipient's mail as kept
//	@Description	The subject, plain text and HTML a recipient of the send was sent, as SkyNotify keeps it, for anyone with skynotify:mails:read: whoever sent it, whatever its kind, sensitive or not. Nothing is masked: a login code, a one-time link and an IP address are shown as sent (Yusuf, 2026-11-24). access says whether and how they are shown: available — as sent; masked — a sensitive send whose content the content sweep masked by an older release (every code, one-time link and IP address replaced with ••••••; masked_variables, masked_by): the raw mail was not kept, so it stays so; expired — past MAIL_CONTENT_RETENTION_DAYS (365 by default) and no longer kept; not_kept — a sensitive send whose content was emptied (before sensitive content was kept, 2026-10-13, or because it could not be masked for certain), which does not come back; unavailable — holds nothing (Account erasure emptied it, or it never rendered). pending and restricted are no longer answered. The fields are null unless access is available or masked. Each opening of a sensitive send's mail (its template carries a code or a one-time link, or said so when it was sent, or it is a single mail whose template does not say otherwise), as sent or masked, is recorded in sent_content_views (GET /mail_tasks/{id}/content-views). The HTML may reach the network (images, a tracking pixel): show it sandboxed, with remote content blocked by default. Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id		path		string	true	"Task ID"
//	@Param			itemId	path		string	true	"Queue row ID"
//	@Success		200		{object}	handlers.SentMailContent
//	@Failure		400		{object}	apperrors.Problem	"Bad Request"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				getQueueItemContent
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/queue/{itemId}/content [get]
func (h *mailHandlerImpl) GetQueueItemContent(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	taskID, err := pathID(c, "id")
	if err != nil {
		return err
	}
	rowID, err := pathID(c, "itemId")
	if err != nil {
		return err
	}

	row, err := h.db.GetMailQueueItemContent(c.Context(), database.GetMailQueueItemContentParams{TaskID: taskID, ID: rowID})
	if err != nil {
		return err
	}

	access, expires := h.contentAccess(sendContent{
		sensitive: row.ContentSensitive,
		since:     row.TaskContentSince,
		clearedAt: row.ContentClearedAt,
		maskedAt:  row.ContentMaskedAt,
	})
	answer := SentMailContent{ID: row.ID, TaskID: row.TaskID, Access: access}
	if access != ContentAvailable && access != ContentMasked {
		return c.JSON(answer)
	}
	if row.Subject == "" && row.Body == "" && (row.BodyHtml == nil || *row.BodyHtml == "") {
		answer.Access = ContentUnavailable
		return c.JSON(answer)
	}
	view := database.RecordSentContentViewParams{TaskID: row.TaskID, QueueItemID: row.ID, MaskedBy: viewMaskedByNone, MaskedVariables: []string{}}
	if access == ContentMasked {
		answer.MaskedVariables = row.ContentMaskedVariables
		if answer.MaskedVariables == nil {
			answer.MaskedVariables = []string{}
		}
		answer.MaskedBy = row.ContentMaskedBy
		view.MaskedBy = "patterns"
		if row.ContentMaskedBy != nil {
			view.MaskedBy = *row.ContentMaskedBy
		}
		view.MaskedVariables = answer.MaskedVariables
	}
	if access == ContentMasked || row.ContentSensitive {
		// No sensitive mail leaves without the record of who opened it.
		actor := versionAuthor(c, database.TemplateAuthorKindOperator)
		view.ActorSub, view.ActorName = actor.Sub, actor.Name
		if err := h.db.RecordSentContentView(c.Context(), view); err != nil {
			return err
		}
	}
	answer.Subject = &row.Subject
	answer.PlainText = &row.Body
	answer.HTML = row.BodyHtml
	answer.ExpiresAt = expires
	return c.JSON(answer)
}

// AuditReadRole reads who opened a sensitive mail's content: the record every
// opening writes (sent_content_views). It is a role of its own: the role that
// opens the content, skynotify:mails:read, does not give it, so a reader who
// is not an auditor (ADMIN, YK) does not read the record (Yusuf, 2026-11-22:
// DK alone; Microsoft Purview's Audit Reader, NIST SP 800-53 AU-9(4)). The
// split is by role, not by person: DK holds both, and so reads the record of
// its own openings too.
const AuditReadRole = "skynotify:audit:read"

// ContentViewer is who opened a sensitive mail, as their token named them then.
// Account erasure replaces both with database.DeletedUserSubject and
// database.DeletedUserName.
type ContentViewer struct {
	Sub  *string `json:"sub"`
	Name *string `json:"name"`
}

// SentContentView is one opening of one recipient's sensitive mail. It names
// the queue row, never the recipient.
type SentContentView struct {
	ID uuid.UUID `json:"id"`
	// The queue row whose mail was opened (GET /mail_tasks/{id}/queue).
	QueueItemID uuid.UUID     `json:"queue_item_id"`
	Actor       ContentViewer `json:"actor"`
	// How the mail was masked when it was opened — variables or patterns, for a send masked by an older release — or none: opened as sent. masked_variables are the variables masked, [] for none.
	MaskedBy        string    `json:"masked_by" enums:"variables,patterns,none"`
	MaskedVariables []string  `json:"masked_variables"`
	CreatedAt       time.Time `json:"created_at"`
}

// ListContentViews godoc
//
//	@Summary		List who opened a send's sensitive content
//	@Description	Every opening of a recipient's mail of a sensitive send (GET /mail_tasks/{id}/queue/{itemId}/content answering available or masked), newest first: who, when, which queue row, and masked_by: none for mail opened as sent, variables or patterns for mail masked by an older release. Names no recipient. Takes skynotify:audit:read, which skynotify:mails:read does not give (DK holds both). An erased account reads as Silinmiş kullanıcı. Records older than SENT_CONTENT_VIEWS_RETENTION_DAYS are gone. Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id		path		string	true	"Task ID"
//	@Param			_start	query		int		false	"Start index"
//	@Param			_end	query		int		false	"End index"
//	@Success		200		{array}		handlers.SentContentView
//	@Header			200		{integer}	X-Total-Count		"Number of openings"
//	@Failure		400		{object}	apperrors.Problem	"request.malformed: the id is not a UUID"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				listContentViews
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/content-views [get]
func (h *mailHandlerImpl) ListContentViews(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	taskID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	if _, err := h.db.GetMailTaskById(c.Context(), taskID); err != nil {
		return err
	}
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListSentContentViews(c.Context(), database.ListSentContentViewsParams{
		TaskID: taskID, RowLimit: limit, RowOffset: offset,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountSentContentViews(c.Context(), taskID)
	if err != nil {
		return err
	}
	views := make([]SentContentView, len(rows))
	for i, row := range rows {
		masked := row.MaskedVariables
		if masked == nil {
			masked = []string{}
		}
		views[i] = SentContentView{
			ID:              row.ID,
			QueueItemID:     row.QueueItemID,
			Actor:           ContentViewer{Sub: row.ActorSub, Name: row.ActorName},
			MaskedBy:        row.MaskedBy,
			MaskedVariables: masked,
			CreatedAt:       row.CreatedAt,
		}
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(views)
}

// ViewRetentionEnv names how many days a record of who opened a sensitive
// mail (sent_content_views) is kept.
const ViewRetentionEnv = "SENT_CONTENT_VIEWS_RETENTION_DAYS"

// DefaultViewRetentionDays is how long a record of who opened a sensitive mail
// is kept when SENT_CONTENT_VIEWS_RETENTION_DAYS does not say: two years (Yusuf,
// 2026-10-14).
const DefaultViewRetentionDays = 730

// ViewRetentionDaysFromEnv reads SENT_CONTENT_VIEWS_RETENTION_DAYS, a whole
// number of days from 1 to MaxContentRetentionDays. Unset is
// DefaultViewRetentionDays. Anything else stops startup.
func ViewRetentionDaysFromEnv(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv(ViewRetentionEnv))
	if raw == "" {
		return DefaultViewRetentionDays, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 1 || days > MaxContentRetentionDays {
		return 0, fmt.Errorf("%s must be a whole number of days from 1 to %d, not %q", ViewRetentionEnv, MaxContentRetentionDays, raw)
	}
	return days, nil
}

// ContentRetentionEnv names how many days a send's content is kept.
const ContentRetentionEnv = "MAIL_CONTENT_RETENTION_DAYS"

// MaxContentRetentionDays keeps the setting to ten years.
const MaxContentRetentionDays = 3650

// ContentRetentionDaysFromEnv reads MAIL_CONTENT_RETENTION_DAYS, a whole
// number of days from 1 to MaxContentRetentionDays. Unset is
// DefaultContentRetentionDays. Anything else stops startup: a typo must not
// keep personal data longer, or empty it sooner, than was meant.
func ContentRetentionDaysFromEnv(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv(ContentRetentionEnv))
	if raw == "" {
		return DefaultContentRetentionDays, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 1 || days > MaxContentRetentionDays {
		return 0, fmt.Errorf("%s must be a whole number of days from 1 to %d, not %q", ContentRetentionEnv, MaxContentRetentionDays, raw)
	}
	return days, nil
}
