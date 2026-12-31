# Delivery failures: classes and uncertain rows

A failed queue row (`mail_queue.status =
'failed'`) says why it did not go out in `mail_queue.failure_class`, so that a
send's report can tell a refused address from a failure worth trying again, and
both from a mail that may have gone out.

## Classes

| Class | What happened | Written by | Retryable ([below](#retrying-a-sends-failures)) |
|---|---|---|---|
| `transient` | The relay, Graph or core did not take the mail now and the five automatic attempts ran out: a 4xx, a 5xx about the sender, the account or the relay's policy (`smtp_deferred:`), a Graph refusal other than the two below (`graph_deferred:`, 429/503 included), a connection that was not made or dropped before the mail was handed over, no token (`send failed:`, `dial failed:`), core never answering about a preference or a consent (`preference: unavailable`, `consent: unavailable`). | `recordSendFailure`; the bulk preference and consent checks | **Yes** |
| `permanent` | The same mail would be refused again: the relay's 5xx about the recipient's address (`smtp_rejected:`, `smtpReply.permanent`), Graph's `400 ErrorInvalidRecipients` or `413` (`graph_rejected:`), an address that cannot be parsed (`invalid_recipient:`), a channel this image cannot send, a team category that is gone, a duyuru mail without an unsubscribe link, a row a restore closed (`restore: gönderilmedi`). Also any reason no rule knows. | `recordSendFailure` (`permanentError`); the checks; `queue-close-restored` | No |
| `suppressed` | The address is suppressed (a hard bounce, a complaint, an operator's entry). | queueing (`renderAndQueue`); a retry, for an address suppressed since the row failed | No |
| `preference` | The person said no: a category turned off in core, an inactive or ambiguous account, the address left the duyuru stream, no promotional or announcement consent. | queueing; the dispatcher's checks | No |
| `same_person` | The send mails the same person at another of their addresses (a form's respondent, `suppressed: same_person`). | the dispatcher (`one_mail_a_person.go`) | No |
| `reserved` | An address in a domain reserved for examples and tests (RFC 2606/6761). | queueing | No |
| `render` | The recipient's mail did not render (a template that slices an empty name, or cuts one inside a letter: `slice` counts bytes). | queueing | No |
| `cancelled` | The send was cancelled while the row was pending or taken. | cancel; the reaper's sweep | No |
| `uncertain` | A bulk row whose send began and whose process went away before writing the outcome, whose mail was handed over and [never answered for](#a-lost-answer) (`send failed:`), or whose send [panicked](#a-panic) (`send failed: internal error`): the mail may have gone out. See below. | the lease reaper (`ResetDeadJobs`); `recordSendFailure` for a lost answer or a panic | Only by hand, with `include_uncertain` and the role that oversees every send (`skynotify:mails:approve`) |

Which SMTP replies and Graph statuses are permanent is decided in one place
each: `smtpReply.permanent` (`internal/mailer/smtp_refusal.go`) and
`graphFailure` (`internal/mailer/graph.go`). A refusal they call permanent comes
back as `permanentError` and is written `permanent` at once; anything else is
tried again and written `transient` when the attempts run out. A throttling
reply holds the bulk lane and costs the row no attempt (`bulk_guard.go`); a row
throttled past `maxRowThrottles` is retried like any failure, so it too ends
`transient`.

Cancelled, suppressed, preference, same_person and reserved rows are skipped, not failed:
they never make a send read failed (`mail_task_status()`, unchanged). An
`uncertain` row does, as its error (`uncertain: lease_expired` or
`send failed: …`) is none of the skipped reasons: the sender sees the send needs a look.

### A lost answer

A send can end without the relay's or Graph's answer. What happened to the
request tells the two cases apart, never the error's text:

- **Not handed over:** no token, no connection, TLS that did not come up, or
  the request (SMTP: anything before the mail's last line) cut while it was
  written. Nothing went out: tried again.
- **Handed over, no answer:** Graph had the whole request, as the HTTP client's
  own trace says (`internal/mailer/lost_answer.go`), or the relay the mail's
  last line, and the connection dropped or the send's time ran out. The mail may
  have gone out. A bulk row is not tried again: `uncertain`, at once. A system
  row is, as a second login code is better than none. In doubt (the send's time
  ran out before the client knew whether the writing ended) the request counts
  as handed over. Without a time-out, only a request the client wrote whole
  does: one that failed on a dead HTTP/2 connection is tried again.

An answer that says "not now" (429, 5xx, a 4xx reply) is an answer: tried again.
Uncertain rows count in the send's failure rate, so an outage pauses a list
after the first ones instead of leaving all of it uncertain.

### A panic

A panic does not end the process, or the login codes would stop with it. It is
logged with its stack (`event=mailer_panic`, `job_id` for a row), never with
its value, which may name a person, and counted
(`skynotify_panics_total{during}`).

- While a row is sent: the attempt failed, `send failed: internal error`. A
  system row is tried again like after any failure. A bulk row may have reached
  the relay, so it is not tried again: `uncertain`, at once. Enough of them
  pause the send, as other failures do.
- While the bulk rows are taken: none is, and the system lane goes on. The rows
  the turn had claimed, one of which is at fault, are due again 15 minutes
  later, a minute apart (`event=mailer_rows_postponed`, `job_ids`), and the next
  turn takes the ones behind them.
- While the next rows are read, about whom core is asked too: the row is left
  out (at most ten a round, then no more are read), and the question goes.
- While core is asked about preferences or consents: as when core does not
  answer. The rows wait and core is asked again half a minute later.

A send whose every recipient was skipped reached nobody, so its `status` is
`failed`; but nobody was tried and there is nothing to look at. The send list
and the counts keep it apart (`mail_task_list_status()`): `?status=failed` and
`send_counts.failed` leave it out, `?status=skipped` and `send_counts.skipped`
hold it. One cancelled before any mail went out is under `cancelled` instead,
and one that wrote inbox items under `sent`. `recipient_counts.skipped` is how many of a send's `failed` recipients
were skipped (`reserved` among them), and a send's recipients are filtered the
same way: `?status=skipped`, and `?status=not_reached` for the mail that was
tried and did not reach (the other failed rows and the returned mail).

### Rows failed before the column

A row failed by an image from before 20261202190000 has no class. Reports read
it with `mail_failure_class(error)`, an `IMMUTABLE` SQL function that maps the
error's fixed reasons and prefixes as the table above does. A reason it does not
know is `permanent`: what nobody understood is never tried again. There is no
backfill. `failureClassOf` in `internal/mailer/failure_class.go` reads reasons
the same way, and a test holds the two together.

## Uncertain rows

A row whose process went away goes back to `pending` when its lease runs out
(`MAIL_QUEUE_LEASE`, 10 minutes) and is sent again. For a login code that is
right. For a bulk send (a list, a news send) a second copy to hundreds of
people is worse than a missing one, so a bulk row whose send began is not sent
again on its own when its lease runs out. That is all this promises: a manual
retry of uncertain rows can still send a mail twice.

- Each claim of a bulk row starts with no send start: taking it clears
  `send_started_at` (`ProcessBulkQueueItems`), so a stamp left by an earlier
  claim or another image never makes a row uncertain before its own send
  begins.

- Right before the relay is dialled (SMTP, XOAUTH2) or Graph is asked, the
  worker stamps `send_started_at` on the row, fenced by its claim (one
  `UPDATE`, `StampMailQueueSendStarted`). If the claim is gone, nothing is sent.
- When a bulk row's lease runs out with `send_started_at` set, the reaper writes
  it `failed`, `failure_class = 'uncertain'`, `error = 'uncertain:
  lease_expired'`, and leaves it there. A bulk row without the stamp (taken, but
  its send never began) goes back to `pending` as before. The system lane is
  unchanged.
- A retry (`RescheduleMailQueueItem`) and a throttled put-back clear the stamp:
  the relay refused the mail or never had it, so nothing went out.
- A mail handed over and [never answered for](#a-lost-answer) makes its row
  uncertain at once, with no lease to wait for.
- The uncertain row keeps the claim that began its send. If that process was
  only slow, its late `sent` still lands (`SetMailQueueItemSent`) and the row is
  sent; its late refusal for good lands too (`SetMailQueueItemFailed`), with its
  class (a 5xx about the address: `permanent`, and the address is suppressed as
  for any such refusal). A late reply worth a retry does not: the row stays
  uncertain.
- A send cut off by a shutdown before the relay took the connection (the dial,
  STARTTLS or AUTH: not even `MAIL FROM` went out) is given back at once,
  pending, its stamp cleared (`ReleaseMailQueueItem`). Cut off later, it is
  uncertain ([`health-and-shutdown.md`](health-and-shutdown.md)).

During a start-first deploy the previous image's reaper does not know the stamp
and may still put such a row back to `pending`; that is the behaviour of before,
for the minutes the two images overlap.

## API

- `GET /v1/mail_tasks/{id}` adds `failures` (one count per class, every class
  present) and `uncertain` (the same as `failures.uncertain`). Counts only;
  `skynotify:mails:read`.
- `GET /v1/mail_tasks/{id}/queue` adds `failure_class` to each row: the row's
  class when it is failed, `null` otherwise. Who may read the rows is unchanged
  (`skynotify:mails:read`, [ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)).

The log line of a row given up on carries `failure_class`; the reaper logs the
rows it made uncertain with `event=mail_rows_uncertain` and their count.
Prometheus counters are not part of this yet.

## Retrying a send's failures

`POST /v1/mail_tasks/{id}/retry-failed`, body `{"include_uncertain": false}`
(optional; an empty body is the same).

**What goes back.** The send's failed bulk rows (`priority <= 0`) of class
`transient` (a row from before the column by `mail_failure_class(error)`), and
with `include_uncertain` its `uncertain` rows too. A row goes back to
`pending` with `attempts = 0` (five automatic attempts again), `throttles =
0`, `next_attempt_at = now()` (parked at `2999-01-01` while the send is
paused, so it goes once resumed), `error` and `failure_class` cleared, the
error kept in `last_failure`, `manual_retries + 1`, and the claim and
`send_started_at` of the attempt that failed it cleared. An uncertain row's
late outcome from its first process then no longer lands on it (fenced by the
claim): what it sends may be a second copy, which
whoever asked for `include_uncertain` accepted.

**What never goes back,** whatever is asked: `permanent`, `suppressed`,
`preference`, `same_person`, `reserved`, `render`, `cancelled`. Nor a row:

- put back by hand 3 times (`manual_retries`, a `CHECK` holds it at 3):
  `left.exhausted`;
- whose mail Account erasure emptied (address or subject `''`):
  `left.content_gone`;
- that carried a Mail attachment: the file is emptied when the row fails
  (`mail_queue_drop_attachment_content`, every failed row, transient and
  uncertain included), so it would go without it: `left.attachment_gone`. The
  trigger is unchanged; such a mail is the service's to send again;
- whose address was suppressed since it failed. A transient one is counted
  in `left.suppressed`, and written `suppressed` (`error` the suppression's,
  as queueing writes it, `last_failure` the one before) only by a retry that
  put other rows back. An uncertain one is never rewritten: its first send
  may still answer on its claim (a late sent or refusal), so it stays
  `uncertain` and is counted in `left.uncertain`. The dispatcher does not
  read the suppression list; queueing and this are where it applies.

A row put back goes through the dispatcher's checks again as it is taken:
the bulk preference check, contact consents and unsubscribes (SKYNOTIFY_BULK_PREFERENCE,
consent_gate.go, unsubscribe.go). A News send's row keeps its `source_ref`, so
the once-per-mailbox index sees the same row. Two things take it: a cancel, and
a later send of the record ("Eksik kalanlara gönder" included), which takes it
from a transient failure no retry can put back any more: its send was
cancelled, or queued more than 7 days ago. The person then gets the record from
that send, so a row it was taken from is never put back. No later send takes it
from an uncertain row, from one failed with `send failed:` (the relay's or
Graph's answer was lost, the mail may have been taken), or from a transient one
put back by hand after either. A cancel goes by the same rule: a row waiting for
another attempt after one of them keeps its `source_ref`.

**The answer.** `200 {requeued, left, round, paused}`. `left` counts every
failed row the retry left once: by class, except the retried classes' rows it
could not put back, counted by why (`content_gone`, `attachment_gone`,
`exhausted`, in that order); `uncertain` counts the uncertain rows not asked
for. `round` is `mail_tasks.retry_rounds`. Refusals (problem+json):

| Status | Code | When |
|---|---|---|
| 403 | `server.forbidden` | Neither the send's sender (with `skynotify:mails:write`) nor who oversees every send (`skynotify:mails:approve`, or a direct sender: a person with `skynotify:mails:write` and `skynotify:mails:send`) |
| 403 | `mail_task.retry_uncertain_forbidden` | `include_uncertain` without `skynotify:mails:approve` |
| 409 | `mail_task.not_bulk` | A single mail (the system lane) |
| 409 | `mail_task.cancelled` | The send was cancelled |
| 409 | `mail_task.content_cleared` | The content sweep emptied (or once masked) the send's content |
| 409 | `mail_task.retry_window_passed` | Queued more than 7 days ago |
| 409 | `mail_task.nothing_to_retry` | No row could go back; `params.left` says why. Nothing is written |

**Once a send.** The handler locks the send's row (`FOR UPDATE`) for its
whole transaction. A second retry at the same time waits, then finds the rows
pending and answers `nothing_to_retry`: one round, one event, each row
`manual_retries + 1` once. A cancel and the content sweep (`SKIP LOCKED`)
take the same lock.

**The round.** A retry that put something back adds a round
(`retry_rounds + 1`), sets the send's failure rate afresh (`send_failures =
0`, as a resume: otherwise the failures it put back would pause it again at
once) and writes `mail_task_events` `retry_requested` with who asked, `count`
the rows put back, `reason` `with_uncertain` when the uncertain rows were
asked for. `GET /v1/mail_tasks/{id}/events` shows it (`counts.requeued`). The
engine's own event (`mail_engine_events`, `retry_requested`) is not written
yet.

**Reading it.** `GET /v1/mail_tasks/{id}` adds `retryable` (the rows a retry
would put back now, uncertain ones not counted), `retryable_uncertain` (the
uncertain rows `include_uncertain` would add, by the same rules: so a send
left with uncertain rows alone still shows the approver something to retry)
and `retry_rounds`. Both counts are 0 when the send would be refused. `GET /v1/mail_tasks/{id}/queue` adds each row's
`last_failure` and `manual_retries`.

Migration `20261203120000` (expand only): `mail_queue.manual_retries`,
`mail_queue.last_failure`, `mail_tasks.retry_rounds`, the events' `kind` and
`reason` checks widened. Its down drops the columns and leaves the checks
wide, so a `retry_requested` event written meanwhile can still be changed
(Account erasure replaces its actor).
