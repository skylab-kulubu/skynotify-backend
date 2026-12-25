package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// A decision is made on the revision its approver read, and a submitter may
// take a pending request back.

func onRevision(revision int) map[string]any { return map[string]any{"revision": revision} }

// changed refuses a decision made on an older revision than the request's.
func (w *approvalTimeWorld) changed(who string, id uuid.UUID, action string, body map[string]any, now int) {
	w.t.Helper()
	status, _, failure := w.act(who, id, action, body)
	if status != fiber.StatusConflict || failure.Code != "mail_approval.changed" || failure.Params["revision"] != float64(now) {
		w.t.Errorf("%s of revision %v = %d %+v, want 409 mail_approval.changed at %d", action, body["revision"], status, failure, now)
	}
}

func (w *approvalTimeWorld) resubmitted(id uuid.UUID, send map[string]any) approvalAnswer {
	w.t.Helper()
	status, answer, failure := w.act("elif", id, "resubmit", send)
	if status != fiber.StatusOK {
		w.t.Fatalf("resubmit = %d %+v", status, failure)
	}
	return answer
}

// The request was rejected and submitted again since it was read: nothing is
// approved, returned or rejected. Read again it is, and the history says on
// what; a decision that does not say is taken as before.
func TestADecisionOnAnOlderRevisionDecidesNothing(t *testing.T) {
	w := newApprovalTimeWorld(t)
	request := w.submit("elif", w.mailRequest())
	seen := request.Revision
	if status, answer, failure := w.act("yusuf", request.ID, "reject", map[string]any{"reason": "Tarih yanlış", "revision": seen}); status != fiber.StatusOK ||
		answer.LastEvent.Seen == nil || *answer.LastEvent.Seen != seen {
		t.Fatalf("reject = %d %+v %+v", status, answer.LastEvent, failure)
	}
	again := w.resubmitted(request.ID, w.mailRequest())
	if seen != 1 || again.Revision != 3 {
		t.Fatalf("revisions %d and %d, want 1 and 3", seen, again.Revision)
	}

	told := len(w.mail.of(w.resolved.ID))
	w.changed("fatih", request.ID, "approve", onRevision(seen), 3)
	w.changed("fatih", request.ID, "reject", map[string]any{"reason": "x", "revision": seen}, 3)
	w.changed("fatih", request.ID, "return", map[string]any{"revision": seen,
		"body_variables": map[string]any{"Subject": "Yeni konu", "Heading": "x", "BodyHtml": "<p>x</p>"}}, 3)
	w.want("refused", request.ID, "pending", "", "submitted,rejected,resubmitted")
	w.nothingSent("refused")
	if n := len(w.mail.of(w.resolved.ID)); n != told {
		t.Errorf("the submitter was told %d times of a refused decision", n-told)
	}

	answer := w.approve(request.ID, onRevision(again.Revision))
	if last := answer.LastEvent; len(answer.TaskIDs) != 1 || last.Seen == nil || *last.Seen != 3 {
		t.Errorf("approved on revision 3: sends %v, %+v", answer.TaskIDs, last)
	}

	unsaid := w.submit("elif", w.mailRequest())
	if answer := w.approve(unsaid.ID, nil); len(answer.TaskIDs) != 1 || answer.LastEvent.Seen != nil {
		t.Errorf("approved without a revision: sends %v, %+v", answer.TaskIDs, answer.LastEvent)
	}
}

// One approver reads a request, another approves it, its submitter changes it:
// the first one's decision is not the new version's, neither while it waits to
// be decided nor once the other approved it too.
func TestAnApprovalOfAVersionTheApproverDidNotRead(t *testing.T) {
	w := newApprovalTimeWorld(t)
	request := w.submit("elif", w.timed(w.groupRequest("email", "inbox"), time.Hour))
	seen := request.Revision
	w.approve(request.ID, onRevision(seen))
	next := w.resubmitted(request.ID, w.timed(with(w.groupRequest("email", "inbox"), map[string]any{
		"body_variables": map[string]any{"Subject": "İkinci sürüm", "Heading": "x", "BodyHtml": "<p>x</p>"}}), 2*time.Hour))

	w.changed("fatih", request.ID, "approve", onRevision(seen), next.Revision)
	const waiting = "submitted,approved,dropped,resubmitted"
	w.want("v2 pending", request.ID, "pending", "proposed", waiting)
	w.advance(time.Hour)
	if n := w.fire(); n != 0 {
		t.Fatalf("%d went out unapproved", n)
	}
	w.nothingSent("v2 pending")

	w.approve(request.ID, onRevision(next.Revision))
	w.changed("fatih", request.ID, "approve", onRevision(seen), next.Revision+1)
	// Who read v2 agrees with what is decided already.
	if status, _, failure := w.act("fatih", request.ID, "approve", onRevision(next.Revision)); status != fiber.StatusOK {
		t.Errorf("approving what is approved = %d %+v", status, failure)
	}
	w.want("v2 approved", request.ID, "approved", "scheduled", waiting+",approved")
	w.advance(time.Hour)
	if n := w.fire(); n != 1 {
		t.Fatalf("%d went out", n)
	}
	if sent := w.mail.of(w.freeBasic.ID); len(sent) != 1 || sent[0].variables["Subject"] != "İkinci sürüm" {
		t.Errorf("sent %+v, want the second version once", sent)
	}
}

// The submitter decides on the edit they read: one returned after they
// declined it and submitted again, still open in another tab as the old one, is neither accepted nor declined.
func TestAnEditTheSubmitterDidNotReadIsNotAccepted(t *testing.T) {
	w := newApprovalTimeWorld(t)
	returned := func(id uuid.UUID, subject string) approvalAnswer {
		t.Helper()
		status, answer, failure := w.act("yusuf", id, "return", map[string]any{
			"body_variables": map[string]any{"Subject": subject, "Heading": "x", "BodyHtml": "<p>x</p>"}})
		if status != fiber.StatusOK {
			t.Fatalf("return = %d %+v", status, failure)
		}
		return answer
	}
	twice := func() (first, second approvalAnswer) {
		t.Helper()
		first = returned(w.submit("elif", w.mailRequest()).ID, "İlk düzenleme")
		if status, answer, failure := w.act("elif", first.ID, "decline", nil); status != fiber.StatusOK || answer.LastEvent.Seen != nil {
			t.Fatalf("decline without a revision = %d %+v %+v", status, answer.LastEvent, failure)
		}
		w.resubmitted(first.ID, w.mailRequest())
		return first, returned(first.ID, "İkinci düzenleme")
	}

	first, second := twice()
	w.changed("elif", first.ID, "accept", onRevision(first.Revision), second.Revision)
	w.changed("elif", first.ID, "decline", onRevision(first.Revision), second.Revision)
	if _, now := w.get("elif", first.ID); now.State != "returned" || now.Revision != second.Revision {
		t.Fatalf("after a refused decision it is %s at %d", now.State, now.Revision)
	}
	w.nothingSent("refused")
	status, accepted, failure := w.act("elif", first.ID, "accept", onRevision(second.Revision))
	if status != fiber.StatusOK || accepted.State != "approved" || accepted.LastEvent.Seen == nil || *accepted.LastEvent.Seen != second.Revision {
		t.Fatalf("accept = %d %s %+v %+v", status, accepted.State, accepted.LastEvent, failure)
	}
	if sent := w.mail.of(w.freeBasic.ID); len(sent) != 1 || sent[0].variables["Subject"] != "İkinci düzenleme" {
		t.Errorf("sent %+v, want the edit that was accepted once", sent)
	}

	_, other := twice()
	status, declined, failure := w.act("elif", other.ID, "decline", onRevision(other.Revision))
	if status != fiber.StatusOK || declined.State != "declined" || declined.LastEvent.Seen == nil || *declined.LastEvent.Seen != other.Revision {
		t.Errorf("decline = %d %s %+v %+v", status, declined.State, declined.LastEvent, failure)
	}
}

// A resubmission at the very moment of an approval: whichever is first, the
// version the approver did not read is not approved.
func TestAnApprovalAtTheMomentOfAResubmission(t *testing.T) {
	w := newApprovalTimeWorld(t)
	t.Run("while the approval asks core", func(t *testing.T) {
		request := w.submit("elif", w.mailRequest())
		w.verdicts.asked = func() {
			if status, _, failure := w.act("yusuf", request.ID, "reject", map[string]any{"reason": "Yanlış"}); status != fiber.StatusOK {
				t.Errorf("reject = %d %+v", status, failure)
			}
			w.resubmitted(request.ID, w.mailRequest())
		}
		w.changed("fatih", request.ID, "approve", onRevision(request.Revision), 3)
		w.want("after", request.ID, "pending", "", "submitted,rejected,resubmitted")
		w.nothingSent("after")
	})
	t.Run("at once", func(t *testing.T) {
		for range 8 {
			request := w.submit("elif", w.timed(w.mailRequest(), time.Hour))
			w.approve(request.ID, onRevision(request.Revision))
			var both sync.WaitGroup
			both.Go(func() {
				for {
					status, _, failure := w.act("elif", request.ID, "resubmit", w.timed(w.mailRequest(), 2*time.Hour))
					if status == fiber.StatusOK {
						return
					}
					if failure.Code != "mail_approval.busy" {
						t.Errorf("resubmit = %d %+v", status, failure)
						return
					}
				}
			})
			both.Go(func() {
				status, _, failure := w.act("fatih", request.ID, "approve", onRevision(request.Revision))
				if status != fiber.StatusOK && failure.Code != "mail_approval.changed" && failure.Code != "mail_approval.busy" {
					t.Errorf("approve = %d %+v", status, failure)
				}
			})
			both.Wait()
			w.want("after both", request.ID, "pending", "proposed", "submitted,approved,dropped,resubmitted")
		}
		w.nothingSent("after both")
	})
}

// The submitter takes their own pending request back: nobody is mailed, the
// approvers' items go, no one decides it any more, and it can be submitted
// again.
func TestASubmitterWithdrawsAPendingRequest(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	request := w.submit("elif", w.listSend())
	w.wantInbox("submitted", fatih, waitingItem(request.ID))
	asked := len(w.mail.of(w.requested.ID))
	refused := func(who string, id uuid.UUID, action string, body any, want int, code string) {
		t.Helper()
		if status, _, failure := w.act(who, id, action, body); status != want || failure.Code != code {
			t.Errorf("%s by %s = %d %+v, want %d %s", action, who, status, failure, want, code)
		}
	}
	refused("uye", request.ID, "withdraw", nil, 404, "server.not_found")
	refused("dk", request.ID, "withdraw", nil, 403, "mail_approval.not_submitter")
	refused("yusuf", request.ID, "withdraw", nil, 403, "mail_approval.not_submitter")

	for range 2 {
		status, answer, failure := w.act("elif", request.ID, "withdraw", nil)
		if status != fiber.StatusOK || answer.State != "withdrawn" || answer.kinds() != "submitted,withdrawn" || answer.Notification != nil {
			t.Fatalf("withdraw = %d %s %s %+v %+v", status, answer.State, answer.kinds(), answer.Notification, failure)
		}
		if actor := answer.LastEvent.Actor; actor == nil || actor.Sub != elif.sub {
			t.Errorf("recorded as %+v", answer.LastEvent)
		}
	}
	for _, approver := range []approvalPerson{fatih, yusuf, addressless} {
		w.wantInbox("withdrawn", approver)
	}
	refused("yusuf", request.ID, "approve", nil, 409, "mail_approval.state_conflict")
	refused("yusuf", request.ID, "reject", map[string]any{"reason": "x"}, 409, "mail_approval.state_conflict")
	w.advance(8 * 24 * time.Hour)
	if _, err := w.handler.ExpireDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	var listed []approvalAnswer
	if status, raw := w.call("yusuf", fiber.MethodGet, "/v1/mail_approvals?state=withdrawn", nil, &listed); status != fiber.StatusOK || len(listed) != 1 || listed[0].State != "withdrawn" || listed[0].Revision != 2 {
		t.Errorf("the list = %d %s", status, raw)
	}
	if requested, resolved := len(w.mail.of(w.requested.ID)), len(w.mail.of(w.resolved.ID)); requested != asked || resolved != 0 {
		t.Errorf("%d approval-requested and %d approval-resolved mails, want %d and none", requested, resolved, asked)
	}

	status, answer, failure := w.act("elif", request.ID, "resubmit", w.listSend())
	if status != fiber.StatusOK || answer.State != "pending" || answer.kinds() != "submitted,withdrawn,resubmitted" {
		t.Fatalf("resubmit = %d %s %+v", status, answer.kinds(), failure)
	}
	if n := len(w.mail.of(w.requested.ID)); n != 2*asked {
		t.Errorf("%d approval-requested mails after the resubmission, want %d", n, 2*asked)
	}

	// Decided, or with the submitter, it is not withdrawn.
	if status, _, failure := w.act("yusuf", request.ID, "return", map[string]any{"body_variables": with(w.listSend()["body_variables"].(map[string]any), map[string]any{"Heading": "Başka"})}); status != fiber.StatusOK {
		t.Fatalf("return = %d %+v", status, failure)
	}
	refused("elif", request.ID, "withdraw", nil, 409, "mail_approval.state_conflict")
	if status, _, failure := w.act("elif", request.ID, "accept", nil); status != fiber.StatusOK {
		t.Fatalf("accept = %d %+v", status, failure)
	}
	refused("elif", request.ID, "withdraw", nil, 409, "mail_approval.state_conflict")
}
