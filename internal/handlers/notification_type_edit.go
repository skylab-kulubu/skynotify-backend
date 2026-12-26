package handlers

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	textt "text/template"
	"text/template/parse"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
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
		"An operator changed this notification type since the last Template seed, so its channels and inbox text were left as they are; only the sample variables were written. To overwrite it, seed with ?force=true.",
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
	errEmailTemplateMissing = apperrors.New(
		"notification_type.email_template_missing",
		"The type cannot go by e-mail: no template in use has its key. Every notification of it would be refused.",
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
		"The inbox text does not render, is out of bounds, uses what an inbox text may not, or its link is neither an in-app path (one / first) nor an https address on yildizskylab.com or one of its subdomains, written out in full.",
		fiber.StatusUnprocessableEntity,
	)
)

// warnNoSample says the type has no sample variables, so the names an inbox
// text uses could not be checked.
const warnNoSample = "no_sample"

// previewVariablesMax is the most variables a preview takes, in bytes of
// JSON: a range is as long as the list it is given.
const previewVariablesMax = 64 << 10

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
	// syntax: not a Go text/template; unknown_variable: name is not among the variables; not_allowed: name is an action or function an inbox text may not use, or a range over anything but a named variable's list, or inside another range, or, while the type goes by push, a field or value a phone may not show; render: it does not render with them; empty: the title renders empty; too_long; link_not_allowed: not an in-app path or an https address on the club's domain.
	Code string `json:"code" enums:"syntax,not_allowed,unknown_variable,render,empty,too_long,link_not_allowed"`
	// The variable, with unknown_variable; range, define, template, the function or what a phone may not show, with not_allowed.
	Name string `json:"name,omitempty"`
}

func inboxTextOf(text *requests.InboxVariant) *database.NotificationTypeInbox {
	if text == nil {
		return nil
	}
	return &database.NotificationTypeInbox{Title: text.Title, Summary: text.Summary, Link: text.Link}
}

// inboxTextFunctions are the functions an inbox text may call. The
// others build text (print, html, ...): each step of $x = print $x $x doubles
// it, long before anything is written.
var inboxTextFunctions = map[string]bool{
	"and": true, "or": true, "not": true, "len": true, "index": true, "slice": true,
	"eq": true, "ne": true, "lt": true, "le": true, "gt": true, "ge": true,
}

// checkInboxTextActions parses an inbox text and names what it may
// not use: a template of its own, a function that builds text, and a range
// that could run for longer than a list of the notification is long, that is
// over a number or inside another range. Empty when it uses none.
func checkInboxTextActions(name, text string) (string, error) {
	tmpl, err := textt.New(name).Parse(text)
	if err != nil {
		return "", err
	}
	for _, defined := range tmpl.Templates() {
		if defined.Name() != name {
			return "define", nil
		}
	}
	if tmpl.Tree == nil {
		return "", nil
	}
	return refusedAction(tmpl.Tree.Root, false), nil
}

func refusedAction(node parse.Node, inRange bool) string {
	branch := func(n *parse.BranchNode, listInRange bool) string {
		if refused := refusedAction(n.Pipe, inRange); refused != "" {
			return refused
		}
		if refused := refusedAction(n.List, listInRange); refused != "" {
			return refused
		}
		return refusedAction(n.ElseList, inRange)
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return ""
		}
		for _, child := range n.Nodes {
			if refused := refusedAction(child, inRange); refused != "" {
				return refused
			}
		}
	case *parse.ActionNode:
		return refusedAction(n.Pipe, inRange)
	case *parse.IfNode:
		return branch(&n.BranchNode, inRange)
	case *parse.WithNode:
		return branch(&n.BranchNode, inRange)
	case *parse.RangeNode:
		if inRange || !namesAVariable(n.Pipe) {
			return "range"
		}
		return branch(&n.BranchNode, true)
	case *parse.TemplateNode:
		return "template"
	case *parse.PipeNode:
		if n == nil {
			return ""
		}
		for _, command := range n.Cmds {
			for _, arg := range command.Args {
				if refused := refusedAction(arg, inRange); refused != "" {
					return refused
				}
			}
		}
	case *parse.ChainNode:
		return refusedAction(n.Node, inRange)
	case *parse.IdentifierNode:
		if !inboxTextFunctions[n.Ident] {
			return n.Ident
		}
	}
	return ""
}

// namesAVariable reports whether a range is over a variable by its name,
// .Items or $.Items. What a notification carries is JSON: a list there, and
// never a number range counts to. A bare $n or dot may be one the text made.
func namesAVariable(pipe *parse.PipeNode) bool {
	if len(pipe.Cmds) != 1 || len(pipe.Cmds[0].Args) != 1 {
		return false
	}
	switch arg := pipe.Cmds[0].Args[0].(type) {
	case *parse.FieldNode:
		return true
	case *parse.VariableNode:
		return len(arg.Ident) > 1
	}
	return false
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
		refused, err := checkInboxTextActions(field.name, field.text)
		if err != nil {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: "syntax"})
			continue
		}
		if refused != "" {
			problems = append(problems, InboxTextProblem{Field: field.name, Code: "not_allowed", Name: refused})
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
	rendered, err := executeInboxText(tmpl, vars)
	if errors.Is(err, errInboxTextTooLong) {
		return "", "too_long"
	}
	if err != nil {
		return "", "render"
	}
	return rendered, inboxFieldProblem(name, rendered)
}

// checkOperatorInboxText is an operator's inbox text checked: against the
// type's sample variables, and rendered with them; without any, its syntax,
// actions and link only, with a warning.
func checkOperatorInboxText(kind database.NotificationTypeSnapshot) ([]string, error) {
	sample, ok := kind.Sample()
	if !ok {
		if _, part, err := parseInboxVariant(kind.Inbox.Title, kind.Inbox.Summary, kind.Inbox.Link); err != nil {
			return nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": []InboxTextProblem{{Field: part, Code: "syntax"}}})
		}
		for _, field := range []struct{ name, text string }{{"title", kind.Inbox.Title}, {"summary", kind.Inbox.Summary}, {"link", kind.Inbox.Link}} {
			if refused, err := checkInboxTextActions(field.name, field.text); err != nil || refused != "" {
				return nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": []InboxTextProblem{{Field: field.name, Code: "not_allowed", Name: refused}}})
			}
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

// operatorChange is the type of the key with the channels and inbox text an
// operator asks for; nil leaves either as it is.
func operatorChange(key string, now database.NotificationTypeSnapshot, channels []string, inbox *database.NotificationTypeInbox) (database.NotificationTypeSnapshot, []string, error) {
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
	if err := checkPushChannel(next.DefaultChannels); err != nil {
		return next, nil, err
	}
	if next.GoesTo(ChannelInbox) && next.Inbox == nil {
		return next, nil, errInboxVariantRequired
	}
	warnings := []string{}
	if inbox != nil || (next.GoesTo(ChannelInbox) && !now.GoesTo(ChannelInbox)) {
		var err error
		if warnings, err = checkOperatorInboxText(next); err != nil {
			return next, nil, err
		}
	}
	// The text the type already has too: with push it goes to the phones.
	if next.GoesTo(ChannelPush) {
		if problems := lockScreenProblems(key, *next.Inbox); len(problems) > 0 {
			return next, nil, errInboxTextInvalid.WithParams(map[string]interface{}{"errors": problems})
		}
	}
	return next, warnings, nil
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

// edit writes an operator's change of the type at revision and answers with
// the type. The change is checked, and its text rendered, before the write
// locks the type; the write goes through only if the type is still at
// revision, so what was checked is what is written.
func (h *notificationHandlerImpl) edit(c fiber.Ctx, revision int, channels []string, inbox *database.NotificationTypeInbox) error {
	key := c.Params("key")
	state, err := h.db.ReadNotificationType(c.Context(), key)
	if err != nil {
		return err
	}
	if revision != state.Revision {
		return notificationTypeError(&database.NotificationTypeRevisionConflict{Revision: state.Revision})
	}
	now := state.Snapshot()
	next, warnings, err := operatorChange(key, now, channels, inbox)
	if err != nil {
		return err
	}
	if next.GoesTo(ChannelEmail) && !now.GoesTo(ChannelEmail) {
		_, err := h.db.GetTemplateByKey(c.Context(), &key)
		if errors.Is(err, pgx.ErrNoRows) {
			return errEmailTemplateMissing
		}
		if err != nil {
			return err
		}
	}
	state, err = h.db.EditNotificationType(c.Context(), key, notificationTypeAuthor(c), revision, next.DefaultChannels, next.Inbox)
	if err != nil {
		return notificationTypeError(err)
	}
	return c.JSON(EditedNotificationType{NotificationType: notificationTypeOf(state), Warnings: warnings})
}

// PatchType godoc
//
//	@Summary		Change a notification type's channels or inbox text
//	@Description	An operator's change of the channels the type goes by and of its inbox text; what is left out stays as it is. It is the type's next revision, kept in its history, and the Template seed does not write over it unless forced. revision is the one the change was made from: if the type was written since, nothing is written (409). A required type keeps e-mail; email is added only while a template in use has the type's key; push needs inbox, and an inbox text, the one the type has too, that reads only what a lock screen may show: the event's name, times and place, its teams, what changed, and an item's title; not a ticket code or link, a reason or a person's name (inbox_variant_invalid, not_allowed). Push can always be closed. An inbox text may use only the names in the type's sample_variables and must render with them; without sample_variables its syntax and link are checked and warnings says no_sample. It may not define or call templates, nor call a function that builds text (print, html, ...), and range goes over a named variable's list, not inside another range. While the channels do not hold inbox, a text is kept and not used. The category, whether the type is required and the lane are the Template seed's. Notifications accepted from then on use the new text; items already written stay. A change that leaves the type as it is writes nothing.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key		path		string							true	"The type's key"
//	@Param			body	body		requests.PatchNotificationType	true	"The change"
//	@Success		200		{object}	handlers.EditedNotificationType
//	@Failure		400		{object}	apperrors.Problem	"validation.error (code not_editable: category, required, lane, sample_variables); notification_type.push_requires_inbox; notification_type.inbox_variant_required"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		409		{object}	apperrors.Problem	"notification_type.revision_conflict (params.revision: the type's now)"
//	@Failure		422		{object}	apperrors.Problem	"notification_type.required_email_locked; notification_type.email_template_missing; notification_type.unknown_variable (params.name, params.field); notification_type.inbox_variant_invalid (params.errors: field and code)"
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
	return h.edit(c, *params.Revision, params.DefaultChannels, inboxTextOf(params.Inbox))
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
//	@Description	The type's channels and inbox text as the revision had them, written as an operator's change: a new revision, under the rules of PATCH /notification_types/{key}. The body's revision is the type's own, as read: if the type was written since, nothing is written (409). The category, whether the type is required, the lane and the sample variables stay as they are now. A revision without an inbox text leaves the type's own in place, unused.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key			path		string								true	"The type's key"
//	@Param			revision	path		int									true	"The revision to restore"
//	@Param			body		body		requests.RestoreNotificationType	true	"The type's revision now"
//	@Success		200			{object}	handlers.EditedNotificationType
//	@Failure		400			{object}	apperrors.Problem	"validation.error"
//	@Failure		403			{object}	apperrors.Problem	"Forbidden"
//	@Failure		404			{object}	apperrors.Problem	"Not Found"
//	@Failure		409			{object}	apperrors.Problem	"notification_type.revision_conflict (params.revision: the type's now)"
//	@Failure		422			{object}	apperrors.Problem	"notification_type.required_email_locked; notification_type.email_template_missing; notification_type.unknown_variable (params.name, params.field); notification_type.inbox_variant_invalid (params.errors: field and code)"
//	@ID				restoreNotificationTypeRevision
//	@Security		keycloak
//	@Router			/notification_types/{key}/revisions/{revision}/restore [post]
func (h *notificationHandlerImpl) RestoreTypeRevision(c fiber.Ctx) error {
	var params requests.RestoreNotificationType
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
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
	return h.edit(c, *params.Revision, snapshot.DefaultChannels, snapshot.Inbox)
}

// PreviewInboxText godoc
//
//	@Summary		Preview a notification type's inbox text
//	@Description	Renders an inbox text, the type's own when none is given, with the variables or, without any, with the type's sample_variables. Nothing is written or sent. A text that does not render is answered by field, every field at once. The variables are at most 64 KB of JSON.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key		path		string					true	"The type's key"
//	@Param			body	body		requests.PreviewInbox	true	"The text and the variables, both optional"
//	@Success		200		{object}	handlers.InboxVariant
//	@Failure		400		{object}	apperrors.Problem	"validation.error; notification_type.inbox_variant_required: the type has no inbox text and none was given"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		422		{object}	apperrors.Problem	"notification_type.inbox_variant_invalid (params.errors: field, code and, for unknown_variable and not_allowed, name)"
//	@ID				previewNotificationTypeInbox
//	@Security		keycloak
//	@Router			/notification_types/{key}/inbox/preview [post]
func (h *notificationHandlerImpl) PreviewInboxText(c fiber.Ctx) error {
	var params requests.PreviewInbox
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if raw, err := json.Marshal(params.Variables); err != nil {
		return err
	} else if len(raw) > previewVariablesMax {
		return apperrors.ErrValidation.WithParams(map[string]interface{}{"errors": []validator.FieldError{
			{Field: "variables", Code: "max_length", Params: map[string]interface{}{"limit": strconv.Itoa(previewVariablesMax)}}}})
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
