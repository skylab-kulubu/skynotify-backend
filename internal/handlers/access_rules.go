package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
)

// Rule is what a guarded action asks of the caller's roles: any one of these.
// A route's guard and the caller's own answer (GET /v1/me/access) read the
// same Rule: to change who may do something, change it here.
// TestAccessAgreesWithTheRoutes and TestAccessAgreesOnARecord hold each value
// of the answer against one route it stands for; another route of the same
// action is held by its guard naming the same Rule, not by a test.
type Rule []string

// Allows says roles satisfy the rule: the guard's own test
// (middlewares.RequireAnyPermission).
func (r Rule) Allows(roles []string) bool { return middlewares.HoldsAny(roles, r...) }

// allows is Allows for the request's caller.
func (r Rule) allows(c fiber.Ctx) bool { return r.Allows(contentCallerOf(c).roles) }

// Who reads the sends (MailsReadRole) also reads what they are made of and
// whom they skip, and writes none of it (registerTemplateRoutes in main.go).
var (
	ReadTemplates  = Rule{templatesReadRole, MailsReadRole}
	WriteTemplates = Rule{"skynotify:templates:write"}

	ReadLists  = Rule{listsReadRole, MailsReadRole}
	WriteLists = Rule{"skynotify:lists:write"}

	// The sends, their recipients and content, and a person's mail history.
	ReadSends = Rule{MailsReadRole}
	// Who downloaded a CSV file.
	ReadCSVDownloads = Rule{AuditReadRole}
	// Who sent a test mail.
	ReadTestMails = Rule{AuditReadRole}
	// Who opened a sensitive send's content.
	ReadContentViews = Rule{AuditReadRole}
	// A direct send to a list or to Forms respondents, and to named people (a
	// test mail as well).
	SendToLists  = Rule{mailsWriteRole}
	SendToPeople = Rule{mailsSendRole, mailsWriteRole}
	// Writing a draft of a send, their own: whoever may send it, or submit it
	// for approval. Reading and deleting their own takes no role, so that a
	// person who lost one still gets at what they wrote.
	WriteDrafts = Rule{mailsWriteRole, mailsSendRole, templatesReadRole}
	// Pause, resume and cancel: their own sends; every send takes DirectSender.
	ControlOwnSends = Rule{mailsWriteRole}
	// Retrying failures: their own sends; every send takes retriesEverySend.
	RetryOwnSends = Rule{mailsWriteRole, MailApproverRole}

	// A News send's preview, test mail and count; sending it, to its
	// audience or to who was missing from it, takes DirectSender.
	PrepareNews = Rule{mailsWriteRole}

	// Deciding the requests of Mail onayı, and putting back recipients the
	// mail may already have reached.
	DecideApprovals = Rule{MailApproverRole}

	ReadSuppressions    = Rule{SuppressionsManageRole, UnsubscribesReactivateRole, MailsReadRole}
	ReadBounces         = Rule{SuppressionsManageRole, MailsReadRole}
	ReadReactivations   = Rule{UnsubscribesReactivateRole, MailsReadRole}
	RemoveBounces       = Rule{SuppressionsManageRole}
	ReverseUnsubscribes = Rule{UnsubscribesReactivateRole}
)

// retriesEverySend says the caller retries the failures of any send, not only
// of their own: an approver or a direct sender.
func retriesEverySend(c fiber.Ctx) bool {
	return DecideApprovals.allows(c) || DirectSender(c)
}
