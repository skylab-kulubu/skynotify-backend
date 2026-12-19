# SkyNotify account-access gate

SkyNotify checks the account access gate after the bearer's local
verification (`internal/oidc`: signature against the realm's cached JWKS,
`iss`, `exp`; no call to Keycloak per request) and before any permission
middleware or `/v1` handler. The token alone stays good until its `exp`
(at most 300 seconds after Keycloak issued it): this gate is what cuts a
blocked account off at once. This applies equally to human and
client-credentials subjects. A blocked subject gets a generic `401`
(`WWW-Authenticate: Bearer error="invalid_token"`). A source that cannot be
read gets `503`, `Cache-Control: no-store`, and `Retry-After: 1`.

## Mode and source

Two settings, both read at start (a wrong value stops it, naming the
variable):

- `ACCOUNT_ACCESS_GATE_MODE`: `off` (the default) reads nothing; `log` reads
  and counts, refuses nobody, and logs what `enforce` would have done;
  `enforce` refuses.
- `ACCOUNT_ACCESS_GATE_SOURCE`: what the gate reads.
  - `redis` (the default): core's markers in the shared account-access Redis,
    as before SkyNotify kept a record of its own.
  - `compare`: decides on Redis exactly as `redis` does and reads SkyNotify's
    own record next to it on every check; each check is counted by what each
    side said (`skynotify_account_access_gate_compare_total{redis,postgres}`),
    and a difference is logged (`account_access_sources_differ`, the two
    decisions and nothing about the person).
  - `postgres`: SkyNotify's own record alone. Redis is not configured and
    not connected to.

The own record is written whatever the mode and source.

### Redis (`redis`, `compare`)

In `log` and `enforce` mode these sources require every Redis, auth, mTLS
and timeout setting in `.env.example`. The operation timeout must be between
50 ms and 2 seconds; use 200 ms unless the production network is proven to
need a different bound. A marker's key hashes the issuer with the subject:
the gate takes the issuer from `KEYCLOAK_REALM_URL` (without a trailing
slash, the issuer `/v1` checks tokens against), so production
(`https://e.yildizskylab.com/realms/e-skylab`) reads the keys core writes
today, and a sandbox on another realm reads that realm's markers with the
same image.

Use the shared dedicated Redis deployment, never the CMS or Forms cache. It
must run a pinned Redis version with `maxmemory-policy noeviction`, AOF
persistence, `appendfsync always`, authenticated TLS, and a read-only
SkyNotify ACL. That ACL must be limited to connection/read operations plus the
following key prefixes:

- `skylab:account-access:v1:contract`
- `skylab:account-access:v1:blocked:*`

SkyNotify requires only `GET` and `MGET`; do not grant write, expiry, delete,
unlink, flush, or administrative commands. Mount the client certificate,
private key, and CA certificate read-only at the configured paths, readable by
the container's user (uid 10001; the image does not run as root).

The v1 contract value is `sha256(iss\0sub);marker=1;ttl=none`. Marker values
must be exactly `1` and have no TTL. Redis failure, timeout, a missing or
mismatched contract, and a malformed marker are all `503`.

### SkyNotify's own record (`compare`, `postgres`)

`account_blocks` (migration `20261204230100`), SkyMail's shape: the SHA-256 of
the person's Keycloak `sub` (never the `sub` itself), why (`erasure`;
`disabled` is reserved for core's `core.account.disabled`, which SkyNotify
does not read yet), what wrote it first (`core_event`, `erasure_command`) and
when. One primary-key read per request, bounded at 1 second; a database that
does not answer is `503`. Two writers, whichever comes first:

- **core's event:** `core.account.erasure_started` on `skynotify.core`
  (README "Olaylar"), in the transaction that records the event as consumed.
- **core's Erasure command:** once SkyNotify knows core is erasing the person,
  before anything is erased (below).

An erasure is not undone and Keycloak never gives a `sub` again: an erasure
row has no end. It overrides a `disabled` row, never the other way.

### Readiness and metrics

`/ready` asks the gate in `enforce` mode only: Redis' contract key for
`redis` and `compare`, nothing more for `postgres` (the database is checked
anyway). `?gate=skip`, the container's health check, leaves the gate out
(`docs/health-and-shutdown.md`).

`GET /v1/metrics` (Docker network only, as core's; a request through the
ingress gets a bare `404`) carries
`skynotify_account_access_gate_total{mode,source,decision="allowed|blocked|unavailable"}`
and, for `compare`, the comparison counter above, every series from 0. The
log lines carry the request correlation ID and the decision, never the
subject, a digest, an address or a name.

## Account erasure

With `EVENTS_ERASURE_ENABLED=true`, the `core.account.erasure_requested`
consumer uses the same independent check of core's decision as the HTTP
route below. It commits the `core_event` block before taking the request
lock. A failed claim check, pending send or rolled-back erasure leaves
access blocked. The event handler uses a second database connection for
this block while the consumption transaction is open.

The erase route, `PUT /v1/account-erasures/{request_id}`, is registered
before `/v1`'s `skynotify:access` chain and has its own token rules.

1. The caller's own block (`core-erasure`'s service account, never blocked)
   is read through the gate as on every route: `401` if it is blocked, `503
   access_gate_unavailable` when the source cannot be read. With the gate off
   this step is skipped.
2. SkyNotify must know that core is erasing the person, from core and never
   from the command, so a stolen `core-erasure` secret cannot erase a live
   account (`accessgate.ErasureCheck`):
   - while the gate reads Redis (`redis` or `compare`, in `log` or
     `enforce`): core's marker, as before. No marker is `409
     subject_not_blocked`, Redis down `503 subject_block_unverifiable`;
   - otherwise: a row of the own record with reason `erasure` (core's event
     came first); without one, core is asked (`POST /v1/members/resolve`
     with SkyNotify's service account; core's `members:read`, the way SkyMail
     asks): `erasing`, or `found: false`, is yes; `found` and not erasing is
     `409`; core not answering, or answering `403` while SkyNotify's service
     account lacks `members:read`, is `503 subject_block_unverifiable` with
     `Retry-After: 30` (core tries again; by then its event has usually come).
     Without `CORE_URL` core is not asked.
3. The person is blocked in the own record (`erasure_command`) before
   anything is erased. A failure is `503 erasure_store_unavailable`.

core treats `409` as permanent (manual intervention) and every `503` as
transient. See `docs/data-lifecycle.md`.

## Rollout: from Redis to the own record

1. Release with the defaults (`redis`; the gate's mode unchanged): the own
   record is created and empty; nothing changes on `/v1`.
2. ops: `skynotify.core`, its DLQ, wait queues, `skynotify.retry` and
   SkyNotify's RabbitMQ user (hub `ops/wizards/rabbitmq`). Then
   `EVENTS_ENABLED=true`: core's erasure events fill the own record.
3. `ACCOUNT_ACCESS_GATE_SOURCE=compare` (Redis still decides). Watch
   `skynotify_account_access_gate_compare_total`: every series with
   `redis != postgres` must stay at 0, the erasure commands' checks
   included, until at least one real erasure has gone through.
4. `ACCOUNT_ACCESS_GATE_SOURCE=postgres` with `ACCOUNT_ACCESS_GATE_MODE=enforce`:
   the own record decides, Redis is no longer read, and the Erasure command
   no longer needs core's marker.

Rollback at any step: `ACCOUNT_ACCESS_GATE_SOURCE=redis` and a redeploy. The
own record keeps being written. Whether core keeps its own Redis gate, and
when the shared Redis goes, is core's decision, outside this service.

After the first real deletion, turning the gate off is unsafe. Take SkyNotify
out of rotation and ship a forward fix instead. While `redis` decides, Redis
recovery writes all permanent markers first and the contract key last.
