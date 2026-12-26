# Template and mailing-list lifecycle

SkyNotify retains durable templates, internal mailing lists and historical mail
delivery records. Operator-facing delete commands archive these records; they do
not physically remove them.

## API contract

- `DELETE /v1/templates/{id}` archives a template and returns `204`. Repeating
  the command for the same template is safe and leaves the original archive
  time and actor unchanged.
- `POST /v1/templates/{id}/restore` restores a template and returns the
  restored record. Repeating the command is safe.
- `DELETE /v1/mailing_lists/{id}` and
  `POST /v1/mailing_lists/{id}/restore` provide the same lifecycle for an
  internal mailing list. Keycloak groups are read-only list sources and are not
  archived by these routes.
- Normal item reads, updates, recipient reads and list queries exclude archived
  records. Management list queries accept `lifecycle=current|inactive|all`;
  the default is `current`.
- Restore commands use the existing template/list write permission. A database
  uniqueness conflict is returned as `409 Conflict`; archived records do not
  release an existing unique key for reuse.

Archive metadata is recorded as `archived_at` and `archived_by`. The actor is
the authenticated Keycloak subject when available.

## Mail template versions

From the release that adds `template_versions`, every write through the API
that changes what a version holds — the name, the subject, a source, which
source is main, the rendered HTML or plain text — records a Mail template
version, and versions are never deleted. A write that changes none of these (a
repeated seed, an identical save) records none. The migration gives every
template that exists then one published first version from its row. Names
joined the versions later (migration `20260923230000`): the versions that
existed then carry the name their template had at that moment, and from then
on renaming a template — in the old panel, or through a draft's `name` — is a
version like any other change.

The template row is a copy of the published version, and
`published_version_id` names it. Archiving and restoring a template changes
only the row; its versions stay readable through
`GET /v1/templates/{id}/versions` whether it is archived or not.

Drafts are versions too. Saving a draft
(`POST /v1/templates/{id}/drafts`) and restoring a version
(`POST /v1/templates/{id}/versions/{versionId}/restore`) each record a new,
unpublished version; publishing one
(`POST /v1/templates/{id}/versions/{versionId}/publish`) marks it published
and copies it onto the row. An operator's newest version of a template, while
unpublished, is their draft in progress; their earlier drafts stay in the
history, superseded, and so does a draft nobody publishes. Discarding a draft
(`POST /v1/templates/{id}/versions/{versionId}/discard`) sets its
`discarded_at`: it stays in the history, readable and restorable, but it is
nobody's draft in progress and is never published. Drafts are not the
ephemeral "expired drafts" [ADR 0042](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0042-durable-domain-records-are-archived-not-deleted.md) has hard-deleted:
a Mail template draft is part of the template's history ([ADR 0046](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0046-mail-templates-have-three-authoring-modes-one-main-source-and-versions.md)), and no
version is deleted. Like any other update, saving, restoring or publishing a
version of an archived template answers `404` until the template is
un-archived with `POST /v1/templates/{id}/restore`.

During the deploy, the migration runs before the new binary takes over, and
the old binary keeps writing rows without versions in between. A template
written in that window has no version for that write: its row, which is what
is sent, differs from the version marked current until the template's next
write, which records the row as it then is.

## Template seed

The Template seed writes the Mail templates kept in skynotify-frontend's
`emails/` by key, through `PUT /v1/templates/by-key/{key}`. It and SkyNotify's
editor both write templates, and neither silently overwrites the other
([ADR 0047](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0047-repo-and-skymail-both-write-mail-templates-no-silent-overwrite.md)). The seed writes everything it sends — the subject too — as a
Template seed version, published at once; `react_email_content` holding a JSX
source makes that source the version's JSX Main source (the seed's older
pointer comment is no source, and its body is then the HTML Main source).

Unless the request says `?force=true`, a seed that would change a template an
operator changed since the last seed is refused with
`409 template.seed_conflict`, and nothing is written. It is refused when any of
these holds; `params.rules` lists each one that does:

- `published_by_operator` — the version the template sends is not the last
  Template seed version: an operator published since, or no seed ever wrote it.
- `newer_operator_version` — an operator wrote a version numbered after the
  last seed version, a draft included. A discarded draft does not count.
- `operator_subject` — the subject sent is an operator's and the seed would
  overwrite it: it is neither the subject the last seed version asked for (that
  seed kept it, as seeds did before this rule, or an operator published it
  since) nor the one the seed asks for now. A migration's first version does
  not know what the seed asked for; there, a seed asking for another subject
  than the one sent counts.

`params` also name the template (`key`, `template_id`), the versions involved
(`published_version`, `last_seed_version`, `operator_versions`, each a version
summary as `GET /v1/templates/{id}/versions` serves it) and the two subjects
(`subject` sent now, `requested_subject` asked for). A seed that would leave the
template as its published version already is overwrites nothing and is never
refused. A forced seed is written like any other; the operator's versions stay
in the history and can be restored as drafts, and its answer — the template —
carries `overrode: {rules, published_version, operator_versions}`, the same
shapes, saying what it wrote over. A forced seed that overrode nothing has no
`overrode`.

A refused seed records no version. The template keeps it as `seed_refusal`,
`{"refused_at", "rules", "payload_sha256"}`, served with the template:
`refused_at` is when that content was first refused (refused again, the time
stays; other content starts over), and `payload_sha256` tells the content
apart. The next seed that goes through — forced, or once nothing conflicts —
clears it.

## Required variables

A template's Required variables are the variables its HTML body must keep
referencing because the mail cannot do its job without them. They are kept on
the template row, not on its versions, so every version — a restored one
included — is checked against the sets the template has now. Both are served
with every template and kept sorted by name, byte by byte:

- `contract_required_variables` — `[{"name", "reason"}]`, the sending service's
  contract, declared in skynotify-frontend beside the Template key and written
  only by the Template seed through `PUT /v1/templates/by-key/{key}`
  (`contract_required_variables`: entries, or names alone with a null reason;
  left out, the set stays as it is; `[]` clears it). The panel cannot change it.
- `operator_required_variables` — names operators mark and release:
  - `POST /v1/templates/{id}/required-variables` with `{"name"}` marks one the
    published body references. A name the contract holds changes nothing.
  - `DELETE /v1/templates/{id}/required-variables/{name}` releases one. A
    contract name is refused with `409 template.required_variable_in_contract`;
    a name that is not required changes nothing.

  Both need `skynotify:templates:write`, answer with the template, record no
  version and leave `updated_at` alone. An archived template is `404`.

The two sets never share a name; a name the contract comes to declare leaves
the operators' set.

Every write of a version — the old panel's `POST /v1/templates` and
`PATCH /v1/templates/{id}`, the seed's upsert, saving a draft
(`POST /v1/templates/{id}/drafts`), restoring a version as one and publishing
a draft — is checked inside its transaction, against the version's own
subject, plain text and HTML and the template's sets as they stand at that
moment; marking a variable checks the published body. A refused write leaves
neither row nor version behind. The rules live in one place,
`internal/requiredvars`:

- `422 template.unparseable`, `params: {"part": "subject"|"plain_text"|"html",
  "error"}` — the mailer, which parses all three before every send, could not
  parse that part, so the version could not be sent at all.
- `422 template.required_variables_missing`, `params: {"missing": [{"name",
  "source": "contract"|"operator", "reason"}]}` — the body no longer references
  these Required variables. A reference is a field of the mailer's data used
  in an action: inside an `if` it counts; in a comment, an HTML comment, plain
  text, a `range` or `with` element's field, or `index . "X"` it does not
  (`internal/mailer/variables.go`, and the cases in
  `internal/mailer/testdata/referenced-variables.json`, which skynotify-frontend
  holds a copy of).

## Mail approvals

A Mail onayı request ([ADR 0031](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0031-mail-approval-lives-in-skymail.md)) is kept in `mail_approvals`, and everything
that happened to it in `mail_approval_events`. Neither is ever deleted or
rewritten: a request stays when it is sent, rejected, declined, withdrawn or expired, and
a resubmission is the same request with the events before it kept. The one
exception is Account erasure ([ADR 0042](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0042-durable-domain-records-are-archived-not-deleted.md), [ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)): it rewrites the erased
person's part of both, as [Account erasure](#account-erasure) says. The
`create_mail_approvals` migration's comment that events are never rewritten
predates it and is left as applied. The sends
an approval queues — a list's one, or one per person — are ordinary
`mail_tasks` rows, kept as every send is; `mail_approval_tasks` names them in
order, and the `approved` or `accepted` event names the first by `task_id`.

A request keeps what would be sent — the template, pinned to the version it
was submitted on, the audience (a mailing list, or 1..100 people in
`mail_approval_recipients`), its channels with the inbox text, and the
variables — its state and its deadline:
seven days after it was last submitted, or after an approver returned it. A
request still pending or returned at its deadline is reported as expired at
once; the one-minute sweep records the expiry as an `expired` event with no
actor and mails the submitter. Reading or listing a request writes nothing.

A resubmission that changes who a request goes to physically deletes the
`mail_approval_recipients` rows of the people it no longer goes to. That is
[ADR 0042](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0042-durable-domain-records-are-archived-not-deleted.md)'s exception for relationship rows whose removal is itself the fact:
a row says only that the request goes to that person, and the change is
recorded, before and after, by the `resubmitted` event's `changes`, which is
never rewritten but by Account erasure.

## Personal data

These fields keep a person's identity until Account erasure takes the person
out of them; for someone without an account, until the recipient retention
run does (see [Recipients without an account](#recipients-without-an-account)):

- `recipients.full_name` and `email`, and their `mailing_list_recipients` —
  the people on internal mailing lists. A list archived a year ago loses
  them.
- `mail_queue.recipient_full_name`, `recipient_email`, `recipient_sub` (the
  recipient's Keycloak subject, when the send knew it: a Keycloak group's
  member), `person_sub` (whose a form respondent's address is, as core said
  when their mail went), and `error`, which can quote the address. Without an account:
  emptied once the send's content is (the address in `error` and `last_failure` masked). The mail rendered for them — `subject`, `body`,
  `body_html` — is kept only for a while: see
  [Sent mail content](#sent-mail-content). `list_unsubscribe_url`, the
  recipient's one-click unsubscribe link as core signed it (its token names
  the recipient's subject; README "Tek tık çıkış"), goes with that content:
  emptied with it (retention, a send not kept) and on Account erasure; the
  API never serves it.
- A send with `mail_tasks.erase_after_send` (core's account deletion
  notices, sent after the person's Erasure command; README "Kayıt bırakmayan
  posta") keeps none of the above past its outcome: the row is erased as
  Account erasure erases mail to the person the moment it is sent or fails
  for good (a trigger, migration `20261031230000`), its variables with it.
- `mail_task_idempotency_keys` — a service's `Idempotency-Key` on
  `POST /v1/mail_tasks/single`: the service account's subject (never a
  person's: a person's token may not send a key), the key, a SHA-256 of the
  request (which held the recipient's address), the send and its answer. No
  address. Deleted by the content sweep 72 hours after it was written, and
  with its send. The key is the caller's and is kept as sent: callers name
  the record (a ticket, a response, an erasure request), never an address, a
  name or a person's subject (README "Tek postada tekrar anahtarı").
- `mail_task_drafts` — a person's draft of a send
  ([gonderim-taslagi.md](gonderim-taslagi.md)): `owner_sub`, the people it names
  (address and name) and what they wrote. Read by its owner alone. Deleted when
  it is sent, when its owner deletes it, and by the content sweep 30 days after
  its last write.
- `mail_task_draft_sends` — that a draft was sent: its id, `owner_sub`, the
  owner's `Idempotency-Key` and the answer (the sends' ids). No address and no
  content. Deleted by the content sweep after 72 hours.
- `mail_attachments` — a Mail attachment ([ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md); README "Posta eki"): a
  file a service sent with its mail to one person, today core's ticket PDF,
  which names the person. The file (`content`) is kept only while its queue
  row is still to go out: a trigger (migration `20261122150000`) empties it
  in the transaction that writes the row sent or failed, whichever image
  writes it. What stays is `filename`, `content_type` and `size_bytes`, which
  the send's report shows; callers never put a person's name in a file name.
  The record goes when the content sweep empties its send (with the
  rendered mail, `MAIL_CONTENT_RETENTION_DAYS`), with its queue row, and on
  Account erasure of mail to the person. Backups hold what the table held at dump time: a
  file of a mail not yet sent then (minutes, usually). Outside SkyNotify's
  database: a delivery status notification (bounce) that a receiving server
  returns to the sender mailbox may carry the original mail whole, its file
  included (SkyNotify asks for headers only, RET=HDRS, where the relay offers
  DSN, but a remote server may ignore it); such a report stays in that
  mailbox under its retention policy (30 days for Inbox) and is not deleted
  by the trigger or by Account erasure.
- `mail_tasks.sent_by` — who sent: the Keycloak subject of the token that
  queued the send — for an approved Mail onayı request, its submitter's — or
  `skynotify` for the mail SkyNotify sends of its own accord, the notice that a
  request expired.
- `mail_tasks.body_variables` — the values of the send, which may name or
  address people; for Keycloak's mails, the person's reset or verification
  link. Kept as the rendered mail is (below); a sensitive send's, 30 days
  (see [Recipients without an account](#recipients-without-an-account)).
- `archived_by` on templates and mailing lists — who archived.
- `template_versions.author_sub` with `author_name` — who wrote a version, and
  the name their token carried then.
- `notification_type_revisions.author_sub` with `author_name` — who wrote a
  revision of a notification type, and the name their token carried;
  `notification_types.operator_changed_by` is the subject of the operator the
  type is as they left it. Kept with the type.
- `template_content_sensitive_events.actor_sub` with `actor_name` — who changed
  whether a template's sends show their content.
- `sent_content_views.actor_sub` with `actor_name` — who opened a sensitive
  send's content (see [Sent mail content](#sent-mail-content)).
- `mail_task_events.actor_sub` with `actor_name` — who paused, resumed or
  cancelled a send, and the name their token carried; SkyNotify's own events (a
  pause by the failure rate, retries) have none. `mail_tasks.paused_by` and
  `cancelled_by` hold the subject of the current pause and the cancel. Kept
  with the send.
- `recipient_history_views` — who read an address's mail history (GET
  `/v1/recipients/history`) or one mail of it (GET
  `/v1/mail_tasks/{id}/queue/{itemId}`, counted as one row): `actor_sub` with `actor_name`, when, how many
  rows the answer counted, and the address as `address_sha256` (SHA-256 of it
  trimmed and lower-cased; no address is kept). Written before the history is
  answered; deleted after `SENT_CONTENT_VIEWS_RETENTION_DAYS` by the content
  sweep, and sooner with the address: by Account erasure, and by the recipient
  retention run when it empties the address of someone without an account
  (see [Recipients without an account](#recipients-without-an-account)).
- `csv_downloads` — who downloaded a CSV file (`GET
  /v1/mail_tasks/{id}/recipients.csv`, `/v1/mail_tasks.csv`,
  `/v1/suppressions.csv`): `actor_sub` with `actor_name`, when, how many rows,
  the send, and the filters; of a search text or a sender only that one was
  given. Written before the file is sent. Read with `skynotify:audit:read`
  alone (`GET /v1/csv_downloads`). Kept
  `SENT_CONTENT_VIEWS_RETENTION_DAYS`, then the content sweep deletes it.
- `mail_test_sends` — who sent a test mail (`POST /v1/mail_tasks/test`, `POST
  /v1/news_sends/test`): `actor_sub` with `actor_name`, when, of which template
  version, to how many addresses and how many of them it went to; no address.
  Written with the mail, and when it went to none. Read with
  `skynotify:audit:read` alone (`GET /v1/mail_test_sends`). Kept
  `SENT_CONTENT_VIEWS_RETENTION_DAYS`, then the content sweep deletes it. The
  mail's own row is emptied once its outcome is written (`erase_after_send`;
  a News record's test keeps its row as any send does).
- `news_send_approvals.approved_by` and `requested_by` — who approved and who
  submitted a News send that was approved in core (`POST
  /v1/news_sends/approved`): Keycloak subjects, no name. Kept with the send.
- `mail_approvals.submitter_sub`, `submitter_name` and `submitter_email` — who
  submitted a request, and the name and verified address their token carried
  (`submitter_email_unverified` says the token carried an address Keycloak
  had not verified, which is not kept).
- `mail_approval_recipients.email` and `full_name` — the people a request
  goes to. A resubmission replaces them; its `resubmitted` event keeps who they
  were. Without an account: emptied in place (`cleared_at`) once the request
  is over and unchanged for `MAIL_CONTENT_RETENTION_DAYS`.
- `mail_approvals.body_variables` — the values of the send, which may name or
  address people. The addresses in it of people without an account are
  masked once the request is over and unchanged for
  `MAIL_CONTENT_RETENTION_DAYS`.
- `mail_approvals.inbox` — what the send's inbox items are to say (title,
  summary, link). It takes no address or mobile number; it may name someone.
- `mail_approval_events.actor_sub` and `actor_name` — who did each thing to a
  request — `note`, and `changes`, each variable's value, and who a request
  went to, before and after an edit or a resubmission. The addresses in
  `changes` of people without an account are masked as in `body_variables`.
- `mail_form_source_recipients.email` and `full_name` — the respondents of a
  Forms snapshot a send or a request was made from. Without an account:
  emptied in place (`cleared_at`) with the send's or the request's people.
- Open and click tracking (see [Open and click tracking](#open-and-click-tracking)):
  `mail_queue.tracking_token` (a random token that stands for the row's
  recipient in their mail's pixel and links), `tracking_skip_reason` (why
  they are not tracked: since 2026-11-24 only core's no or `flag_off`; rows written
  before may say `preference_off`, they turned it off),
  `tracking_disabled_at`, `sent_at`; `mail_tracking_events` (when the
  recipient's mail was opened and which link they clicked, the client's
  class; no IP address, User-Agent or referrer); `mail_task_links.url`, which
  can name a person when a variable put them in a link of a send to them
  alone. `mail_task_tracking_totals` holds counts only, for sends with at
  least 10 tracked recipients.
- Bounces and the suppression list (see [Bounces and suppression](#bounces-and-suppression)):
  `mail_suppressions.address` and `recipient_sub` — an address a permanent
  failure was reported for, and whose it is when SkyNotify knew. `mail_bounces`
  holds no address: it belongs to a queue row.
  `mail_suppression_removals.actor_sub` — who removed an address from the
  list (the address is not kept).
- The unsubscribe record (see [Unsubscribe record](#unsubscribe-record)):
  `mail_unsubscribes.address` — an address that left the duyuru stream
  through SkyNotify's one-click link. `mail_unsubscribe_reactivations.actor_sub`
  and `reason` — who reversed an unsubscribe and why (the address is not
  kept).

## Recipients without an account

[ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md): a recipient's row lives with the member's account, and a guest's
for the guest's time; a manual list's people a year after it was archived
(README, "Hesapsız alıcıların
saklaması"). A guest's time is the send's content time here,
`MAIL_CONTENT_RETENTION_DAYS` (365 days by default). A
list's archive does not touch accounts or members: a year
on, only the memberships of people without an account go. The recipient retention run (`SKYNOTIFY_RECIPIENT_RETENTION`,
`dry-run` by default) runs daily under an advisory lock, one transaction per
list, send or request, with a brake and a receipt, as the tracking retention
run does:

| What | Kept | Then |
|---|---|---|
| `mailing_list_recipients` of a person without an account on a manual list archived ≥ 1 year ago, and their `recipients` row when no other list holds it | one year from `mailing_lists.archived_at` | deleted; a person with an account, or one Keycloak did not answer for, stays on the list |
| `mail_queue.recipient_email`, `recipient_full_name` of a recipient without an account | while the send's content is kept (`MAIL_CONTENT_RETENTION_DAYS`) | emptied once the content sweep emptied the send (`content_cleared_at`); an address in `error` and `last_failure` is masked, its codes stay; the row and the send's counts stay. A News send's row, a member's who had no account, gives up its `source_ref` with the address: until then it keeps the record from going there twice (`idx_mail_queue_news_once`), and tells whose it is once they open an account |
| `recipient_history_views` of such an address (by its `address_sha256`) | as the queue rows | deleted in the same transaction as the send's rows are emptied (`history_views_deleted`), as Account erasure deletes a person's; not under the brake |
| `mail_form_source_recipients.email`, `full_name` of a respondent without an account | as the send or the request made from the snapshot | emptied in place (`cleared_at`): the snapshot's count stays |
| `mail_approval_recipients.email`, `full_name` of a person without an account | while the request is going or for `MAIL_CONTENT_RETENTION_DAYS` after it last changed, and while a send of it keeps its content | emptied in place (`cleared_at`): its position, and so `task_ids[i]`, stays |
| addresses of people without an account in `mail_approvals.body_variables` and `mail_approval_events.changes` | as the request's people | masked (`••••••`); a recipient's name beside its masked address in `changes` is emptied; the request and its events stay |
| `mail_tasks.body_variables` of a sensitive send (`mail_task_content_sensitive()`: a reset or verification link, a code) | 30 days from the send's `created_at` (a scheduled one: from when it went out, could not or was cancelled) ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md): system mail's variables, 30 days), once none of its rows is still to go out | `{}` (`sensitive_sends`, `sensitive_variables_cleared`, under the brake); no Keycloak lookup. Its rows' rendered mail stays until the content sweep empties it (`MAIL_CONTENT_RETENTION_DAYS`) |
| `recipient_retention_runs` | without end: one row per run, counts and times only | — |

Without an account means all three: the row names no subject
(`recipient_sub`); no other queue row and no suppression ties the address to
one; and Keycloak finds no user, enabled or not, whose primary address,
username, school or personal address it is. A Keycloak that does not answer
leaves the row for the next run. The club's own addresses (`yildizskylab.com`,
`skyl.app` and their subdomains) are not a person's: never asked about,
emptied or masked. Only a real address counts: an `@` in a link
(`youtube.com/@…`) or a Mastodon handle (`@kisi@sunucu.tld`) does not; a
`mailto:` link's address does. A member's row is never touched by the run: Account erasure
takes it. A row found to be someone's is marked (`account_at`,
`mail_queue.recipient_account_at`) and not asked about again; a `recipients`
row forgets it when its address changes. A run asks Keycloak about at most
2000 addresses, list by list, send by send and request by request, the oldest
first; what it finds stays on the rows, so the next run reaches new ones.

## Bounces and suppression

What a delivery status notification (an NDR, RFC 3464) or a relay's
permanent refusal said about a queue row (README, "Geri dönen posta ve
bastırma listesi"):

| What | Kept | Then |
|---|---|---|
| the report itself (addresses, the returned headers) | never in SkyNotify: read in memory and dropped; in the sender mailbox, 30 days (Exchange retention, not SkyNotify's) | — |
| `mail_bounces` (queue row, `source`, `kind`, `action`, enhanced code, SMTP code, Exchange's `AS(…)` token, `recipient_matched`, the SHA-256 of the report's id, `received_at`) — no address, no text | **one year** from `received_at` | deleted by the content sweep (every 5 minutes); with its queue row (`ON DELETE CASCADE`) |
| `mail_suppressions` (lower-cased address, `recipient_sub`, `source`, `reason_code` — codes only —, first and last seen, count, last queue row, `exempt_flagged_at`) | until an operator removes it (`DELETE /v1/suppressions/{id}`) or the person is erased: nothing removes it by itself | Account erasure deletes the person's |
| `mail_suppression_removals` (who, when, the removed row's source, code, count and first seen) — no address | **three years** from `removed_at`, as the record of a reversed unsubscribe, then deleted by the content sweep (every 5 minutes) | Account erasure replaces the actor with Silinmiş kullanıcı |
| `mail_queue.suppressed_but_sent` | with the row | — |
| `mail_engine_events` (a throttle, a failure rate pause, a retry by hand, an uncertain row: its kind and when) — no person, address or send | **90 days**, then deleted by the content sweep (every 5 minutes) | — |
| `mail_bounce_reader_state` (a sender mailbox — the club's, not a person's —, the reader's mode, Graph's delta link, last poll, its error as Graph's status and code, counts) — no personal data | while the reader reads the mailbox | — |

A recipient at a suppressed address is written failed when the send is
queued (`suppressed: <source> <code>`), never sent; account mail
(`keycloak.*`, `account.*` system templates; the key alone is not enough) is
sent and flagged.

Logs carry the queue row's id, the outcome and the codes; never an address
or a report's text.

## Unsubscribe record

An address that left the duyuru stream through SkyNotify's own one-click link
(README, "Tek tık çıkış ucu"; [ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)). Purpose: not to mail it again from that stream.

| What | Kept | Then |
|---|---|---|
| `mail_unsubscribes` (lower-cased address, `stream` — `duyuru` —, `source` — `link` —, `created_at`) | until the person resubscribes (the link's page), an operator with `skynotify:unsubscribes:reactivate` reverses it at the person's request or after a mistake, or the person is erased: nothing removes it by itself | Account erasure deletes the person's addresses' |
| `mail_unsubscribe_reactivations` (when, `actor` — `recipient` or `operator` —, the operator's `actor_sub` and `reason`, the record's stream, source and date) — no address | **three years** from `reactivated_at`, then deleted by the content sweep (every 5 minutes) | Account erasure replaces the actor with Silinmiş kullanıcı, and clears a reason that names the person |
| the link's token | never stored: it is sealed (XChaCha20-Poly1305) from the stream and the address, carries its key's version, and does not expire; it stops opening only when its key version is taken out of the ring after a leak | — |

A recipient of a duyuru send whose address is in the record is written
failed when the send is queued (`suppressed: unsubscribed`), and a row
already queued is written so when the dispatcher takes it; never sent. Mail
of the islem stream (account mail, Forms confirmations, notices) is sent as
before. The record is applied whatever `SKYNOTIFY_UNSUBSCRIBE_LINK` says.

The `/u/` endpoint keeps no IP address (its per-client limit counts in
memory only), sets no cookie, and logs neither the path, the token nor the
address. The edge's access log must not keep `/api/skynotify/u/` paths.

The migration's `down` drops both tables: every unsubscribe would be lost.
It is not run in production once the link has been on.

These are kept for a fixed time, whatever happens to the account before
erasure:

- `inbox_items` — the in-app inbox (see [In-app inbox](#in-app-inbox)):
  `user_id` (the person's Keycloak subject), the rendered `title`, `summary`
  and `link`, which can name people, and the person's `seen_at`, `read_at`,
  `archived_at`. At most 90 days.
- `device_registrations` — the person's phones ([`devices.md`](devices.md)):
  `user_id` (the person's Keycloak subject), the installation's `id` and push
  `token` (never served or logged), platform, app version, language, what the
  phone may show, and when the app first and last wrote it. Deleted when the
  person signs out or removes the phone, when another account registers it, and
  270 days after `last_seen_at` (the inbox sweep's run).
- `push_deliveries` — one notification for one phone ([`push.md`](push.md)):
  `user_id`, the inbox item's title, summary and link, and how the sending
  went. Gone with the phone's registration, or 7 days after it ended; a pending
  one ends at most 3 days after it was written.

## Open and click tracking

Off unless `SKYNOTIFY_TRACKING=on` (README, "Açılma ve tıklama takibi"). What it keeps and for how long:

| What | Kept | Then |
|---|---|---|
| `mail_queue.tracking_token` | 90 days from `sent_at`, then dropped (NULL; `tracking_disabled_at` says when): nothing ties the addresses of the recipient's old mail to them, and the links still redirect by their own token | dropped by the retention run, and at once on withdrawal and Account erasure |
| `mail_queue.tracking_skip_reason`, `tracking_disabled_at`, `sent_at` | with the row | — |
| `mail_tracking_events` | **90 days** from the recipient's `sent_at` (`tracking.EventRetentionDays` = 90). Past it no event is written or shown, and once the run has deleted them nothing ties an opening or a click to a person (no IP address is ever read) | deleted by the retention run; withdrawal (core, my.) and Account erasure delete the person's at once |
| `mail_task_tracking_totals` | every send's counts without people: without end with ≥10 tracked recipients; with fewer, one year from the send's `created_at`, as its content; written by the retention run, from all the send's events, before the first of them goes | the retention run deletes a send's counts of fewer than 10 a year on; the reports show them to anyone with `skynotify:mails:read` , a system-lane send's only to who may read its people |
| `mail_task_links.url`, `label` | one year from the link's `created_at` | emptied together by the retention run (`url_cleared_reason` `expired`); a send masked or sensitive since it went out and Account erasure of a person its address or label names: emptied (`erased`). A label is the link's text as every recipient's mail has it (a text that differs between recipients is `personal` and not kept). `label_source` and `role` stay: no personal data, and the counts that stay are read by the role |
| `tracking_retention_runs` | without end: one row per run, counts and times only | — |

**Withdrawal** (`PUT /v1/tracking-withdrawals/{sub}`, until 2026-12
`/internal/v1/tracking-withdrawals/{sub}`): since every mail
became tracked on 2026-11-24 ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)) the route answers
`204` for one release and changes nothing. Before that, core called it when
the person turned tracking off on my.: every token of mail to the subject
was dropped (NULL, `tracking_disabled_at` set), sent or still queued, and
their events were deleted. Rows closed that way stay as they are.

**Retention** (`SKYNOTIFY_TRACKING_RETENTION` = `off` | `dry-run` | `apply` |
`purge`; README, "Saklama"): daily, under an advisory lock, one transaction
per send with the send's tracked queue rows locked first (then links, then
events — Account erasure's order). The dry run runs the same statements and
rolls them back; apply refuses a run past
`SKYNOTIFY_TRACKING_RETENTION_MAX_ROWS` (50,000 by default; the brake). The
≥10 threshold counts only delivered mail whose token is still open; a send below it keeps its counts a year from its creation, then the run deletes them. Every run
writes its receipt to `tracking_retention_runs`. `purge`, the full
roll-back, deletes every event and drops every token (tracking must be
off).

The mail kept (`body_html`) never holds the pixel or a click address: they
are put in as the mail goes to the relay, so the content panel shows the
mail as rendered and looking at it is never an opening. A System or
sensitive template a person sends tracked as asked gets the pixel only, none of
its links rewritten; a mail that keeps no record of its recipient
(`erase_after_send`) is never tracked. With `SKYNOTIFY_TRACKING_SYSTEM=on` (off by default) the
mail services send — account and transaction mail, Forms
confirmations, core's notifications, SkyNotify's approval notices — is tracked
too, with the same tables, retention and withdrawal: the pixel always, a
click address only on a link its template writes out as it is, none at all in
a sensitive mail; so no `mail_task_links.url` of such a send holds what a
variable put in a link (a reset, verification or login link).

## In-app inbox

SkyNotify is the club's one communication service; the in-app inbox is one of
its channels ([ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md)). Contract: [`inbox.md`](inbox.md).

- **What is kept.** One row per person per send made by hand to the inbox
  (the send's own title, summary and link, the same for everyone; the send
  keeps them in `mail_tasks.inbox` as long as its content, and its numbers in
  `inbox_counts`), and one per person per notification whose type goes to
  the inbox: the type's inbox text rendered once for the notification (a
  title, a summary, and a link: an in-app path or an https address on
  yildizskylab.com), not a copy of the ticket, certificate or
  news it points to. `notifications` keeps the request's counts only, no
  person.
- **Who sees it.** Only its owner, through `/v1/me/inbox` with their own
  token. No operator route reads inbox items, and log lines carry the type,
  counts and the failing part of a text, never a person, a text or a link.
- **Retention: 90 days.** `expires_at` is the write time plus 90 days, or the
  notification's `expires_at` when sooner (an event that is over); a `CHECK`
  holds it within 90 days of `created_at`. From `expires_at` the item is not
  listed, counted or marked; the inbox sweep (`sweepInbox` in `main.go`, at
  startup and every hour, 1000 rows a statement) deletes it and logs the
  count (`"event":"inbox_sweep"`). It runs while the sender is paused too.
- **Account erasure** deletes the person's items whatever their age, and
  anyone else's item whose title, summary or link names the person (see
  below).
- **Backup and restore.** A restored dump brings back items deleted since the
  dump: the sweep deletes the expired ones within the hour, and core's
  erasure replay (below) deletes an erased person's again.

## Sent mail content

Every queue row holds its recipient's mail: `subject`, `body` (plain text)
and `body_html`. A send's page shows it, recipient by recipient, through
`GET /v1/mail_tasks/{id}/queue/{itemId}/content` (`Cache-Control: no-store`).
Shown, the sensitive ones too; since masking stopped on
2026-11-24 ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)): **nothing is
masked**. Whoever holds
`skynotify:mails:read` sees every send's content as sent, a login code, a
one-time link and an IP address included.

**Which mail is sensitive.** `templates.content_sensitive`: `true` for mail
that carries a code or a one-time link (Keycloak's verification, reset and
personal e-mail mails, the account center's mails, core's contact consent
confirmation, an event ticket's code), `false` for mail that may be shown as
sent, and `null`, the default, leaves it to the kind of send: a single mail
(`POST /mail_tasks/single`) is sensitive, a send to a list, a Keycloak group
or an approved Mail onayı request is not. The value is copied onto the send
when it is queued (`mail_tasks.content_sensitive_at_send`: `true`, `false`,
`unset`); a template whose key is locked (below) is copied `true` whatever
its row says (`20261020120000`). A send is sensitive if that copy **or** its
template now says so, or its template's key is locked now: changing a
template to `false` after a send never makes that send not sensitive, and
neither does taking the lock off its key. `mail_task_content_sensitive()` is the one
definition and reads the copy first; the lock on the key as it is now stays
behind it as a defence (the sends an image from before `20261020120000`
queues during a rollout copy the template's value alone). That migration
wrote `true` into the copy of every kept send sensitive at the time. The Template seed sets the flag (`content_sensitive` in
`PUT /v1/templates/by-key/{key}`), the panel either way
(`PUT /v1/templates/{id}/content-sensitive`, `skynotify:templates:write`).

**Locked sensitive.** `keycloak.*`, `account.*`, `auth.*`, `login.*`,
`otp.*`, `core.contact-consent-confirm`, `event.ticket-created`,
`event.reminder`, `event.waitlist-promoted`, `event.waitlist-joined`, and any key with a word such as `login`, `code`, `otp`,
`reset`, `verify`, `confirm`, `token`, `magic`, `invite`, `ticket`, `link`, or
Turkish `giris`, `kod`, `dogrulama`, `sifre`, `parola`, `baglanti`, `davet`,
`onay` between its dots and dashes (two words joined count too: `sign-in`).
Go's list is `internal/handlers/content_sensitivity.go`, the database's
`template_key_content_locked()`; `TestTheDatabaseLocksTheSameKeysAsGo` holds
them together. A locked template's key cannot be changed or removed
(`409 template.sensitive_key_immutable`); the panel's `false` is refused
(`409 template.content_sensitive_locked`), the seed's is written `true`.

**Who changed it.** Every change of `content_sensitive`, by the panel or the
seed, is a row of `template_content_sensitive_events`: `actor_kind`,
`actor_sub`, `actor_name`, `old_value`, `new_value`, `created_at`
(`GET /v1/templates/{id}/content-sensitive/events`). Account erasure replaces
the actor with Silinmiş kullanıcı.

**Sensitive, now.** A sensitive send is kept and shown as sent, like any
other. Being sensitive still means two things: its links are never counted
(the pixel only, [ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)), and every opening of its content is
recorded (below). Every send says so (`content_sensitive`, as
`mail_task_content_sensitive()` decides), so a screen shows who opened it.
The send list and a send's page do not list its
`body_variables`: its values (a code, a link) are opened one recipient's mail
at a time, recorded; the retention run empties them 30 days after the send
(see [Recipients without an account](#recipients-without-an-account)), the
rendered mail stays for the content period. The Template seed's `sensitive_variables` are still kept
and mask nothing.

**Masked by an older release.** Until masking stopped, the content sweep replaced a
sensitive send's rows and `body_variables` with masked copies once it was
done (`content_masked_at`, `content_masked_by`, `content_masked_variables`;
every code, one-time link and IP address `••••••`, in the HTML's text
`<mark data-skynotify-masked="">••••••</mark>`), or emptied it when it could
not mask it for certain. The raw mail of those sends was not kept: they stay
masked (`masked`) or emptied (`not_kept`). The masking columns, the
`templates_mask_due` trigger and `template_key_content_locked()` stay in the
schema for an image from before; the sweep no longer reads or writes them.

**Reading.** In this order: still kept (`expired`), emptied (`not_kept` if
sensitive, else `expired`), masked by an older release (`masked`, with
`masked_variables` and `masked_by`), or as sent (`available`). A row that
holds nothing is `unavailable`. `restricted` and `pending` are no longer
answered.

**Who opened it.** Every opening of a recipient's mail of a sensitive send is
a row of `sent_content_views`: `task_id`, `queue_item_id`, `actor_sub`,
`actor_name` (from the token), `masked_by` (`none`: opened as sent;
`variables` or `patterns`: masked by an older release), `masked_variables`,
`created_at`. No content is returned unless the row is written. It names no
recipient; Account erasure replaces the actor; it is deleted after
`SENT_CONTENT_VIEWS_RETENTION_DAYS` (two years by default, below).
`GET /v1/mail_tasks/{id}/content-views` reads it, newest first, paged with
`X-Total-Count`, never the recipient, and only for holders of
`skynotify:audit:read` (DK). The role that opens the
content, `skynotify:mails:read`, does not give it: ADMIN and YK do not read
the record. The split is by role, not by person: DK holds both and reads the
record of its own openings too.

**Who sees it.** The route takes `skynotify:mails:read`, and that is the one
rule: every send's content, whoever sent it, whatever its kind, sensitive or
not. The same role reads every send's recipients
(`GET /v1/mail_tasks/{id}/queue`) and its tracking, person by person
included. A send's own sender without it reads the person list of that send
alone (`GET /v1/mail_tasks/{id}/tracking/recipients`), not its counts, queue
or content; a Team mail Leader without `skynotify:access` does not reach
`/v1` at all (README, "Kim okur").

**How long.** The content sweep, every five minutes, takes the sends none of
whose rows is still to go out and empties each `MAIL_CONTENT_RETENTION_DAYS`
after it was created, sensitive or not (unset: 365, a year): its rows'
`subject` and `body` become `''` and `body_html` `NULL`, its `body_variables`
`{}`, and `mail_tasks.content_cleared_at` says when. Status, recipient, error
and the counts stay. Past the period the API answers `expired` even before
the sweep has run. It runs while the sender is paused too. These periods did
not change when masking stopped.

**Not kept: before 2026-10-13.** From #61's release (2026-10-13 11:16) until
sensitive content was kept masked, the sweep emptied every sensitive send
five minutes after it went out: on its first run every one there was, the
sends from before #61 among them (Keycloak's mails, Forms' single mails,
core's consent confirmations). Only the nightly dump still holds them. The
API answers `not_kept` for such a send.

**Rolling back.** An image from before masking stopped masks again: its sweep
masks the sensitive sends kept as sent since, and they stay masked. It reads
`masked_by` `none` as any text. Do not run the down migration of
`20261013140000`: it drops `sent_content_views`, the record of who opened
what. The down of `20261202170000` keeps the `none` records.

The default is a year, what production is set to (it replaces an earlier "the longest allowed"):
the content names and addresses people, so it is kept only as long as its
purpose needs. Another period is set with the variable alone.
`sent_content_views` has its own period: `SENT_CONTENT_VIEWS_RETENTION_DAYS`
(below).

The sweep covers what a send keeps, not a Mail onayı request:
`mail_approvals.body_variables` and `inbox` stay as the request was (see Mail approvals)
until Account erasure.

**Account erasure** empties the person's rows and the rows that name them
(below); the content route then answers `unavailable` for them. A restore
brings content back with the dump; the sweep empties it again on its next
run when it is past retention.

### Where the mail is kept besides

The live rows hold each mail, a code or a link included, for the retention
period. Besides them:

- **The nightly dump.** The production backup dumps the database every night
  (encrypted, off the server; object lock 30 days, deleted on day 31). A dump holds the mail its rows held then until
  the dump is deleted. Manual dumps
  are kept at most `PERIODIC_DESTRUCTION_INTERVAL` (90 days).
- **PostgreSQL's dead row versions.** An `UPDATE` writes a new row version;
  the old one, with the mail, stays in the table's pages until `VACUUM`
  removes it and the space is reused. No query, the API and `pg_dump`
  included, reads a dead version: it is there only for whoever can read the
  data files, who can read the live database too. After a large backlog is
  emptied at once (a restore, a long sender pause), run on the database, once
  the sweep is through: `VACUUM (VERBOSE) mail_queue; VACUUM (VERBOSE)
  mail_tasks;`. Plain `VACUUM` takes no lock that stops reads or writes;
  `VACUUM FULL` is not needed and locks the tables.
- **The WAL.** Every write, the mail with it, is in the write-ahead log until
  its segment is removed or recycled after a later checkpoint (every five
  minutes on PostgreSQL's defaults), unless a replication slot or
  `wal_keep_size` holds it. WAL archiving is off in production, so no
  point-in-time recovery archive holds it.
  Turning archiving on would keep mail in the archive as long as the
  archive; this page must then say how long.
- **`mail_approvals.body_variables` and `inbox`.** A Mail onayı request keeps
  the values and the inbox text it was submitted with until Account erasure (see Mail approvals).
- **The sender mailbox's Sent Items.** Exchange Online copies a mail sent
  over SMTP into the sending mailbox's Sent Items: the off path (SMTP AUTH
  from `SMTP_FROM`) and a lane sent with `xoauth2` (README, "Gönderen
  şeritleri"; the duyuru mailbox keeps it one day by its Exchange retention
  policy). A lane sent through Graph
  (`graph`, decided for hesap and bilgi: login codes, resets, transactional
  mail) sets `saveToSentItems` false, and no copy is made.
- Not kept elsewhere: `mail_queue.error` holds the SMTP, Graph or render
  error (codes, not the relay's text), not the mail; the logs carry ids and
  counts, never a subject or a body.

**`sent_content_views` period (two years).** A record of
who opened a sensitive mail is deleted `SENT_CONTENT_VIEWS_RETENTION_DAYS` after
`created_at` (unset: 730, two years; a whole number from 1 to 3650, anything
else stops startup), by the same sweep, after the content, 500 rows a
statement.
The rows are an access log of who opened a person's sensitive mail, there to
answer "who saw my mail" and to review an operator's use. Its period is
tied to that purpose.
Two years covers a full board term and the one after it: a question about
how the previous board used the panel can still be answered after the
handover. What matches Microsoft 365: its audit log, which records who
opened a mailbox item (`MailItemsAccessed`), is kept for a fixed period
separate from the mail's own retention — 180 days on Audit (Standard), one
year on Audit (Premium), up to ten years with an add-on. Where it deviates:
two years rather than 180 days or one year, for the yearly board term; and
the period is SkyNotify's one setting, not a per-plan default. Should the
content's period be set shorter than two years, a view row outlives the mail
it names; it holds no content.

## Account erasure

`PUT /v1/account-erasures/{request_id}` is core's Erasure command for
SkyNotify ([ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)). Core's `docs/account-erasure-command.md` holds the
contract; this section is SkyNotify's part of it.

- **Reach.** A public route with an application permission (Microsoft
  Graph's model): `api.yildizskylab.com/api/skynotify/v1/account-erasures/…`,
  in the API document under "Service". Core still calls it over the Docker
  network ([ADR 0016](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0016-ingress-vs-internal-dns.md)). Until 2026-12 it was
  `/internal/v1/account-erasures/{request_id}`, reachable on the Docker
  network only; that path is gone (`404`). The route is registered before
  `/v1`'s `skynotify:access` chain and does not go through its token check.
- **Token.** Checked locally against the realm's JWKS: signature (RS, PS or
  ES; never HMAC or unsigned), `iss` exactly `KEYCLOAK_REALM_URL`, `exp`
  required. Then `azp` = `core-erasure`, `client_id` = `azp` (a service
  account's token: a person's carries no `client_id` and gets `403
  erasure_forbidden` whatever roles it holds), `aud` ∋ `skynotify`, and the
  role `skynotify:account:erase` under `resource_access.skynotify.roles` —
  roles on any other client do not count. The caller's own access marker is
  checked as on every route.
- **Budget.** 60 calls a minute per calling client (`azp`), counted after the
  token is proven: past it `429 erasure_rate_limited` with `Retry-After: 60`,
  which core retries.
- **Core must be erasing the subject.** While the gate reads core's Redis
  (`ACCOUNT_ACCESS_GATE_SOURCE` `redis` or `compare`, mode `log` or
  `enforce`), the subject's marker must already be there, read with the same
  `skynotify-reader` ACL as the gate: missing `409 subject_not_blocked`, Redis
  unreachable `503 subject_block_unverifiable`. Otherwise the gate's own
  record (`account_blocks`) must hold the subject's erasure (from
  `core.account.erasure_started`), or core must say so when asked (`POST
  /v1/members/resolve`): core says the account is live `409`; no answer
  `503 subject_block_unverifiable` (`Retry-After: 30`). Then the subject is
  blocked in the own record before anything is erased
  ([account-access-gate.md](account-access-gate.md#account-erasure)).
- **Body.** `{"request_id", "subject_id", "emails"}`, nothing else, each once,
  at most 4 KB. `subject_id` is a canonical lower-case UUID and not
  Silinmiş kullanıcı; `emails` holds 0..3 plain addresses of at most 254
  characters. Anything else is `400 invalid_erasure_command`.

What it erases, with S the subject, E the addresses (compared whole,
case-insensitively) and N the full names SkyNotify holds on S's actor rows and
the recipient rows of E (and of S, in the queue). Free text is searched for E and N, case-insensitively; a
single-word name is never searched for, and a namesake's text that contains
the same full name is cleared too — the accepted cost. A field that names the
person is cleared whole, never masked.

| Where | Which rows | What happens |
|---|---|---|
| `recipients` | `email` in E | deleted, with their `mailing_list_recipients` |
| `mail_attachments` | of a `mail_queue` row to the person, not `processing` | deleted (`attachments_deleted`): a pending mail's file, a sent one's name, type and size; a row being sent is waited for |
| `mail_queue`, `pending` | `recipient_email` in E, `recipient_sub` = S or `person_sub` = S | deleted: never sent |
| `mail_queue`, `processing` | the same | waited for (`202`) |
| `mail_queue`, `sent`/`failed` | the same | `recipient_full_name` Silinmiş kullanıcı, `recipient_email`, `subject`, `body` `''`, `body_html`, `error`, `last_failure`, `recipient_sub`, `person_sub`, `list_unsubscribe_url` NULL; a News send's `source_ref` NULL too, so that everyone a record went to can be erased (a record has an address, the empty one too, once); the row stays for the counts |
| `mail_queue`, anyone else's, `sent`/`failed` | `subject`, `body` or `body_html` names E or N | those three cleared (`''`, `''`, NULL) |
| `mail_queue`, anyone else's, `pending`/`processing` | the same | waited for (`202`): it goes out as it was rendered, then it is cleared |
| `mail_tasks` | `sent_by`, `paused_by` or `cancelled_by` = S | that column Silinmiş kullanıcı |
| `news_send_approvals` | `approved_by` or `requested_by` = S | that column Silinmiş kullanıcı; the key and the answer (ids and counts) stay |
| `mail_task_events` | `actor_sub` = S | `actor_sub` and `actor_name` Silinmiş kullanıcı |
| `mail_tasks`, scheduled and not gone out | `schedule_recipient_email` in E, or `body_variables` names E or N | given up: it never goes out (`schedule_state` `fire_failed`, `fire_error` `account_erased`, a `schedule_failed` event, one of the engine's `schedule_fire_failed`); its sender gets no mail; its variables as below. One a process is writing the rows of right now is waited for, then its pending rows to them are deleted. A send S scheduled themselves for others waits, and is given up at its time: its sender has no account |
| `mail_approvals`, approved and waiting for its time | `submitter_sub` = S, a recipient in E, or `body_variables` or `inbox` names E or N | given up: it never goes out (`schedule_state` `fire_failed`, `fire_error` `account_erased`, a `schedule_failed` event); counted in `schedules_stopped`, and nobody is mailed |
| `mail_tasks.schedule_recipient_email`, `schedule_recipient_name` | the address in E | `''` and Silinmiş kullanıcı |
| `mail_tasks.body_variables` | names E or N, or every row of the send is to E, or its scheduled recipient is E | `{}` — a send to the person alone, Keycloak's reset and verification mails among them |
| `mail_approvals` | `submitter_sub` = S | sub and name Silinmiş kullanıcı, `submitter_email` NULL, `submitter_email_unverified` false |
| `mail_approvals.body_variables` | names E or N | `{}`; an undecided request gets an `edited` event without an actor, so its `revision` goes up and a decision made on what it said before is refused. Its submitter is not mailed |
| `mail_approvals.inbox` | the inbox text names E or N | NULL (counted in `variables_cleared`); an undecided request is not sent until the text is written again, and gets the same `edited` event |
| `mail_approval_recipients` | `email` in E | deleted; see below |
| `mail_approval_events` | `actor_sub` = S | `actor_sub` and `actor_name` Silinmiş kullanıcı |
| `mail_approval_events.note` | actor S, or names E or N | NULL; `[silindi]` on a `rejected` event, whose reason cannot be empty |
| `mail_approval_events.changes` | names E or N — either shape, `{recipient_email, recipient_full_name}` from before requests went to several people or `{recipients: […]}` | NULL |
| `template_versions` | `author_sub` = S | `author_sub` and `author_name` Silinmiş kullanıcı |
| `notification_type_revisions` | `author_sub` = S | `author_sub` and `author_name` Silinmiş kullanıcı |
| `notification_types` | `operator_changed_by` = S | Silinmiş kullanıcı |
| `template_content_sensitive_events` | `actor_sub` = S | `actor_sub` and `actor_name` Silinmiş kullanıcı |
| `templates`, `mailing_lists` | `archived_by` = S | Silinmiş kullanıcı |
| `mail_tracking_events` | of a `mail_queue` row to the person (address in E or `recipient_sub` = S) | deleted |
| `mail_queue.tracking_disabled_at` | a tracked row to the person | set: an opening or a click of that mail records nothing from now on; its links still redirect |
| `mail_task_links.url`, `label` | the address or the label names E or N, as written or URL-decoded, or every row of the send is to the person | NULL, `url_cleared_reason` `erased`: the link says it was removed; `role` stays |
| `mail_suppressions` | `address` in E, `recipient_sub` = S, or its last queue row is to the person | deleted, before that row's address is cleared |
| `mail_bounces` | of a `mail_queue` row to the person | kept with the cleared row: it holds no address, codes only |
| `mail_suppression_removals` | `actor_sub` = S | Silinmiş kullanıcı |
| `mail_unsubscribes` | `address` in E | deleted |
| `recipient_history_views` | `address_sha256` of an address in E | deleted (`history_views_deleted`) |
| `recipient_history_views` | `actor_sub` = S | `actor_sub` and `actor_name` Silinmiş kullanıcı |
| `csv_downloads` | `actor_sub` = S | `actor_sub` and `actor_name` Silinmiş kullanıcı |
| `mail_test_sends` | `actor_sub` = S | `actor_sub` and `actor_name` Silinmiş kullanıcı |
| `mail_task_drafts` | `owner_sub` = S | deleted (`send_drafts_deleted`) |
| `mail_task_draft_sends` | `owner_sub` = S | deleted |
| `mail_task_drafts`, anyone else's | `recipients` has an address in E | that person taken out (`send_draft_recipients_removed`); a draft to them alone loses its `body_variables` and `inbox` too; `revision` goes up |
| `mail_task_drafts.body_variables`, anyone else's | names E or N | `{}`; `revision` goes up |
| `mail_task_drafts.inbox`, anyone else's | names E or N | NULL; `revision` goes up |
| `mail_unsubscribe_reactivations` | `actor_sub` = S | Silinmiş kullanıcı |
| `mail_unsubscribe_reactivations.reason` | names E or N | `[silindi]` |
| `inbox_items` | `user_id` = S | deleted, whatever their age |
| `inbox_items`, anyone else's | `title`, `summary` or `link` names E or N | deleted: an item is a short notice, it goes whole |
| `mail_tasks.inbox` | the send's inbox text names E or N | NULL (counted in `variables_cleared`); a send still waiting for its time is stopped |
| `push_deliveries` | `user_id` = S, or `title`, `body` or the link names E or N | deleted |
| `device_registrations` | `user_id` = S | deleted |
| `account_blocks` | SHA-256 of S | written (reason `erasure`, source `erasure_command`; already there when `core.account.erasure_started` came first) before anything else, and kept without end: the gate refuses S's old tokens from then on. It holds the digest, never S |

Silinmiş kullanıcı is the subject `00000000-0000-4000-8000-000000000000`
with the name `Silinmiş kullanıcı`, the same for everyone. A request's person
it stands in for has the address `silinmis-kullanici@invalid`.

A Mail onayı request keeps its constraints. When the person was the last one a
request went to, one Silinmiş kullanıcı takes their place, so the request
still goes to a list or at least one person. When a send was queued to the
person, Silinmiş kullanıcı takes their position, so `task_ids[i]` stays the
send to `recipients[i]`; an address is in a request once, so if a second of
the person's addresses had a send there, that row goes with its
`mail_approval_tasks` link and the send itself stays in `mail_tasks`.

Template and version content, list names and the club's mail history as a
count stay ([ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md): editorial record). Pending Mail onayı requests are not
cancelled; they expire in seven days. An approved one that waits for its time is
given up (above). The person's addresses leave the
suppression list: mail to them is sent again if they are added to a list
again. Their addresses' unsubscribes go too ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)): an
address put on a list again by hand is mailed from the duyuru stream until it
leaves again. A report about their old mail that arrives later finds its row cleared
and suppresses nothing (it locks the row first: README, "Geri dönen posta ve
bastırma listesi").

- **After the erasure.** Keycloak keeps a person in their Groups until the
  erasure's last step, and a service can hold that step up for days. From the
  moment `account_blocks` holds S's erasure, a send leaves S out (no queue
  row, pending or failed) and the inbox writes S no item, whatever the
  notification's type. S is known by the account: a Group's member, a
  notification's `sub`. A send that knows only an address (a list, one mail to
  an address) cannot tell; a row of an address without an account is emptied
  by the recipient sweep. core's deletion notices (`erase_after_send`) go out
  all the same and keep no record.
- **Order.** One transaction under an advisory lock on `request_id`. The steps
  that leave the names findable run first. If mail must be waited for, they
  are committed and the answer is `202` with `Retry-After: 30`; the same
  `PUT` later finishes, the rows keyed by name last. A pending row to the
  person is deleted in the first call. The names are read again on every call
  from the rows that still hold them, so a name only a deleted pending row
  held is not searched for in a later call — a mail in flight would have to
  name the person by that name alone.
- **Answer.** `200 {"request_id","status":"completed","completed_at","counts"}`
  with `counts` = `recipients_deleted`, `list_memberships_deleted`,
  `queue_rows_deleted`, `queue_rows_cleared`, `bodies_cleared`,
  `variables_cleared`, `actor_columns_replaced`, `notes_cleared`,
  `changes_cleared`, `approval_recipients_removed`,
  `approval_recipient_placeholders`, `approval_send_links_deleted`,
  `tracking_events_deleted`, `tracking_links_cleared`,
  `suppressions_deleted`, `inbox_items_deleted`,
  `inbox_items_naming_deleted`, `unsubscribes_deleted`,
  `attachments_deleted`, `history_views_deleted`,
  `device_registrations_deleted`, `schedules_stopped`,
  `schedule_recipients_cleared`, `send_drafts_deleted`,
  `send_draft_recipients_removed`, `push_deliveries_deleted`. The counts
  are what the completing call did; work committed by an earlier `202` call
  is not in them. A repeat, or a concurrent duplicate, returns the stored
  body without doing the work again. Other answers: `202` (above),
  `400 invalid_erasure_command`, `401 erasure_unauthorized`,
  `403 erasure_forbidden`, `404` (ingress), `409 subject_not_blocked`, `503`
  with `Retry-After` (`subject_block_unverifiable`, `access_gate_unavailable`,
  `token_keys_unavailable`, `erasure_store_unavailable`). Errors are RFC 7807
  `application/problem+json` with a fixed `code` and no value from the
  request.
- **Logs.** The body is never logged. Log lines carry the request id and a
  fixed code, a Postgres failure its SQLSTATE only; never the subject, an
  address or a name.
- **Proof.** `account_erasure_receipts` (`request_id`, `completed_at`,
  `counts`) holds no subject and no address. It is the deletion record and is
  kept at least three years; no code path deletes it.

## Backup and restore

A dump taken before an Account erasure brings the erased person's rows back
on restore. That includes the mail queue: mail still `pending` or `processing`
in the dump would go out to the person, and another person's queued mail
could still name them. So SkyNotify restores with its sender paused, closes the
queue the dump brought back without sending it, and only then lets core
replay its erasures ([ADR 0053](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0053-erasure-is-replayed-after-a-restore-from-matching-backups.md)) and turns the sender back on.

`MAIL_SENDER` is `on` (the default, also when unset) or `paused`. Any other
value stops startup. It is a plain environment value, not a secret. It is not a
database flag, because a restored dump would bring back the flag's old value
too. Scaling SkyNotify to zero is no substitute: the replay goes to SkyNotify's
API.

Paused, SkyNotify:

- still puts back to `pending` the `processing` rows whose queue lease has
  run out (`MAIL_QUEUE_LEASE`, 10 minutes by default; README), at startup and
  every fifth of the lease after, as the sender always does. A row within its
  lease is left alone: under Dokploy's start-first deploy the old task is
  still sending what it took. A `processing` row without `claimed_at` (taken
  by an image from before the lease, or from a dump made before it) gets its
  lease started when it is first seen and goes back one lease later;
- starts no dispatcher and no workers, so nothing is sent. Mail sent through
  the API, Keycloak's reset and verification mails among it, is queued and
  stays `pending`;
- logs a warning at startup that names `MAIL_SENDER`. When on, the mailer's
  `Starting up` line carries `"sender":"on"`;
- serves the API, `/ready` and the erase endpoint as usual.
  `GET /v1/mail_tasks/summary` answers `sender_paused: true`.

Pausing alone does not protect the people erased since the dump. Core keeps no
address once an erasure is done. The replay reads the addresses back from the
matching core and Keycloak backups (step 5), but an address the person changed
between two backups is still missed. The person's queued mail to an address the
replay does not have would stay `pending` and go out when the sender comes
back on. Another person's queued mail that names them would keep the replay at
`202`, because only a sent or failed mail's body is cleared. Core cannot say
who the mail was for, so the restored queue is closed by time, not by person.

A SkyNotify dump can be restored only together with a core and a Keycloak dump
taken at the same time: without them the replay has no addresses. The SKY LAB
workspace's `ops/wizards/skynotify-production-dump-wizard.sh` takes all three in
one run.

### The procedure

1. **Pause.** In Dokploy, set `MAIL_SENDER=paused` on SkyNotify and deploy.
   Check that `GET /v1/mail_tasks/summary` answers `sender_paused: true`. The
   container that is running while the dump lands must already be paused:
   an unpaused dispatcher looks at the queue every 10 seconds and would send
   the restored queue as soon as it is there.
2. **Restore.** Just before `pg_restore` starts, write down the time in UTC
   on the host: `date -u +%Y-%m-%dT%H:%M:%SZ`. That is the restore instant,
   `--before` in step 4. Then `pg_restore` the dump.
3. **Deploy.** SkyNotify starts on the restored database, still paused: any
   pending migrations run, and rows the dump held as `processing` go back to
   `pending` once their lease has run out (at once for a dump older than the
   lease; one lease after startup for a row the dump holds without
   `claimed_at`). Step 4 closes them either way. A redeploy in between, by the
   secret rotator for example, stays paused too, since the environment has
   not changed.
4. **Close the restored queue.** On the Dokploy host, run the command in
   SkyNotify's own container (with `sudo` if your user cannot run `docker`), a
   dry run first and then with `--apply`. Set `APP` to the SkyNotify backend's
   App Name in Dokploy, not its display name. Production and sandbox run on
   the same host, so check that `echo` prints the container being restored.

   ```sh
   C=$(docker ps --format '{{.Names}}' | grep "^${APP:?App Name}" | head -n 1); echo "$C"
   docker exec "$C" /app/skynotify-backend queue-close-restored --before 2026-09-26T09:00:00Z
   docker exec "$C" /app/skynotify-backend queue-close-restored --before 2026-09-26T09:00:00Z --apply
   ```

   See below for what it prints.

   Do this step soon after step 3. A paused SkyNotify still acts on the dump's
   scheduled sends whose time has come: it gives up one more than 2 hours late
   and queues its sender the mail that says it could not go out
   (`mail.schedule-failed`). That mail may be misleading, since the send may
   have gone out between the dump and the restore. It is queued after the
   restore instant, so this command leaves it and it goes out at step 6: tell
   those senders.
5. **Replay.** Core replays its erasures ([ADR 0053](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0053-erasure-is-replayed-after-a-restore-from-matching-backups.md)) with its own
   tool, `core-backend replay-from-backup` (core #138): every request
   completed after the dump was taken. Core keeps no address of an erased
   person, so the tool reads each person's addresses from the matching core
   and Keycloak backups, loaded into temporary Postgres databases with no
   network and named by `CORE_SNAPSHOT_DATABASE_URL` and
   `KEYCLOAK_SNAPSHOT_DATABASE_URL`. It sends the normal Erasure command with
   those addresses. Run it on core's side, a dry run first and then with
   `--apply`:

   ```sh
   core-backend replay-from-backup --service skynotify --dumped-at <T>
   core-backend replay-from-backup --service skynotify --dumped-at <T> --apply
   ```

   `<T>` is when the SkyNotify dump was taken: `start_utc` of `skynotify.dump` in
   the dump folder's `MANIFEST.txt`. It is not the restore instant from
   step 2. Expect `200` with a receipt for each request.

   **Do not send a replay with `emails: []` first.** SkyNotify answers a
   repeated `request_id` with the receipt it recorded. An `emails: []` replay
   writes that receipt after erasing only subject-keyed rows, and
   `replay-from-backup` then gets the receipt back, exits 0 and never erases
   the e-mail-keyed rows (core #142). Use `emails: []` afterwards, and only
   for requests `replay-from-backup` reported as FAIL because it found no
   subject in the backups.
6. **Unpause.** Check that `GET /v1/mail_tasks?status=sending` lists no send
   created before the restore instant. Then remove `MAIL_SENDER` and
   redeploy. Only the mail queued since the restore is sent.

### `queue-close-restored`

`skynotify-backend queue-close-restored --before <RFC3339> [--apply]` is a
subcommand of the server's binary. It has no HTTP endpoint. It reads the
environment the server reads (`DATABASE_URL`, `MAIL_SENDER`), which is why it
runs through `docker exec` in SkyNotify's container.

- `--before` is required: an RFC3339 time with its offset
  (`2026-09-26T09:00:00Z` or `2026-09-26T12:00:00+03:00`). A time in the future
  is refused. The rows it acts on are the `pending` and `processing` rows
  queued before that time. A row without `created_at` counts as one of them:
  SkyNotify stamps every row it queues, so only a dump can hold such a row. Rows
  queued at or after `--before`, and every `sent` or `failed` row, are never
  touched.
- Without `--apply` it only counts, and changes nothing. It runs whatever
  `MAIL_SENDER` says, and notes when the sender is not paused.
- `--apply` refuses unless `MAIL_SENDER=paused` in the container, so no worker
  runs beside it. In one transaction it sets those rows to `failed` with the
  error `restore: gönderilmedi`. `attempts` stays as it was, since nothing
  tried them. It prints the same counts for what it closed. Run again, it
  finds `0`.
- It prints counts and times only, never an address, a name or a mail. It
  exits `0` when done, `1` when refused or when the database fails (an apply
  that fails changes nothing), and `2` for a wrong argument or a missing
  `DATABASE_URL`.

A dry run prints:

```text
queue-close-restored: dry run, nothing changed. Add --apply to close these rows.
before: 2026-09-26T09:00:00Z
pending: 41
processing: 0
tasks: 3
oldest created_at: 2026-09-24T18:02:11Z
newest created_at: 2026-09-25T23:40:05Z
scheduled before --before, not gone out: 1
queued at or after --before, left alone: 2
```

- `pending`, `processing`: the rows the dump held that were still to go out.
  After step 3's deploy, `processing` is normally `0`.
- `tasks`: the sends those rows belong to.
- `oldest created_at`, `newest created_at`: when they were queued, in UTC, or
  `-` when there are none. The newest should be no later than the dump. If it
  is later, `--before` is past the restore instant and would close mail queued
  since: correct it before `--apply`.
- `without created_at, counted in: N`: printed only when there are such rows.
- `scheduled before --before, not gone out`: the scheduled sends the dump held
  ([zamanlanmis-gonderim.md](zamanlanmis-gonderim.md)). `--apply` gives them up
  (`fire_failed`, `restored`): one may have gone out, been cancelled or been to
  an erased person since the dump. Whoever still wants it schedules it again.
- `scheduled before --before, fired since: N (rows not sent: M)`: printed only
  when a scheduled send's time came between the restore and this command. Its
  rows are closed like the dump's.
- `queued at or after --before, left alone`: mail queued since the restore.
  It goes out at step 6.
- `note: …`: printed when `MAIL_SENDER` is not paused. `--apply` would refuse.

`--apply` prints the same lines after
`queue-close-restored: closed without sending, error "restore: gönderilmedi".`

### Closed mail afterwards

Each closed send shows as failed (`Başarısız`) in the send list, on the home
screen and in `GET /v1/mail_tasks/summary`. `mail_task_status()` makes a send
failed as soon as one of its rows is (a row skipped for a reserved domain,
`reserved_domain: …`, aside). On a send's page, each closed recipient
is failed with the error `restore: gönderilmedi`. A list send that was partly
out when the dump was taken shows its sent count beside it.

A failed row is final. SkyNotify has no retry for it: neither the API nor the
panel sends a failed row again. To send closed mail again, make a new send:

- to a person: the send form, or `POST /v1/mail_tasks/single`, with the same
  template and values. The address is on the send's page
  (`GET /v1/mail_tasks/{id}/queue?status=failed`);
- to a list: `POST /v1/mail_tasks`. It goes to everyone on the list, including
  those whose mail had gone out before the dump.

Keycloak's reset and verification mails are not sent again: their links are
stale by then, and the person asks again.

Send closed mail again only when you know who it is for. Until the replay has
run, and for an address it missed, the restored database still holds the
addresses of people erased after the dump was taken: their recipients, their
list memberships and the closed rows to them. The closed rows do not show
whose erasure they belong to. A Keycloak group is safe to send to again,
because its members are read from Keycloak at send time and an erased person
is no longer there. A SkyNotify list restored from the dump can still hold an
erased person. For a person, send again only to someone whose account still
exists or who asked for it.

A command that carries the addresses (a replay that read them from the
matching backups, or a request core had not completed when the dump was taken)
finds the person's mail by address as well. It clears the person's closed mail
to them and deletes any mail queued to them since the restore.

## Retention boundaries

Archiving a template or list preserves `mail_tasks`, `mail_queue`, and mailing
list recipient associations. Historical task reads continue to show the source
template/list name. Archived templates and lists cannot be used to create new
mail tasks.

Removing one recipient from a mailing list remains a physical deletion of the
`mailing_list_recipients` relationship row. Queue residue and other transient
worker data remain outside this durable-record lifecycle.

A Mail attachment's file is transient worker data of this kind: kept with its
queue row only until the row is sent or fails for good (see
[Personal data](#personal-data)); its name, type and size follow the send's
content.
