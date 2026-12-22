package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	textt "text/template"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// An operator's change of a notification type: its channels and its inbox
// text (docs/notifications.md).

var (
	errTypeSeedConflict = apperrors.New(
		"notification_type.seed_conflict",
		"An operator changed this notification type since the last Template seed, so nothing was written. To overwrite it, seed with ?force=true.",
		fiber.StatusConflict,
	)
	errTypeRevisionConflict = apperrors.New(
		"notification_type.revision_conflict",
		"The notification type was changed since the revision this change was made from, so nothing was written. Read it again.",
		fiber.StatusConflict,
	)
	errRequiredEmailLocked = apperrors.New(
		"notification_type.required_email_locked",
		"The type is required: people must get it, so e-mail stays in its channels.",
		fiber.StatusUnprocessableEntity,
	)
	errUnknownVariable = apperrors.New(
		"notification_type.unknown_variable",
		"The inbox text uses a variable the type's sample_variables do not hold, so the notification would not carry it.",
		fiber.StatusUnprocessableEntity,
	)
	// The same rule as the seed's errInboxVariantInvalid, for a text an
	// operator writes.
	errInboxTextInvalid = apperrors.New(
		"notification_type.inbox_variant_invalid",
		"The inbox text does not render, is out of bounds, or its link is neither an in-app path (one / first) nor an https address on yildizskylab.com or one of its subdomains, written out in full.",
		fiber.StatusUnprocessableEntity,
	)
)

// warnNoSample says the type has no sample variables, so the names an inbox
// text uses could not be checked.
const warnNoSample = "no_sample"

// EditedNotificationType is a notification type as an operator's change left
// it.
type EditedNotificationType struct {
	NotificationType
	// no_sample: the inbox text's syntax and link were checked, but not the variables it uses: the type has no sample_variables. Empty when there is nothing to say.
	Warnings []string `json:"warnings" enums:"no_sample"`
}

// NotificationTypeRevision is one revision of a notification type.
type NotificationTypeRevision struct {
	Revision  int                             `json:"revision"`
	Author    database.NotificationTypeAuthor `json:"author"`
	CreatedAt time.Time                       `json:"created_at"`
	// Whether the type is at this revision.
	Current bool `json:"current"`
	// The type as this revision left it.
	Snapshot database.NotificationTypeSnapshot `json:"snapshot"`
}

// InboxTextProblem is why one field of an inbox text does not render.
type InboxTextProblem struct {
	Field string `json:"field" enums:"title,summary,link"`
	// syntax: not a Go text/template; unknown_variable: name is not among the variables; render: it does not render with them; empty: the title renders empty; too_long; link_not_allowed: not an in-app path or an https address on the club's domain.
	Code string `json:"code" enums:"syntax,unknown_variable,render,empty,too_long,link_not_allowed"`
	// The variable, with unknown_variable.
	Name string `json:"name,omitempty"`
}

func inboxTextOf(text *requests.InboxVariant) *database.NotificationTypeInbox {
	if text == nil {
		return nil
	}
	return &database.NotificationTypeInbox{Title: text.Title, Summary: text.Summary, Link: text.Link}
}

// renderInboxText renders an inbox text with the variables, or says of each
// field why it does not.
func renderInboxText(text database.NotificationTypeInbox, vars map[string]any) (InboxVariant, []InboxTextProblem) {
	if vars == nil {
		vars = map[string]any{}
	}
	var out InboxVariant
	problems := []InboxTextProblem{}
	for _, field := range []struct {
		name, text string
		into       *string
	}{{"title", text.Title, &out.Title}, {"summary", text.Summary, &out.Summary}, {"link", text.Link, &out.Link}} {
		names, err := mailer.ReferencedTextVariables(field.text)
		if err != nil {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: "syntax"})
			continue
		}
		if field.name == "link" && !allowedLinkPrefix(field.text) {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: "link_not_allowed"})
			continue
		}
		known := true
		for _, name := range names {
			if _, ok := vars[name]; !ok {
				known = false
				problems = append(problems, InboxTextProblem{Field: field.name, Code: "unknown_variable", Name: name})
			}
		}
		if !known {
			continue
		}
		rendered, code := renderInboxField(field.name, field.text, vars)
		if code != "" {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: code})
			continue
		}
		*field.into = rendered
	}
	return out, problems
}

func renderInboxField(name, text string, vars map[string]any) (string, string) {
	tmpl, err := textt.New(name).Option("missingkey=error").Parse(text)
	if err != nil {
		return "", "syntax"
	}
	var b bytes.Buffer
	if err := tmpl.Execute(&b, vars); err != nil {
		return "", "render"
	}
	rendered := strings.TrimSpace(b.String())
	return rendered, inboxFieldProblem(name, rendered)
}

// checkOperatorInboxText is an operator's inbox text checked: against the
// type's sample variables, and rendered with them; without any, its syntax
// and link only, with a warning.
func checkOperatorInboxText(kind database.NotificationTypeSnapshot) ([]string, error) {
	sample, ok := kind.Sample()
	if !ok {
		if _, part, err := parseInboxVariant(kind.Inbox.Title, kind.Inbox.Summary, kind.Inbox.Link); err != nil {
			return nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": []InboxTextProblem{{Field: part, Code: "syntax"}}})
		}
		if strings.TrimSpace(kind.Inbox.Title) == "" {
			return nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": []InboxTextProblem{{Field: "title", Code: "empty"}}})
		}
		if !allowedLinkPrefix(kind.Inbox.Link) {
			return nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": []InboxTextProblem{{Field: "link", Code: "link_not_allowed"}}})
		}
		return []string{warnNoSample}, nil
	}
	_, problems := renderInboxText(*kind.Inbox, sample)
	for _, problem := range problems {
		if problem.Code == "unknown_variable" {
			return nil, errUnknownVariable.WithParams(map[string]interface{}{"name": problem.Name, "field": problem.Field})
		}
	}
	if len(problems) > 0 {
		return nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": problems})
	}
	return []string{}, nil
}

// operatorChange is a type with the channels and inbox text an operator asks
// for; nil leaves either as it is.
func operatorChange(now database.NotificationTypeSnapshot, channels []string, inbox *database.NotificationTypeInbox) (database.NotificationTypeSnapshot, []string, error) {
	next := now
	if channels != nil {
		next.DefaultChannels = channels
	}
	if inbox != nil {
		next.Inbox = inbox
	}
	if now.Required && now.GoesTo(ChannelEmail) && !next.GoesTo(ChannelEmail) {
		return next, nil, errRequiredEmailLocked
	}
	if next.GoesTo(ChannelInbox) && next.Inbox == nil {
		return next, nil, errInboxVariantRequired
	}
	if inbox == nil && (now.GoesTo(ChannelInbox) || !next.GoesTo(ChannelInbox)) {
		return next, []string{}, nil
	}
	warnings, err := checkOperatorInboxText(next)
	return next, warnings, err
}

// notificationTypeError is the API error for what refused a write, or err.
func notificationTypeError(err error) error {
	var seed *database.NotificationTypeSeedConflict
	var revision *database.NotificationTypeRevisionConflict
	switch {
	case errors.As(err, &seed):
		return errTypeSeedConflict.WithParams(map[string]interface{}{
			"changed_by_name": seed.ChangedByName, "changed_at": seed.ChangedAt, "fields": seed.Fields,
		})
	case errors.As(err, &revision):
		return errTypeRevisionConflict.WithParams(map[string]interface{}{"revision": revision.Revision})
	}
	return err
}

func notificationTypeAuthor(c fiber.Ctx) database.NotificationTypeAuthor {
	return database.NotificationTypeAuthor{Sub: localText(c, "user_id"), Name: localText(c, "user_name")}
}

// edit writes an operator's change and answers with the type.
func (h *notificationHandlerImpl) edit(c fiber.Ctx, revision *int, channels []string, inbox *database.NotificationTypeInbox) error {
	var warnings []string
	state, err := h.db.EditNotificationType(c.Context(), c.Params("key"), notificationTypeAuthor(c), revision,
		func(now database.NotificationTypeSnapshot) (database.NotificationTypeSnapshot, error) {
			next, notes, err := operatorChange(now, channels, inbox)
			warnings = notes
			return next, err
		})
	if err != nil {
		return notificationTypeError(err)
	}
	return c.JSON(EditedNotificationType{NotificationType: notificationTypeOf(state), Warnings: warnings})
}

// PatchType godoc
//
//	@Summary		Change a notification type's channels or inbox text
//	@Description	An operator's change of the channels the type goes by and of its inbox text; what is left out stays as it is. It is the type's next revision, kept in its history, and the Template seed does not write over it unless forced. revision is the one the change was made from: if the type was written since, nothing is written (409). A required type keeps e-mail. An inbox text may use only the names in the type's sample_variables and must render with them; without sample_variables its syntax and link are checked and warnings says no_sample. While the channels do not hold inbox, a text is kept and not used. The category, whether the type is required and the lane are the Template seed's. Notifications accepted from then on use the new text; items already written stay. A change that leaves the type as it is writes nothing.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key		path		string							true	"The type's key"
//	@Param			body	body		requests.PatchNotificationType	true	"The change"
//	@Success		200		{object}	handlers.EditedNotificationType
//	@Failure		400		{object}	apperrors.Problem	"validation.error (code not_editable: category, required, lane, sample_variables); notification_type.inbox_variant_required"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		409		{object}	apperrors.Problem	"notification_type.revision_conflict (params.revision: the type's now)"
//	@Failure		422		{object}	apperrors.Problem	"notification_type.required_email_locked; notification_type.unknown_variable (params.name, params.field); notification_type.inbox_variant_invalid (params.errors: field and code)"
//	@ID				patchNotificationType
//	@Security		keycloak
//	@Router			/notification_types/{key} [patch]
func (h *notificationHandlerImpl) PatchType(c fiber.Ctx) error {
	var params requests.PatchNotificationType
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	var refused []validator.FieldError
	for _, field := range []struct {
		name string
		sent json.RawMessage
	}{{"category", params.Category}, {"required", params.Required}, {"lane", params.Lane}, {"sample_variables", params.SampleVariables}} {
		if field.sent != nil {
			refused = append(refused, validator.FieldError{Field: field.name, Code: "not_editable"})
		}
	}
	if refused != nil {
		return apperrors.ErrValidation.WithParams(map[string]interface{}{"errors": refused})
	}
	return h.edit(c, params.Revision, params.DefaultChannels, inboxTextOf(params.Inbox))
}

// ListTypeRevisions godoc
//
//	@Summary		List a notification type's revisions
//	@Description	Every revision of the type whole, newest first: who wrote it (the Template seed or an operator, by the name their token carried), when, and what the type was. Types written before revisions were kept start with revision 1, the seed's, as they were then.
//	@Tags			Bildirimler
//	@Produce		json
//	@Param			key		path		string	true	"The type's key"
//	@Param			_start	query		int		false	"Start index"
//	@Param			_end	query		int		false	"End index"
//	@Success		200		{array}		handlers.NotificationTypeRevision
//	@Header			200		{integer}	X-Total-Count		"Number of revisions"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@ID				listNotificationTypeRevisions
//	@Security		keycloak
//	@Router			/notification_types/{key}/revisions [get]
func (h *notificationHandlerImpl) ListTypeRevisions(c fiber.Ctx) error {
	row, err := h.db.GetNotificationType(c.Context(), c.Params("key"))
	if err != nil {
		return err
	}
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListNotificationTypeRevisions(c.Context(), database.ListNotificationTypeRevisionsParams{Type: row.Key, Limit: limit, Offset: offset})
	if err != nil {
		return err
	}
	count, err := h.db.CountNotificationTypeRevisions(c.Context(), row.Key)
	if err != nil {
		return err
	}
	revisions := make([]NotificationTypeRevision, len(rows))
	for i, r := range rows {
		snapshot, author, err := r.Read()
		if err != nil {
			return err
		}
		revisions[i] = NotificationTypeRevision{Revision: r.Revision, Author: author, CreatedAt: r.CreatedAt, Current: r.Revision == row.Revision, Snapshot: snapshot}
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(revisions)
}

// RestoreTypeRevision godoc
//
//	@Summary		Restore a notification type's revision
//	@Description	The type's channels and inbox text as the revision had them, written as an operator's change: a new revision, under the rules of PATCH /notification_types/{key}. The category, whether the type is required, the lane and the sample variables stay as they are now. A revision without an inbox text leaves the type's own in place, unused.
//	@Tags			Bildirimler
//	@Produce		json
//	@Param			key			path		string	true	"The type's key"
//	@Param			revision	path		int		true	"The revision to restore"
//	@Success		200			{object}	handlers.EditedNotificationType
//	@Failure		403			{object}	apperrors.Problem	"Forbidden"
//	@Failure		404			{object}	apperrors.Problem	"Not Found"
//	@Failure		422			{object}	apperrors.Problem	"notification_type.required_email_locked; notification_type.unknown_variable (params.name, params.field); notification_type.inbox_variant_invalid (params.errors: field and code)"
//	@ID				restoreNotificationTypeRevision
//	@Security		keycloak
//	@Router			/notification_types/{key}/revisions/{revision}/restore [post]
func (h *notificationHandlerImpl) RestoreTypeRevision(c fiber.Ctx) error {
	number, err := strconv.ParseInt(c.Params("revision"), 10, 32)
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	row, err := h.db.GetNotificationTypeRevision(c.Context(), database.GetNotificationTypeRevisionParams{Type: c.Params("key"), Revision: int(number)})
	if err != nil {
		return err
	}
	snapshot, _, err := row.Read()
	if err != nil {
		return err
	}
	return h.edit(c, nil, slices.Clone(snapshot.DefaultChannels), snapshot.Inbox)
}

// PreviewInboxText godoc
//
//	@Summary		Preview a notification type's inbox text
//	@Description	Renders an inbox text, the type's own when none is given, with the variables or, without any, with the type's sample_variables. Nothing is written or sent. A text that does not render is answered by field, every field at once.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key		path		string					true	"The type's key"
//	@Param			body	body		requests.PreviewInbox	true	"The text and the variables, both optional"
//	@Success		200		{object}	handlers.InboxVariant
//	@Failure		400		{object}	apperrors.Problem	"validation.error; notification_type.inbox_variant_required: the type has no inbox text and none was given"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		422		{object}	apperrors.Problem	"notification_type.inbox_variant_invalid (params.errors: field, code and, for unknown_variable, name)"
//	@ID				previewNotificationTypeInbox
//	@Security		keycloak
//	@Router			/notification_types/{key}/inbox/preview [post]
func (h *notificationHandlerImpl) PreviewInboxText(c fiber.Ctx) error {
	var params requests.PreviewInbox
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	state, err := h.db.ReadNotificationType(c.Context(), c.Params("key"))
	if err != nil {
		return err
	}
	text := inboxTextOf(params.Inbox)
	if text == nil {
		text = state.Inbox
	}
	if text == nil {
		return errInboxVariantRequired
	}
	vars := params.Variables
	if vars == nil {
		vars, _ = state.Snapshot().Sample()
	}
	rendered, problems := renderInboxText(*text, vars)
	if len(problems) > 0 {
		return errInboxTextInvalid.WithParams(map[string]interface{}{"errors": problems})
	}
	return c.JSON(rendered)
}
