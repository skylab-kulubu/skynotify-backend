package mailer

import (
	"errors"
	"strings"
)

// A failed queue row's class (mail_queue.failure_class, docs/delivery-failures.md):
// why it did not go out, so that a send's report can tell the relay's refusal
// of an address from a failure worth trying again, and from a mail that may
// have gone out. Every path that writes a row failed writes its class; a row
// failed by an image from before the column has none, and reads its class
// from its error (mail_failure_class(), failureClassOf).
const (
	// FailureTransient: the relay, Graph or core did not take the mail now
	// (a 4xx, a 5xx about the sender or the account, a connection dropped
	// before the mail was handed over, throttling past its pauses) and the automatic attempts ran out. Trying
	// again later may send it: the one class "retry the failed" requeues.
	FailureTransient = "transient"
	// FailurePermanent: the same mail would be refused again (the relay's 5xx
	// about the recipient's address, an address that cannot be parsed, a mail
	// over Graph's limit), or a reason no rule knows (in doubt, never tried
	// again).
	FailurePermanent = "permanent"
	// FailureSuppressed: the address is suppressed (a hard bounce, a
	// complaint, an operator's entry): never sent.
	FailureSuppressed = "suppressed"
	// FailurePreference: the person said no: a category turned off in core,
	// an inactive or ambiguous account, the address left the duyuru stream,
	// no contact consent the mail needs. Never sent.
	FailurePreference = "preference"
	// FailureSamePerson: the send mails the person at another of their
	// addresses (one_mail_a_person.go). Never sent.
	FailureSamePerson = "same_person"
	// FailureReserved: an address in a domain reserved for examples and
	// tests (reservedDomainError). Never sent.
	FailureReserved = "reserved"
	// FailureRender: the recipient's mail did not render. Never sent.
	FailureRender = "render"
	// FailureCancelled: the send was cancelled while the row was pending.
	FailureCancelled = "cancelled"
	// FailureUncertain: a bulk row whose send began (send_started_at) and
	// whose process went away before writing the outcome, whose send panicked
	// (errSendPanicked), or whose answer was lost after the mail was handed
	// over (lostAnswerError): the mail may have gone out. Never sent again on
	// its own (docs/delivery-failures.md).
	FailureUncertain = "uncertain"
)

// FailureClasses are the classes in the order a report lists them.
var FailureClasses = []string{
	FailureTransient, FailurePermanent, FailureSuppressed, FailurePreference, FailureSamePerson,
	FailureReserved, FailureRender, FailureCancelled, FailureUncertain,
}

// uncertainLeaseExpiredError is the error ResetDeadJobs writes on a row it
// makes uncertain.
const uncertainLeaseExpiredError = "uncertain: lease_expired"

// sendFailureClass is the class of a send that failed for good at the relay
// or at Graph (recordSendFailure): permanent when the sender said so
// (permanentError: smtpFailure and graphFailure decide, by one rule each),
// transient when the attempts ran out on anything else.
func sendFailureClass(err error) string {
	var permanent permanentError
	if errors.As(err, &permanent) {
		return FailurePermanent
	}
	return FailureTransient
}

// SendFailedPrefix starts the error of an attempt that ended without the
// relay's or Graph's answer. Mostly nothing went out, so its class is
// transient and it is tried again. When the answer is what was lost, a bulk
// row is uncertain (lostAnswerError) and a system row is tried again. A News
// record's row that failed so is never given to another send
// (ReleaseNewsFailedRows).
const SendFailedPrefix = "send failed:"

// failureClassOf is the class of a row failed with reason, as
// mail_failure_class() reads it in SQL (20261226020000): the fixed reasons
// SkyNotify writes, then the prefixes of the relay's and Graph's replies. A
// reason no rule knows is permanent, so that what nobody understood is never
// tried again. The two must agree (TestFailureClassOfMatchesSQL).
func failureClassOf(reason string) string {
	switch reason {
	case "cancelled":
		return FailureCancelled
	case unsubscribedError, noPromotionalConsentError, noAnnouncementConsentError,
		preferenceErrorPrefix + "opted_out", preferenceErrorPrefix + "inactive", preferenceErrorPrefix + "ambiguous":
		return FailurePreference
	case samePersonError:
		return FailureSamePerson
	case preferenceUndecidedError, consentUndecidedError:
		return FailureTransient
	}
	switch {
	case strings.HasPrefix(reason, "uncertain:"):
		return FailureUncertain
	case strings.HasPrefix(reason, "reserved_domain:"):
		return FailureReserved
	case strings.HasPrefix(reason, suppressedErrorPrefix):
		return FailureSuppressed
	case strings.HasPrefix(reason, "render "):
		return FailureRender
	case strings.HasPrefix(reason, "smtp_deferred:"), strings.HasPrefix(reason, "graph_deferred:"),
		strings.HasPrefix(reason, SendFailedPrefix), strings.HasPrefix(reason, "dial failed:"):
		return FailureTransient
	}
	return FailurePermanent
}
