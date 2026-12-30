# Phase 3 pre-work: one episode refresh

Status: design proposal, not an implemented or approved live action. The user
has authorized Phase 3 preparation; this document does not authorize a live
write, expand the read-only tool policy, or approve any particular target.

Pre-work verification: the pinned loopback disposable stack started and
reported Jellyfin 10.10.7 through its public read-only endpoint. The containers
and volumes were removed after verification. This proves only the disposable
version and pinned setup; it does not verify permissions, write-query behavior,
provider/plugin side effects, completion signals, or the user's live server.

## Candidate action card

| Field | Proposed boundary |
| --- | --- |
| Action | Request a metadata refresh for one existing Jellyfin episode. No other item types or bulk operations. |
| Tier | Tier 3: a separate authenticated admin approval for the exact proposal. Never automatic. |
| Reference contract | Jellyfin **10.10.7** source documents `POST /Items/{itemId}/Refresh`, with a GUID path parameter and query parameters; there is no request body. This is a versioned reference, not confirmation of the user's installed version. [Controller source](https://github.com/jellyfin/jellyfin/blob/v10.10.7/Jellyfin.Api/Controllers/ItemRefreshController.cs). |
| Candidate query | `metadataRefreshMode=Default`, `imageRefreshMode=None`, `replaceAllMetadata=false`, `replaceAllImages=false`, `regenerateTrickplay=false`. This is a proposed contract, not verified behavior or a claim that no image, filesystem, provider, or plugin side effects are possible. |
| Authorization | The reference controller requires `RequiresElevation`; actual credential scope and permissions must be tested on a disposable instance. Do not assume a refresh-only credential is available. |
| Result | The reference controller documents HTTP 204 as queued, not completed, and 404 for an absent item. A 204 supports only **accepted/unconfirmed**, never a success claim. Other version-specific responses require testing. |
| Preconditions | Supported, explicitly verified server version and identity; fresh successful read of the exact episode; unique selection; unchanged reviewed target; valid session and approval; available audit storage; live-actions switch enabled; no conflicting action; rate limit available. Any uncertainty blocks dispatch. |
| Impact | Metadata, artwork, provider/plugin activity, and potentially files can change depending on server configuration. There is no guaranteed repair or automatic undo. |
| Retry and recovery | No automatic retry once dispatch could have begun. Timeout, disconnect, process crash, or ambiguous response must be treated as unknown. The current one-attempt authorization cannot be reset or replaced through the application; any future reauthorization requires a separately reviewed design. |

The reference controller does not expose a `recursive` parameter. Do not add a
guessed parameter or infer non-recursive behavior from its absence. Before
implementing a request, verify the query semantics, child-item scope, actual
side effects, response behavior, and credential permissions against the
installed version and a disposable instance; reject unsupported versions.
If the intended narrow scope cannot be demonstrated, do not implement this
candidate as a live action.

## Preview and approval design

1. A read-only lookup returns candidate existing items. The admin selects one
   exact episode; a model suggestion or title alone never chooses an ID.
2. The server builds a fixed proposal from the verified server identity, item
   ID and type, series/season/episode display information, fixed query, and
   read-only precondition snapshot. The preview shows those details, potential
   external and file effects, uncertain completion, and lack of undo. The UI
   must escape untrusted names and must not render service text as HTML.
3. Give the proposal a unique ID and expiry. A tentative five-minute lifetime
   is a design choice to validate, not an existing feature. A changed target,
   version, fixed query, identity, or relevant precondition invalidates the
   proposal; require a fresh preview and approval, never edit an approved one.
4. Approve, reject, and cancel through distinct authenticated controls in the
   local conversation, never through model output or ordinary chat text. Apply existing loopback,
   host, origin, CSRF-token, and session checks, and require the session that
   approved the proposal to remain valid at dispatch. The existing shared
   password identifies an admin session, not a person; do not record a cookie
   or token as an audit identity. A restart or logout invalidates that session.
5. Before claiming a dispatch, re-read the item and compare the snapshot,
   check the allowlist, expiry, authorization, kill switch, version, rate
   limit, and audit availability. Fail closed on missing or incomplete data.
   The remote item could still change after the final check: this is not a
   distributed transaction and that residual race must be shown to the admin.

Proposed conservative limits, pending review and tests: one in-flight action
per Jellyfin server and at most one dispatch per server per ten minutes.
Enforce these across processes using durable state, counting attempts rather
than only successful responses. A crash or uncertain dispatch must not release
the safety constraint in a way that permits a duplicate. No background queue
may silently retry or execute expired approvals.

## State and recovery design

The lifecycle transition validator and evidence checks are in
`internal/approval`. SQLite-backed proposal, dispatch-claim, and audit storage
are wired to the loopback UI and narrow refresh client, outside the agent tool
registry. `RecoverDispatching` exists and has focused tests, but is not called
automatically at startup. An interrupted `dispatching` record is therefore
still unresolved and must be treated as unknown; do not retry it. Recovery
across concurrent processes and an operator reconciliation procedure remain
open gates.

The deterministic episode-refresh preview builder is also isolated in
`internal/approval`. It accepts Jellyfin 10.10.7 and 10.11.11 and fixed non-replacing
candidate options, and rejects unsupported versions, non-episode
items, missing season/episode numbers, and invalid server, series, or episode
IDs. It does not assert non-recursive behavior; child-item scope remains
unverified. It performs no request and establishes no approval or permission.
The admin preview distinguishes an unsupported server version from a missing
or invalid server identity without displaying raw server data. Only exact
versions 10.10.7 and 10.11.11 pass the preview gate. Dispatch on 10.11.11 is
explicitly blocked, including when the existing live-action gate is on;
other versions require independent review rather than bypassing the check.

Compatibility checkpoint (2026-12-29): a disposable, loopback-only
`jellyfin/jellyfin:10.11.11` container with generated synthetic media was
initialized independently of the live server. Marmalade's exact-ID API-key
lookup and preview passed against its synthetic episode. A direct disposable
refresh request returned 204 for that episode and 404 for a nonexistent ID;
204 proves only queuing, not completion or absence of side effects. The
container was removed. Source comparison of the 10.10.7 and 10.11.11 refresh
controllers found the same request parameters and documented 204/404 outcomes.
Provider/plugin effects, child scope, live credentials, and deployment-specific
permissions remain unverified; this is not approval for live dispatch.

The SQLite state has a default-off live-action setting and a durable one-target,
one-attempt rollout binding. Turning the setting off expires pending
proposed/approved proposals and appends audit events. A claim requires a
matching explicitly configured handler and valid creator session, consumes the
binding atomically, enforces one in-flight attempt and a ten-minute interval
per normalized server, and counts legacy episode-specific server references.
Claims through processes sharing the same current database serialize; the
database-wide switch can also be disabled by another process. Stop older
Marmalade processes before using this gate, since older binaries do not enforce
the binding. A prior attempt in a database without a rollout binding prevents
automatic binding. Restoring
an older database or using a separate database loses these guarantees. There
is no application flow to reset or replace the binding. The controls are not
registered as read-only or write agent tools.

Implementation checkpoint: the loopback web UI places proposal and
approve, reject, cancel, and dispatch controls in a conversation card, after
the user manually enters an exact episode ID. Proposal creation re-reads the
exact Jellyfin episode and system identity, and approval re-reads before
accepting stale-preview changes. The isolated Jellyfin client implements the
narrow refresh POST with fixed query values and no POST retry. A live 204 is
the only explicitly accepted outcome; 404 is definite failure and ambiguous,
timeout, disconnect, or other response outcomes remain unknown. The live gate
and one-attempt binding are separate from the Tier 1 policy ceiling. Dispatch
on 10.11.11 remains disabled; no new live write action is registered.

Persist current proposal state and append-only application audit events in the
same durable SQLite transaction for each transition. A database administrator
can still alter the database; append-only is an application property, not
tamper-proof storage. Use append-only schema migrations and preserve existing
database compatibility. Decide retention and access controls before coding.

| From | To | Rule |
| --- | --- | --- |
| proposed | approved | Valid admin session, exact preview and unexpired proposal. |
| proposed | rejected, cancelled, expired | Record decision; no dispatch. |
| approved | cancelled, expired | Allowed only before an atomic dispatch claim. |
| approved | dispatching | Atomically claim once, reserve the rate limit, and append an attempt event before any network send; require all checks. |
| dispatching | accepted | Only an explicitly verified acceptance response; show accepted/unconfirmed. |
| dispatching | failed | Only a verified definite rejection for which the versioned contract establishes no request was queued. |
| dispatching | unknown | Ambiguous response, timeout, disconnect, cancellation during send, or crash with no durable final outcome. |
| accepted, unknown | verified | Only if an authoritative version-specific completion signal is identified and observed for this exact attempt; an unchanged value alone is not proof. Otherwise remain unconfirmed. |

`rejected`, `cancelled`, `expired`, `failed`, and `verified` are terminal.
`accepted` and `unknown` may be reconciled but must never trigger automatic
resends. The current authorization does not permit any subsequent attempt,
even with a new proposal and approval.
Cancellation after the atomic dispatch claim cannot guarantee that no request
was sent: show that it cannot undo the operation and resolve the attempt
according to the actual response or unknown outcome.

The intended startup recovery must treat persisted `dispatching` attempts as
unknown, including a crash between claim and network send: conservative
uncertainty avoids a duplicate.
Automatic startup recovery is not yet wired, so currently such attempts remain
`dispatching` and block further claims.
If persistence fails before the claim commits, do not send. If a response
arrives but recording it fails, do not report success; recovery must preserve
the unknown state. Keep the kill switch off by default; enabling it is an
explicit operator step. Turning it off blocks new claims and invalidates
pending approvals, but cannot undo a request already claimed or sent.

Audit records should use bounded action/outcome fields, timestamps, proposal
and attempt IDs, an internal session reference, and the minimum target
reference needed for recovery. The target reference is sensitive: protect it
with local database permissions, exclude it from routine metrics/logs, and
define retention, deletion, backup, restore, and database-full behavior before
implementation. Never persist credentials, raw provider errors, or prompts in
the audit. Session references must not permit session replay.

## Work before any live implementation

- Fix the failing CI dependency gate and obtain a green run for the actual
  changes; resolve the remaining Phase 2 evaluation and telemetry gates.
- Verify the exact deployed Jellyfin version and the action contract with a
  disposable server. Do not inspect or contact the user's live instance as
  part of this design work.
- Review the query, scope, effects, permission requirements, rate limits,
  approval UX, retention, recovery, and supported-version strategy with the
  user. Obtain separate approval before implementing live write calls.
- Build fake-model and disposable-service tests for ambiguous selection,
  injection, stale previews, session logout/restart, concurrent approvals,
  cancellation and expiry races, kill switch, storage failure, and every
  crash/send/response boundary. Assert no duplicate send and no false success.
- A real action requires a further, separate approval for one exact target
  after disposable testing; design or implementation approval is not enough.
