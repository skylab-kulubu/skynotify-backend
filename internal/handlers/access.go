package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
)

// What the caller may do in SkyNotify, for a screen that never sees their
// token (e-skylab ADR-0059: the client does not read the access token, it asks
// the product). Every value comes from the function that guards the action:
// a route's Rule, DirectSender, retriesEverySend, approvalCaller, and
// middlewares.EntryOf. No rule is written a second time here. validate:"required"
// marks what is always present for the API document; nothing validates an answer.

// AccessTeam is a Team the caller's Team mail seat is for.
type AccessTeam struct {
	ID          uuid.UUID         `json:"id" validate:"required"`
	Path        string            `json:"path" validate:"required" example:"/UYELER/ARGE/WEBLAB"`
	Code        string            `json:"code" validate:"required" example:"WEBLAB"`
	DisplayName teams.DisplayName `json:"display_name" validate:"required"`
}

// AccessTeamSeat is a Leader's place in SkyNotify without skynotify:access.
type AccessTeamSeat struct {
	// The Teams core says they lead, in path order; never empty.
	Teams []AccessTeam `json:"teams" validate:"required"`
}

// AccessCan is what the caller may do. Every key is always present.
type AccessCan struct {
	// Read the templates, their versions and the notification types.
	TemplateRead bool `json:"template.read" validate:"required"`
	// Create, edit, publish, archive and restore templates.
	TemplateWrite bool `json:"template.write" validate:"required"`
	// Read the mailing lists and their recipients.
	ListRead bool `json:"list.read" validate:"required"`
	// Create, rename, archive and restore lists, add and remove recipients.
	ListWrite bool `json:"list.write" validate:"required"`
	// Read every send, its recipients and content, the summary and a person's mail history.
	SendRead bool `json:"send.read" validate:"required"`
	// Read who opened a sensitive send's content.
	SendReadContentViews bool `json:"send.read_content_views" validate:"required"`
	// Read who downloaded a CSV file.
	CSVDownloadRead bool `json:"csv_download.read" validate:"required"`
	// Read who sent a test mail.
	TestMailRead bool `json:"test_mail.read" validate:"required"`
	// Send to a mailing list or to Forms respondents without approval.
	SendToList bool `json:"send.to_list" validate:"required"`
	// Send to named people without approval, and send a test mail (POST /mail_tasks/test).
	SendToPeople bool `json:"send.to_people" validate:"required"`
	// Write drafts of a send, their own (PUT /mail_task_drafts/{id}).
	SendDraft bool `json:"send.draft" validate:"required"`
	// Pause, resume and cancel the sends they made themselves.
	SendControlOwn bool `json:"send.control_own" validate:"required"`
	// Pause, resume and cancel anyone's send.
	SendControlAny bool `json:"send.control_any" validate:"required"`
	// Retry the failures of the sends they made themselves.
	SendRetryOwn bool `json:"send.retry_own" validate:"required"`
	// Retry the failures of anyone's send.
	SendRetryAny bool `json:"send.retry_any" validate:"required"`
	// Retry the recipients the mail may already have reached.
	SendRetryUncertain bool `json:"send.retry_uncertain" validate:"required"`
	// Prepare a News send: preview, test mail, count.
	NewsPrepare bool `json:"news.prepare" validate:"required"`
	// Send a News record, also to who was missing from an earlier send of it.
	NewsSend bool `json:"news.send" validate:"required"`
	// Follow the approval requests they submitted.
	ApprovalReadOwn bool `json:"approval.read_own" validate:"required"`
	// Read everyone's approval requests.
	ApprovalReadAny bool `json:"approval.read_any" validate:"required"`
	// Submit a send to named people or to Forms respondents for approval.
	ApprovalSubmit bool `json:"approval.submit" validate:"required"`
	// Submit a send to a mailing list for approval.
	ApprovalSubmitToList bool `json:"approval.submit_to_list" validate:"required"`
	// Approve, return and reject requests.
	ApprovalDecide bool `json:"approval.decide" validate:"required"`
	// Read the suppression list.
	SuppressionRead bool `json:"suppression.read" validate:"required"`
	// Read the bounce rate and the repeated soft bounces.
	SuppressionReadBounces bool `json:"suppression.read_bounces" validate:"required"`
	// Read the reversed unsubscribes.
	SuppressionReadReactivations bool `json:"suppression.read_reactivations" validate:"required"`
	// Remove a bounced address from the list.
	SuppressionRemove bool `json:"suppression.remove" validate:"required"`
	// Reverse an unsubscribe at the person's request.
	SuppressionReactivate bool `json:"suppression.reactivate" validate:"required"`
}

// Access is the caller's own access.
type Access struct {
	// How they get in: roles (skynotify:access), team_seat (a Leader without it: Team mail only) or none.
	Entry middlewares.Entry `json:"entry" validate:"required" enums:"roles,team_seat,none"`
	Can   AccessCan         `json:"can" validate:"required"`
	// Set only when entry is team_seat. Null with entry roles says nothing about leading a Team: core is not asked then, GET /me/team_audiences lists those Teams.
	TeamSeat *AccessTeamSeat `json:"team_seat" validate:"required" extensions:"x-nullable"`
}

// AccessHandler serves the caller's own access.
type AccessHandler interface {
	Get(c fiber.Ctx) error
}

type accessHandlerImpl struct {
	leaders middlewares.TeamLeaders
}

// NewAccessHandler serves GET /v1/me/access; leaders is nil while Team mail is
// off, and then nobody has a seat.
func NewAccessHandler(leaders middlewares.TeamLeaders) AccessHandler {
	return &accessHandlerImpl{leaders: leaders}
}

// Get godoc
//
//	@Summary		What I may do in Notify
//	@Description	The caller's own access, for a client to decide which sections and buttons to show without reading the token. Each value is the answer of the function that guards the action itself; the action is still checked on every request, so this is a hint for the screen, not a permission. entry says how the caller gets in: roles (skynotify:access), team_seat (a Leader without it: Team mail to the Teams in team_seat, and their own requests) or none (every value false). A record's own state is not in it: *_own holds for the sends whose sent_by is the caller. When it cannot be known whether a caller without skynotify:access leads a Team, the answer is 503 team_mail.leadership_unavailable, never none. Only a person's own token issued for SkyNotify (aud skynotify) may call it; there is no parameter: nobody else's access can be asked. Served with Cache-Control: no-store.
//	@Tags			Yetkilerim
//	@Produce		json
//	@Success		200	{object}	handlers.Access
//	@Failure		401	{object}	apperrors.Problem	"server.unauthorized: no live token, one not issued for SkyNotify, or an account the access gate blocks"
//	@Failure		403	{object}	apperrors.Problem	"auth.person_required: a service's token"
//	@Failure		503	{object}	apperrors.Problem	"team_mail.leadership_unavailable (Retry-After): the caller has no skynotify:access and core did not say whether they lead a Team; server.service_unavailable: the token could not be checked (the realm's keys) or the account access gate could not be read"
//	@ID				getMyAccess
//	@Security		keycloak
//	@Router			/me/access [get]
func (h *accessHandlerImpl) Get(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	// First: it marks a Team mail seat, which approvalCallerOf reads.
	entry, led, err := middlewares.EntryOf(c, h.leaders)
	if err != nil {
		return err
	}
	caller, err := approvalCallerOf(c)
	if err != nil {
		return err
	}
	answer := Access{Entry: entry, Can: accessCan(c, entry, caller)}
	if entry == middlewares.EntryTeamSeat {
		seat := AccessTeamSeat{Teams: make([]AccessTeam, len(led))}
		for i, team := range led {
			seat.Teams[i] = AccessTeam{ID: team.ID, Path: team.Path, Code: team.Code, DisplayName: team.DisplayName}
		}
		answer.TeamSeat = &seat
	}
	return c.JSON(answer)
}

func accessCan(c fiber.Ctx, entry middlewares.Entry, caller approvalCaller) AccessCan {
	aList := uuid.Max // any list: the rule asks only whether the send names one
	return AccessCan{
		TemplateRead:                 ReadTemplates.allows(c),
		TemplateWrite:                WriteTemplates.allows(c),
		ListRead:                     ReadLists.allows(c),
		ListWrite:                    WriteLists.allows(c),
		SendRead:                     ReadSends.allows(c),
		SendReadContentViews:         ReadContentViews.allows(c),
		CSVDownloadRead:              ReadCSVDownloads.allows(c),
		TestMailRead:                 ReadTestMails.allows(c),
		SendToList:                   SendToLists.allows(c),
		SendToPeople:                 SendToPeople.allows(c),
		SendDraft:                    WriteDrafts.allows(c),
		SendControlOwn:               ControlOwnSends.allows(c),
		SendControlAny:               DirectSender(c),
		SendRetryOwn:                 RetryOwnSends.allows(c),
		SendRetryAny:                 retriesEverySend(c),
		SendRetryUncertain:           DecideApprovals.allows(c),
		NewsPrepare:                  PrepareNews.allows(c),
		NewsSend:                     DirectSender(c),
		ApprovalReadOwn:              entry != middlewares.EntryNone,
		ApprovalReadAny:              caller.seesEveryRequest(),
		ApprovalSubmit:               caller.mayRead(approvalSend{}) == nil,
		ApprovalSubmitToList:         caller.mayRead(approvalSend{mailListID: &aList}) == nil,
		ApprovalDecide:               DecideApprovals.allows(c),
		SuppressionRead:              ReadSuppressions.allows(c),
		SuppressionReadBounces:       ReadBounces.allows(c),
		SuppressionReadReactivations: ReadReactivations.allows(c),
		SuppressionRemove:            RemoveBounces.allows(c),
		SuppressionReactivate:        ReverseUnsubscribes.allows(c),
	}
}
