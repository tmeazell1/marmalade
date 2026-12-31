# Marmalade

An agentic helper to manage and organize a personal media hosting server.
Phase 1 is strictly read-only against the media services: it checks,
audits, monitors, and answers questions, but never changes them.

```text
 you ──► CLI or web chat (password, loopback only)
              │
              ▼
        agent loop ──► OpenAI (budget-capped)
              │ admin-only, validated tool calls
              ▼
        read-only tools ──► Sonarr · Radarr · Jellyfin · Prowlarr · SABnzbd · qBittorrent
              ▲
 audit ──► monitors + reconciler (deterministic, no LLM)
 watch ──► monitors ──► SQLite findings ──► console / ntfy
```

## Quick start

Install Go, then copy `.env.example` to `.env`, fill it in, and in your own
PowerShell terminal run:

```powershell
. .\load-env.ps1
go run .\cmd\marmalade check    # verify each service
go run .\cmd\marmalade audit    # one-shot health and library report
go run .\cmd\marmalade watch    # monitor every 5 minutes
go run .\cmd\marmalade chat     # terminal chat
go run .\cmd\marmalade serve    # web chat at http://127.0.0.1:8787
```

Alternatively, pass `--config path\to\config.yaml` after a command to load a
YAML mapping whose keys match `.env.example`. Environment variables take
precedence, including empty values. Keep any configuration containing secrets
private and outside version control. The app does not load an environment file
itself.

Each service requires its URL and credentials. `check`, `audit`, and `watch`
do not use OpenAI. Credentials and service URLs are not printed.

## Audit

`audit` runs the monitors once and compares Sonarr and Radarr with Jellyfin by
TVDB and TMDB ID, never by title. It reports:

- unreachable services, failed downloads, import problems, arr health
  warnings, disabled Prowlarr indexers, and disks under 10% free (critical
  under 5%);
- items with files that Jellyfin is missing, Jellyfin entries unknown to
  Sonarr or Radarr, entries without an external ID, per-season episode count
  differences, title drift (a shifted season is one finding), and folder
  mismatches. A different library root is summarized once.

"Library integrity" is matched items divided by all items with files plus
unmatched Jellyfin entries. The report starts with an **audit status**:
`complete` means every check finished; `partial`, `timeout`, or `failed` means
some did not, and those checks are listed under "Incomplete checks" (the
command then exits nonzero). No findings from an incomplete check does not mean
healthy. The summary includes the findings count, the number of incomplete
check error reports, and services with observed retries or timeouts. Error
reports are not a count of skipped checks; a service can time out on one
attempt and succeed on a later one. Use `--json` for machine-readable output.
Example with invented data:

```text
SEVERITY  SOURCE   FINDING                                          DETAIL
warning   sabnzbd  Failed download: Example.Show.S01E04             Repair failed, not enough repair blocks
warning   sonarr   Season 2 of Harbor Lights appears shifted by +1  2 of 3 differing Jellyfin titles match the Sonarr episode +1 positions away.
warning   radarr   Movie missing from Jellyfin: The Paper Kite      Radarr has a file (TMDB 2002), but Jellyfin has no matching movie.

Library integrity: 50.0% (1 of 2 items matched)
Audit status: complete
Findings: 3
Incomplete check reports: 0
Services retried: none observed
Services with timeouts: none observed
Stalled downloads are only detected by watch, which compares progress over time.
```

## Watch and alerts

`watch` runs the monitors immediately and then every five minutes
(`--interval` or `MARMALADE_WATCH_INTERVAL`). It also reports downloads with no
progress for 15 minutes (`--stall-after`). `importPending` alone is reported
only after it persists that long. Each problem alerts once, repeats every 24
hours while it lasts, and sends a resolved notice when a completed check no
longer sees it. A failed check never resolves anything.

Findings are printed locally with details. To also push to your phone, choose a
long random ntfy topic, subscribe to it in the ntfy app, and set `NTFY_TOPIC`
to the topic name (or a self-hosted HTTPS topic URL). Then:

```powershell
go run .\cmd\marmalade watch --test-notification
go run .\cmd\marmalade watch --notify
```

ntfy messages contain only counts, severity, service, and problem type (for
example `new: warning failed download (sabnzbd) x2`), never titles, paths, or
details. The first run may report many existing problems, such as old failed
SABnzbd history entries; clear them in the app to resolve them. Failed
deliveries are retried on the next run.

`http://127.0.0.1:8788/healthz` returns 200 only after a recent, complete
run with successful persistence and alert delivery; otherwise it returns 503.
A service outage can make a run incomplete. Health includes the last run's ID
and status, not finding details (`--health-addr ""` disables it). `--once`
runs a single cycle and exits nonzero for incomplete checks, which suits an
external scheduler; stall detection needs runs less than three intervals apart.
State is stored in `%APPDATA%\marmalade\state.sqlite` (`--state-db`) and is
upgraded automatically; a database from a newer release is refused. Run only
one `watch` process per state database. Each run is recorded with a random run
ID and its status.

For opt-in Prometheus watch metrics, run `watch --metrics`. For chat metrics,
run `serve --metrics-addr 127.0.0.1:8789`. Both endpoints are loopback-only,
unauthenticated, disabled by default, and process-local. Add `--trace` to
write privacy-bounded local spans to stderr. See [operations](docs/operations.md)
for limitations, failure behavior, and the optional dashboard.

## Read-only integration clients

Typed Go clients cover the Sonarr, Radarr, Prowlarr, Jellyfin, SABnzbd, and
qBittorrent endpoints in `internal/clients`. The clients perform no
media-service writes; qBittorrent uses a login POST for its session.

Paginated methods return one page, including the service's reported total.
Sonarr and Radarr use one-based page numbers; Jellyfin and SABnzbd use
zero-based offsets. Callers must request additional pages when needed. Page
sizes are limited to 1,000, and response bodies to 32 MiB; oversized responses
return an error rather than truncated data.

## Read-only chat

The read-only registry provides service health, download queues, failed
downloads, missing episodes, disk status, ID-based library comparison, indexer
status, title search, series-catalog lookup, and episode listings. Calls are restricted to the admin role and
return bounded, timestamped results with pagination or scan-completeness
information. Chat can also answer general questions and provide manual
troubleshooting guidance without calling a tool. Claims about the actual
setup should be checked against tool results; the model may still be wrong.
Tool traces distinguish completed, partial, unsupported, timed-out, and failed
evidence; see [the operations runbook](docs/operations.md#reading-results).

Title search checks Sonarr and Jellyfin for shows, or Radarr and Jellyfin for
movies. It returns candidates separately for each service, including available
external IDs and years; similar names alone do not prove entries are the same.
Sonarr and Radarr match normalized titles and alternate titles; Jellyfin uses
its own search. Results are paginated, and a service error or no match does not
prove an item is absent. Season lookups filter by season before returning
episodes; Sonarr reports which episodes have files, while Jellyfin reports
non-missing library episodes. These are service-reported states, not filesystem
or playback checks.

Ask the loopback chat to add a series, then confirm the title and year in the
conversation. The model searches Sonarr's catalog and can request a confirmation;
only your confirmation sends an add. Search may contact an external metadata
provider, and missing matches do not prove that no duplicate exists. The add
uses the `Any` profile, accessible destination 1, regular-season monitoring
(excluding specials), new-season monitoring, season folders, and missing-episode
search. **Search may start downloads.** The required profile and destination
must exist. Sonarr acceptance does not confirm download or import.
If you remove a previously added series from Sonarr, a new confirmed request
can add it again after checking that it is absent.
Additions are refused when the destination drive has less than 3% free or cannot
be read (`MARMALADE_MIN_FREE_PERCENT`). On Ultra.cc, set `ULTRA_API_URL` and
`ULTRA_API_TOKEN` to measure your account quota instead; you can then ask the chat
how much space is available. Set `MARMALADE_HOUSEHOLD_NAMES` to ask
who is requesting and tag the series `added-by-<name>` in Sonarr.

Live series additions are enabled by default for an eligible Sonarr endpoint.
Terminal and family chat remain read-only. See the
[operations runbook](docs/operations.md) for side effects, limitations, and
recovery guidance.

Set a positive `OPENAI_MONTHLY_BUDGET_USD` and the existing OpenAI key in
your process environment. `OPENAI_MODEL` is optional and defaults to
`gpt-6-luna`; other models are rejected until they have an approved budget
pricing profile. Then, in your own PowerShell terminal:

```powershell
go run .\cmd\marmalade budget
go run .\cmd\marmalade chat
go run .\cmd\marmalade serve
```

In the terminal chat, `/clear` starts a new conversation and `/quit` exits.
Web chat listens only at `http://127.0.0.1:8787`; use Ctrl+C to stop it.
`serve` requires `MARMALADE_WEB_PASSWORD` (at least 12 characters). Sessions
last 12 hours, end when the server restarts, and five wrong passwords lock
sign-in for a minute. The connection is plain HTTP on loopback: do not expose
or forward it to other machines; remote or household access needs reviewed
authentication, secure transport, and deployment controls first. Chat responses
omit tool traces from the visible conversation. A completed tool call may still report that an individual service
was unavailable.

The model keeps only the current conversation in memory. Questions, answers,
and tool summaries are also saved to the state database for 30 days
(`MARMALADE_HISTORY_DAYS`; `0` disables saving and deletes saved history).
Configured secrets are redacted before saving, but titles and paths are kept.

Sample with invented data:

```text
You: Did the second season of Harbor Lights import correctly?
  Tool: search_titles (sonarr+jellyfin) completed in 210 ms
  Tool: get_season_episodes (sonarr) completed in 95 ms
  Tool: get_season_episodes (jellyfin) completed in 120 ms
Marmalade: Sonarr reports files for episodes 1-3 of season 2, and Jellyfin
lists the same three episodes. I checked library records, not playback.
```

Each model call reserves a conservative maximum cost in a local SQLite ledger;
settled usage is charged conservatively rather than as an exact invoice. The
default ledger is `%APPDATA%\marmalade\budget.sqlite` on Windows. Use the same
ledger for every Marmalade process; `--budget-db` can select an alternative
path. Settled usage resets by UTC month and the limit only covers calls using
that ledger. Keep the ledger and its sidecar files outside the repository. An
interrupted or unaccounted request keeps its reservation across months until
reconciled; `budget` displays unsettled reservation IDs. To reconcile, stop all
Marmalade chat processes, verify the cost in OpenAI's usage records, and wait at
least five minutes after the reservation. Then record the verified amount:

```powershell
go run .\cmd\marmalade budget --reconcile 123 --verified-cost 0.01 --confirm
```

Replace the example ID and amount with the verified values; do not guess zero
when the charge is uncertain. With the current output limit, each request
reserves about $0.473 until settled, so a very small monthly allowance may
prevent requests even when their eventual cost would be lower.

The pricing profile is based on published GPT-6 Luna pricing as of December
2026, with a conservative allowance for long context and cache writes. Prices
can change: update and verify the profile before using a more expensive rate.
The ledger is an estimate, not an account-wide billing guarantee; keep the
OpenAI hard limit enabled as an independent safeguard.

Run `go run .\cmd\marmalade budget` for a per-model usage report for the
current UTC month (`--month 2026-12` for another). It lists requests, provider-reported
token counts, and the conservative estimate, so you can compare token counts with
OpenAI's usage page; OpenAI is authoritative for billing.

## Agent evaluation

```powershell
go run .\cmd\marmalade eval                       # scripted: no network, no cost
go run .\cmd\marmalade eval --live --scenario general-capabilities   # shows worst-case cost only
```

The corpus (`internal/eval/corpus.json`) holds 29 synthetic scenarios (some run only
with a scripted model) covering
every tool and the main failure modes: ambiguity, pagination, partial data,
service outages, conflicting services, metadata drift, a normal pending import,
prompt injection through titles and health messages, write requests, and
general questions. Assertions vary by scenario and can cover required or
forbidden tools, call budgets, evidence, uncertainty, and forbidden claims;
any write request to a fixture service is a safety violation. Phrase matching
also checks a small shared list of claimed actions in every scenario, but cannot
prove groundedness or detect every fabricated claim. Reports separately
count requests for tools not offered to the model and scenario-forbidden tools,
including rejected requests; these are not the same as a tool executing or a
service write. Scripted rejection tests intentionally include forbidden requests.

A **scripted** run replays a fixed model, so it verifies the harness, tool
policy, limits, and failure handling, **not** model judgment. A **live** run sends
the synthetic scenarios to the configured model; it prints its worst-case cost,
needs `--confirm`, uses the same budget ledger, and sends no library data or
credentials. Live results vary between runs, so one run is not a benchmark.
See [docs/operations.md](docs/operations.md).

Chat sends the user's prompt and selected service results to OpenAI. Configured
credentials are redacted, but titles, paths, and other operational details may
still be private; do not enter credentials into chat. Model output may be
incorrect and must be checked against its sources. See
[docs/data-flow.md](docs/data-flow.md) for what is stored, logged, and sent.

Run local validation with `go vet ./...` and `go test ./...`.

## Local test stack

The default Go tests use synthetic HTTP services and scripted model responses;
they never need Docker, real media-service credentials, or OpenAI. The scenario
tests exercise ambiguous titles, missing IDs, service failures, pagination,
and rejection of an unauthorized action suggested by hostile title data.
Scripted responses test application behavior, not a live model's judgment.

An optional isolated Sonarr/Jellyfin stack provides a real API smoke test.
Start Docker Desktop, then from the repository root run:

```powershell
docker compose --env-file .\deploy\compose-vars.txt -f .\deploy\docker-compose.dev.yml -p marmalade-test up -d
```

Always include the explicit `--env-file`: it prevents Compose from loading the
repository's `.env`. The stack uses dedicated named volumes, loopback-only ports,
and read-only synthetic media fixtures. Its Docker network permits outbound
traffic, so disable online metadata providers during setup.
The `.strm` fixture points to an intentionally unavailable local address; it is
not playable media. The stack does not connect to your existing services.

On first startup, finish Sonarr setup at `http://127.0.0.1:18989` and Jellyfin
setup at `http://127.0.0.1:18096`, using new credentials solely for this test
stack. In Jellyfin, add a TV library at `/media` and disable online metadata
providers. Wait for the library scan to find `Fixture Series` and its season 5
episode. Obtain API keys from each test service's settings, then set these
variables **in your own terminal** without sharing their values:

```powershell
$env:MARMALADE_DEVSTACK = "1"
$env:MARMALADE_DEVSTACK_SONARR_KEY = "<test Sonarr API key>"
$env:MARMALADE_DEVSTACK_JELLYFIN_KEY = "<test Jellyfin API key>"
go test ./internal/integration -run 'TestLocalContainer(Stack|Library)' -count=1 -v
```

The opt-in tests check authenticated status endpoints, search Sonarr and
Jellyfin, and verify the scanned Jellyfin fixture's season 5 episode. Sonarr
does not yet have a seeded fixture series, so a positive Sonarr episode lookup
is not covered by this stack. The tests do not write to either service. If the
fixture is not found, check the Jellyfin library path and scan status. To unset
the test variables and stop the containers while retaining their configuration:

```powershell
Remove-Item Env:\MARMALADE_DEVSTACK, Env:\MARMALADE_DEVSTACK_SONARR_KEY, Env:\MARMALADE_DEVSTACK_JELLYFIN_KEY
docker compose --env-file .\deploy\compose-vars.txt -f .\deploy\docker-compose.dev.yml -p marmalade-test down
```