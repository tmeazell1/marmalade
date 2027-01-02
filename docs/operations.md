# Operations runbook

Commands assume PowerShell in the repository root with your environment loaded
(`. .\load-env.ps1`). Marmalade never reads `.env` itself.

## Everyday commands

Household account management is under development. The `users` commands create
accounts in the state database. Reset, disable and revoke invalidate sessions
in the experimental household server; they do not control the admin server.
Do not expose either server remotely.

For development, `marmalade users --add "Name"` creates an account and prints a
generated password once. `--reset "Name"` generates a new password;
`--disable "Name"`, `--enable "Name"`, `--revoke "Name"` and `--list`
manage account status and the credential version used by future sessions.
Run only one operation at a time. Resetting a disabled account leaves it
disabled. The generated password does not expire or require changing on first
use; protect the terminal output and state database. Names may contain letters,
numbers, spaces, apostrophes and hyphens, up to 40 characters and 128 UTF-8
bytes; they need at least one ASCII letter or digit and must produce distinct
requester labels. These commands
upgrade the state schema; back up first and restore the backup to roll back to
an older binary.

For local testing only, this starts the separate, read-only household interface
at the displayed `/family` address:

```powershell
go run .\cmd\marmalade serve --household-loopback --disable-live-series-add
```

Omitting the disable flag enables the
existing default series-add flow after confirmation, subject to its gates.
The prototype has backend account authentication and CSRF checks, but it is
not approved for family deployment until the actual Ultra route and the
remaining rollout gates are checked.

## Household authentication boundary

The household handler requires a valid Marmalade account session for every
sensitive API operation, whether the request arrives through Nginx or directly
from another process on the shared host. Loopback binding, Nginx authentication,
source addresses, and forwarded headers are not user authentication. The
sign-in page carries a signed token that expires after an hour; signed-in
requests use a session-bound CSRF token. Both also require the exact `Origin`.
Server-side sessions are revocable, last at most 12 hours, and end on restart.
In proxy mode the session cookie is `Secure`, `HttpOnly`, and
`SameSite=Strict`, scoped to the configured household path. Upstream service and
model keys stay in the backend.

For the HTTPS route, `serve` accepts `--public-origin https://<public-host>`
and an optional `--base-path /<path>`; both are valid only with
`--household-loopback`. A public origin also requires `--tls-cert` and
`--tls-key`: Nginx connects over HTTPS and accepts only that certificate, so
another user who takes the port while Marmalade is down gets an error page
instead of publishing a fake sign-in. The path must be preserved through Nginx so Marmalade
can validate and strip it. Nginx must set (not pass through an untrusted
client-supplied value for) `X-Marmalade-Client-IP`; Marmalade uses that header
only for per-IP login throttling, never for identity or authorization.
`deploy/ultra/verify.sh` checks the published route. It passed against real
Nginx with TLS in a disposable container, not yet against Ultra. HSTS is
optional and left off because it applies to every port on the hostname.

Unix-domain sockets could add transport isolation if Nginx can reach a
per-user socket with suitably restrictive permissions. Ultra's Nginx support,
worker identity, and socket permissions have not been verified. The service
uses loopback TCP; a socket would be an additional barrier, never a replacement
for backend account authentication.

## Linux build artifact

CI uploads an amd64 Linux binary, `SHA256SUMS`, and `SOURCE_REVISION` as a
workflow artifact. After downloading it, run `sha256sum -c SHA256SUMS` inside
its directory and compare `SOURCE_REVISION` with the intended commit. This
detects a damaged download; it does not independently establish who built the
artifact. CI does not deploy it, and the household server is not yet approved
for remote access.

## Backups and restore preparation

`marmalade backup --state-db <state> --budget-db <budget> --output <new-dir>`
creates a new private directory with SQLite snapshots named `state.sqlite` and
`budget.sqlite`. It uses `VACUUM INTO`, so committed WAL data is included, and
runs SQLite integrity checks before writing `COMPLETE`. It refuses an existing
output directory. A failed command may leave an incomplete directory; never
use a backup without `COMPLETE`. Keep backups private: they contain household
history, account data, audit records and model spending.
The directory and file modes are restricted on POSIX systems; on Windows,
ensure the containing folder's access-control permissions are private too.

The two databases are captured separately, not as one atomic snapshot. Stop
all Marmalade processes before taking a backup for migration or rollback.
For recovery, first stop all instances and preserve the existing databases.
Check for `COMPLETE`, copy both backup databases into a new private directory,
and point the matching binary at those copies using `--state-db` and
`--budget-db`. Start in read-only mode first and verify accounts and budget
before enabling anything else. Older binaries may refuse newer schemas; use a
backup from before the upgrade when rolling back.

A restored backup cannot contain additions or spending recorded after it was
taken. Check Sonarr and reconcile that missing period before enabling additions;
do not use an older backup to bypass an unknown or in-flight add. Check model
spending against the provider as well. If the Sonarr URL changes, the
series-add endpoint binding also needs the migration handling in Phase 5.4 of
the plan; do not edit the database to bypass it.

For recurring backups, `deploy/systemd/marmalade-backup.timer` runs the
timestamped `--output-root` mode daily at 04:00 UTC, with a randomized delay
and 30-day retention. It removes only expired, complete Marmalade snapshots
inside its private backup root; incomplete snapshots are retained for review.
The timer is not enabled automatically. Verify the unit on the slot before
enabling it, then use `systemctl --user enable --now marmalade-backup.timer`
and check `systemctl --user list-timers marmalade-backup.timer`.

The timer's pair of snapshots is not atomic. Stop Marmalade before taking a
one-off backup for migration or rollback. The timer does not verify a restore
on the slot.

## Ultra deployment

The [household beta runbook](household-runbook.md) covers installing, publishing,
checking, operating and removing the slot deployment. `deploy/ultra/` holds the
packaging, install, Nginx and verification files; `deploy/systemd/` holds the
user units. `package.ps1` builds from your working tree and reads no secrets.
The service starts read-only until `MARMALADE_SERVE_FLAGS` is cleared. It logs
to `~/.local/state/marmalade/marmalade.log` and uses the default database
location, `~/.config/marmalade/`, so owner commands need no `--state-db`.
Nothing is enabled or published by the installer. Unix-domain socket support on
Ultra is unverified; the service uses loopback TCP.

The owner's pause, `marmalade additions --disable`, takes effect immediately and
survives restarts. `additions --enable` removes it; additions resume at the next
start. An addition already being sent may still finish.
| Command | Use |
| --- | --- |
| `go run .\cmd\marmalade check` | Are all six services reachable and authenticated? |
| `go run .\cmd\marmalade audit` | One-off health and library report. Add `--json` for machines. |
| `go run .\cmd\marmalade watch` | Monitor every 5 minutes; add `--notify` for phone alerts. |
| `go run .\cmd\marmalade chat` / `serve` | Read-only chat tools in the terminal / loopback web UI; separately gated live actions are optional |
| `go run .\cmd\marmalade budget` | Model spending, pending reservations, and usage by model |
| `go run .\cmd\marmalade eval` | Scripted evaluation (no network, no cost) |

While chat is running, its owner-facing logs warn once per process and UTC month
when settled model spending reaches 80% of the monthly budget, and separately
when spending plus unsettled reservations reaches 80%. Reservations can later
decrease, so the latter is an early warning rather than final spending. These
are log warnings, not phone notifications.

## Reading results

`audit` and `watch` report a status:

- **complete**: every check finished. No findings genuinely means nothing was found.
- **partial**: some checks failed or were truncated. Findings are real, but
  anything under "Incomplete checks" is unknown, **not** healthy. A service outage
  is reported as a critical finding and also makes the run partial.
- **timeout**, **failed**: nothing completed. Treat the result as no information.
- **unsupported**: the service lacks that data (for example, an older version).

A finding is only ever marked resolved by a completed check. A failed or
truncated check leaves it open.

Chat tool results use the same outcome vocabulary. The terminal and web tool
traces show **completed** for `complete`, or **partial**, **unsupported**,
**timeout**, or **failed**. A completed tool describes the evidence returned,
not the health of the service. Missing or invalid result statuses fail the
tool call rather than being reported as completed.

For paginated tools, a single result is partial if more pages exist or if it
is not page 1; a final page alone does not establish that earlier pages were
read. Title search also reports each source's outcome: one failed source
makes the combined result partial, while failures of both sources report the
most severe outcome. Library comparisons are partial when scans, identifiers,
or returned match lists are incomplete. These outcomes indicate collection
coverage, not a guarantee that every bounded text field is untruncated or that
the changing services provided a consistent snapshot. An unsupported outcome
can include an HTTP 404, which may instead mean a requested item was missing.

Series-catalog lookup can send the searched title through Sonarr to an external
metadata provider. A missing TVDB-ID match is not proof that no duplicate
exists. The chat model can prepare a five-minute, session-bound confirmation,
but cannot send an add itself. Confirmation rechecks Sonarr settings, the
selected title and the hidden request, including the destination path.
Proposal and audit records persist in the local state database beyond expiry
or sign-out; they include the redacted preview, series ID, settings, and a
session reference, but not the destination path or API key.

### Experimental live series additions

With your existing process environment configured, start the loopback UI:

```powershell
go run .\cmd\marmalade serve
```

Ask chat to add a series, verify the displayed title and year, and choose
**Add series** or **Cancel**. The server requires exactly one `Any` quality
profile and accessible destination ID 1; correct these in Sonarr if missing
or ambiguous. It uses regular-season monitoring (excluding specials), monitors
new seasons, uses season folders, and searches for missing episodes.
**Search can start downloads.** Sonarr must report version 4.0.19.2979 at every check.
An accepted response does not establish refresh, download or import completion.
The add queues a refresh and disk scan; other Sonarr settings can still cause
activity. Unknown outcomes require checking Sonarr manually; never retry
automatically. The model can prepare, but cannot confirm, the live operation.

After an accepted outcome, a previously added series can be added again with
a new confirmation if a fresh Sonarr check shows it is absent. An in-flight
or unknown series outcome still blocks further dispatches, including retries.
Concurrent attempts that finish after the Sonarr check also block a stale retry.
To clear an unknown or interrupted addition, check Sonarr's Activity page, then
review it with the same state database and `SONARR_URL`:

```powershell
go run .\cmd\marmalade additions            # show stuck additions; changes nothing
go run .\cmd\marmalade additions --confirm  # record the review and unblock
```

The command only reads Sonarr and never resends. It records the addition as
verified if Sonarr lists the series now, otherwise as failed, after which you
can ask chat to add it again. An attempt less than two minutes old cannot be
reviewed because it may still be in flight.

These barriers cannot protect against direct Sonarr writes, other applications,
other state databases, or restoring an older backup. External writers can race
the final duplicate check. Do not delete or replace state to bypass this
barrier; preserve it for review. The schema upgrade is append-only and older
binaries refuse the upgraded database.

The target is bound to a fingerprint of the configured Sonarr URL, not a
stable Sonarr instance identity. HTTPS must use certificate verification;
plain HTTP is permitted only to a literal loopback IP without a proxy. The
fingerprint is stored in the database and an operator might infer the URL from
it. Protect the endpoint and database and check the actual server; replacing a
server at the same endpoint is not detected. If the endpoint is ineligible,
`serve` reports that live additions are unavailable; chat cannot prepare an add.
Use `additions --disable` to pause additions immediately and across restarts;
`serve --disable-live-series-add` only affects that run. Neither can recall
a dispatch already claimed. The optional exact-target legacy rollout remains
available with its original flags and no-search, one-attempt limits. The
Jellyfin rollout and default series additions cannot be active together. Independent
security/privacy review and broader deployment remain outstanding.

#### Free-space gate

Before preparing an addition, and again when you confirm it, Marmalade reads
Sonarr's disk space for the destination and refuses when less than 3% is free
(`MARMALADE_MIN_FREE_PERCENT` changes the threshold). It also refuses when the
destination's drive cannot be read. Sonarr lists a drive only if it already
holds a series or is an ordinary fixed disk, so an empty library in a container
can be refused: check that the drive appears under Sonarr **System → Status →
Disk Space**. If only a parent volume such as `/` is listed, its numbers are
used and may not describe the media drive. The gate is a floor, not a
reservation; a search can queue more than the remaining space. On a shared
host, Sonarr may report the whole disk instead of your account quota. This has
not been checked on Ultra.cc.

#### Ultra.cc account quota

On a shared host, Sonarr reports the server's disks, not your allowance.
To gate on your allowance, install Ultra's unofficial
[Storage/Traffic API](https://docs.ultra.cc/unofficial-ssh-utilities/storagetraffic-api-endpoint)
script over SSH and set `ULTRA_API_URL`
(`https://username.hostname.usbx.me/ultra-api`) and `ULTRA_API_TOKEN`. The
quota then replaces Sonarr's disk reading, and an unreadable quota refuses the
addition. `serve` prints the free percentage, or the error, at startup.

You can also ask the chat "how much space is available?". It reads the same
quota and reports the free amount, percentage, and whether additions are blocked.
Without these settings it says the account allowance is unknown.

The script exposes an HTTPS endpoint on the public internet, protected by that
token; it returns storage and traffic figures only. Treat the token as a secret.
It allows two quota requests a minute, so Marmalade reuses a reading for up to
60 seconds. Uninstall the script if you stop using it.

#### Who's asking

Set `MARMALADE_HOUSEHOLD_NAMES` (for example `Alex,Mary Jo`; at most 20) to
require a name on the confirmation card. The series is tagged
`added-by-<name>` in Sonarr, creating the tag if needed, and the same label is
stored in the local approval audit. The choice is self-declared, not a login:
anyone using the chat can pick any name. Without names, nothing is tagged. A
tag may remain unused if a later step refuses the add.

For the opt-in Sonarr contract test, install Docker and pull the pinned image:

```powershell
docker pull lscr.io/linuxserver/sonarr@sha256:24acea2956a0ccb11f103877d9f4f8576600fb34bff34820ed749c2256dab89f
$env:MARMALADE_SONARR_CONTRACT_TEST = "1"
go test -p 1 .\internal\chat .\internal\clients\sonarr -run '^TestDisposableSonarrSeriesAdd' -count=1 -timeout=4m -v
Remove-Item Env:\MARMALADE_SONARR_CONTRACT_TEST
```

These tests each start and remove a container, expose a random port only on
loopback, and use temporary configuration and media storage. They check that
no indexers or download clients are configured, but contact Sonarr's external
metadata provider for a public TVDB fixture. They do not use or test the
production Sonarr instance. An interrupted Docker process may require manual
cleanup of a test container.

The audit summary counts findings and incomplete check error reports, and
lists services with observed HTTP retries or timeouts during that run. Error
reports can include repeated scopes and do not count checks skipped because a
prerequisite failed. An audit can be complete and still have findings, or have
a timeout on an attempt that later succeeds.

`http://127.0.0.1:8788/healthz` (watch) returns 503 when no run has finished
yet, the last run is more than two intervals old, no check completed, or alert
delivery is failing. It also returns 503 for any incomplete check or failed
run, including persistence errors or a failed opt-in trace output. A service
outage can make a run incomplete and therefore degrade health. It includes the
last run's ID and status but no findings. An unexpected health-listener failure
stops the watcher with a nonzero exit. An observed metrics-export failure also
degrades health until a later successful scrape.
`watch --once` exits nonzero when any check is incomplete or the run fails.

## Watch metrics

Run `go run .\cmd\marmalade watch --metrics` to enable Prometheus metrics at
`http://127.0.0.1:8788/metrics`. They share the health listener, which accepts
only a numeric loopback address. Metrics are disabled by default and cannot be
used with `--once`, `--test-notification`, or an empty `--health-addr`.
Stop the watcher or restart it without `--metrics` to disable them.

The endpoint has no authentication or TLS. It is for local scrapers only:
do not forward or proxy it remotely. A remote collector would need a separate
review of authentication, TLS, firewall rules, and data retention.

The current process reports watch run outcomes and durations, the time of its
last complete run, service HTTP attempt outcomes and durations, active
persisted finding counts by severity and check category, and notification
delivery outcomes. Labels are fixed categories; titles, paths, URLs,
credentials, and IDs are excluded. Counters and the last-complete timestamp
reset when the process restarts. The finding snapshot is populated after the
first successful state update and includes findings from incomplete scopes.
Before that, finding samples are absent and the snapshot timestamp is zero;
use the snapshot timestamp to detect stale counts.
## Chat metrics

Run `go run .\cmd\marmalade serve --metrics-addr 127.0.0.1:8789` to expose
chat metrics at `http://127.0.0.1:8789/metrics`. This is a separate,
unauthenticated numeric-loopback listener, disabled by default; do not proxy it
remotely. Restart `serve` without the flag to disable it. Watch and chat are
separate processes and need separate scrape targets.

Chat reports service attempts, tool and model call outcomes and durations,
provider-reported token counts, and successfully settled conservative ledger
charges. Charges are local estimates, **not provider invoices**; an exceeded
reservation may include the ledger's blocking sentinel. Token counts can
include reported usage from a request whose settlement failed. Metrics are
process-local and reset on restart. A metric with labels has no sample until
the corresponding event occurs; an empty scrape is possible before activity.

Watch logs a bounded `watch_run` event with status, counts, and failure stage.
Run `audit` for detailed check results; those results can contain private data.
If logging fails after a notification was sent, delivery may be retried.

If chat history cannot be saved or retained, chat displays the answer when
available along with an error; do not assume the exchange was saved. The
model request may already have incurred a charge.

The optional [Grafana dashboard](marmalade-dashboard.json) can be imported into
a local Grafana instance using a Prometheus data source that scrapes both
endpoints. Its service success ratio is based on observed request attempts,
not continuous availability, and has no sample when there are no attempts.
It shows estimated ledger charges and provider-reported tokens, not
provider-reported monetary cost. Configure Grafana and Prometheus access,
retention, authentication, and TLS separately before any remote exposure.

## Local traces

Add `--trace` to a command to emit privacy-bounded OpenTelemetry spans as JSON
events on stderr, alongside other diagnostic logs. Tracing is disabled by
default; there is no remote exporter. Spans contain random trace/span IDs,
timestamps, duration, and fixed command/service/tool/outcome attributes, not
prompts, responses, titles, paths, credentials, or request URLs. The span IDs
are separate from the existing log and budget correlation IDs. Command, watch
run, turn, tool, and model-request spans also carry their corresponding random
correlation IDs where available, so they can be matched to logs or records.

Treat captured diagnostic files as private: other plain-text diagnostics can
still contain sensitive information. A trace-output failure fails the affected
operation and degrades watch health; subsequent traced model calls are blocked.
It can occur after a notification or model request was already sent, so a
failed operation does not prove that no external action occurred. Omit
`--trace` on restart to turn tracing off.

## Checking spend

`budget` prints the month's estimate, the unsettled reservations, and per-model
usage. To compare with OpenAI, open the usage page for the same UTC month and
compare **token counts**. OpenAI is authoritative for billing; the local
estimate is deliberately conservative and covers only this ledger.

Operator-verified rows have no token data. An "above reservation" count means
the provider reported more usage than reserved; further calls stay blocked until
you review it. Keep OpenAI's own hard limit enabled.

To reconcile an interrupted request (after verifying its cost in OpenAI's usage
records, at least five minutes after it started):

```powershell
go run .\cmd\marmalade budget --reconcile <id> --verified-cost <usd> --confirm
```

New pending reservations include the same random request ID as the
`model_request` diagnostic log. Older reservations have no request ID.

## Live model evaluation

```powershell
go run .\cmd\marmalade eval --live --scenario general-capabilities   # prints worst-case cost; sends nothing
go run .\cmd\marmalade eval --live --scenario general-capabilities --confirm
```

It uses synthetic data only, goes through the normal budget ledger, and one run
is not a quality benchmark: model answers vary. A scripted run proves the
harness and policy, not model judgment. Live reports count provider-request
failures and estimate the cost of reported usage at the local conservative
rates. They exclude unreported usage and are not invoices or necessarily the
settled ledger charge. With `--json`, the preflight estimate goes to stderr and
the report goes to stdout.

## Runtime limits

Service requests time out after 10 seconds per attempt. GET requests retry up
to twice after transport failures or HTTP 5xx responses, with 200 ms and 400 ms
backoffs; other methods are not retried. Response-body read failures are not
retried. Audit has a 10-minute deadline, and a watch run is limited by its
configured interval. Chat model requests time out after 45 seconds; a chat
session serializes turns and allows three tool rounds with three calls each.
Web shutdown cancels requests and waits up to five seconds.

Monitor queue/history scans stop after ten pages; chat tools return pages of at
most 20 items, and a library comparison scans at most 500 Jellyfin items.
Incomplete scans are not proof of absence. These limits are implementation
defaults, not guarantees that a changing service supplied a consistent view.

## Stopping things

| To stop | Do |
| --- | --- |
| Model calls | Stop `chat` / `serve` / `eval --live` (Ctrl+C) |
| Alerts | Restart `watch` without `--notify` |
| Metrics | Restart `watch` without `--metrics` and `serve` without `--metrics-addr` |
| Traces | Restart the command without `--trace` |
| Web access | Stop `serve`; it only listens on `127.0.0.1` |
| Monitoring | Stop `watch` (Ctrl+C; state is saved after every run) |

Run one `watch` per state database. A watcher and chat can share the database;
concurrent write transactions serialize, and storage errors are reported.

## Backup, inspect, reset

Stop Marmalade first. Back up by copying the whole directory
(`%APPDATA%\marmalade\`), including any `-wal` and `-shm` files:

```powershell
Copy-Item "$env:APPDATA\marmalade" "$env:USERPROFILE\marmalade-backup-$(Get-Date -Format yyyyMMdd)" -Recurse
```

Inspect read-only with the `sqlite3` CLI if you have it:

```powershell
sqlite3 -readonly "$env:APPDATA\marmalade\state.sqlite" "SELECT run_id, status, findings FROM runs ORDER BY id DESC LIMIT 5;"
```

Reset chat history only: set `MARMALADE_HISTORY_DAYS=0` and run `chat` once.
Reset watch state: delete `state.sqlite*`. Effect: open findings alert once
again, stall timers restart (so stalls are detected 15 minutes later), and chat
history is lost.

**Do not delete `budget.sqlite` casually.** It is the spending record; without
it the monthly limit restarts from zero. If you must recreate it, first check
OpenAI's usage for the month and set `OPENAI_MONTHLY_BUDGET_USD` to what remains.

## Upgrades and recovery

Databases upgrade automatically and transactionally on startup, and each
upgrade step either completes or leaves the database at the previous version.
A database written by a **newer** release is refused (no silent downgrade).
Before upgrading, take a backup. To roll back, stop Marmalade, restore the
backup, and run the older build.

If a database is corrupt (`database disk image is malformed`): stop Marmalade,
move the file aside, restore the latest backup, or for `state.sqlite` accept the
reset effects above. Never overwrite `budget.sqlite` without keeping a copy.

## Network and access

The web chat is plain HTTP on `127.0.0.1` with a password, 12-hour sessions, and
lockout after five wrong passwords. It is not safe to expose or forward. Remote
or phone access needs TLS, per-user accounts, and role limits designed first
(Phase 4). The `/healthz` and optional `/metrics` endpoints are also loopback-only.
