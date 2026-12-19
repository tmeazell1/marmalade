# Marmalade

An agentic helper to manage and organize a personal media hosting server.
The initial `check` command is read-only and reports service connectivity and versions.

## Run the checks

Install Go, set the process environment variables listed in `.env.example`, then run:

```powershell
go run ./cmd/marmalade check
```

Alternatively, pass `--config path\to\config.yaml` after `check` to load a YAML
mapping whose keys match `.env.example`. Environment variables take precedence,
including empty values. Keep any configuration containing secrets private and
outside version control. The app does not load an environment file itself.

Each service requires its URL and credentials. OpenAI and ntfy settings are
optional for `check`; they will be used in later phases. The command exits
nonzero if any service fails and never prints credentials or request URLs.

## Read-only integration clients

Typed Go clients cover the Phase 1b Sonarr, Radarr, Prowlarr, Jellyfin,
SABnzbd, and qBittorrent endpoints in `internal/clients`. They are building
blocks for later agent tools and do not add new CLI commands yet. The clients
perform no media-service writes; qBittorrent uses a login POST for its session.

Paginated methods return one page, including the service's reported total.
Sonarr and Radarr use one-based page numbers; Jellyfin and SABnzbd use
zero-based offsets. Callers must request additional pages when needed. Page
sizes are limited to 1,000, and response bodies to 32 MiB; oversized responses
return an error rather than truncated data.

## Read-only chat

The read-only registry provides service health, download queues, failed
downloads, missing episodes, disk status, ID-based library comparison, indexer
status, title search, and episode listings. Calls are restricted to the admin role and
return bounded, timestamped results with pagination or scan-completeness
information. Chat can also answer general questions and provide manual
troubleshooting guidance without calling a tool. Claims about the actual
setup should be checked against tool results; the model may still be wrong.

Title search checks Sonarr and Jellyfin for shows, or Radarr and Jellyfin for
movies. It returns candidates separately for each service, including available
external IDs and years; similar names alone do not prove entries are the same.
Sonarr and Radarr match normalized titles and alternate titles; Jellyfin uses
its own search. Results are paginated, and a service error or no match does not
prove an item is absent. Season lookups filter by season before returning
episodes; Sonarr reports which episodes have files, while Jellyfin reports
non-missing library episodes. These are service-reported states, not filesystem
or playback checks.

Set a positive `OPENAI_MONTHLY_BUDGET_USD` and the existing OpenAI key in
your process environment. `OPENAI_MODEL` is optional and defaults to
`gpt-6-luna`; other models are rejected until they have an approved budget
pricing profile. Then, in your own PowerShell terminal:

```powershell
go run .\cmd\marmalade budget
go run .\cmd\marmalade chat
go run .\cmd\marmalade serve
```

In the terminal chat, `/clear` clears the in-memory conversation and `/quit`
exits. Web chat listens only at `http://127.0.0.1:8787`; use Ctrl+C to stop it.
It is a local admin interface without user authentication: do not expose or
forward it to other machines. Anyone with local access to the interface can
use its read-only tools. Conversations are kept only in memory and cleared
when the process exits.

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

Chat sends the user's prompt and selected service results to OpenAI. Configured
credentials are redacted, but titles, paths, and other operational details may
still be private; do not enter credentials into chat. Model output may be
incorrect and must be checked against its sources.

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
providers. Obtain API keys from each test service's settings, then set these
variables **in your own terminal** without sharing their values:

```powershell
$env:MARMALADE_DEVSTACK = "1"
$env:MARMALADE_DEVSTACK_SONARR_KEY = "<test Sonarr API key>"
$env:MARMALADE_DEVSTACK_JELLYFIN_KEY = "<test Jellyfin API key>"
go test ./internal/integration -run TestLocalContainerStack -count=1 -v
```

The opt-in test checks authenticated status endpoints on those fixed loopback
ports; it does not yet verify media scanning or exercise writes. To unset the
test variables and stop the containers while retaining their configuration:

```powershell
Remove-Item Env:\MARMALADE_DEVSTACK, Env:\MARMALADE_DEVSTACK_SONARR_KEY, Env:\MARMALADE_DEVSTACK_JELLYFIN_KEY
docker compose --env-file .\deploy\compose-vars.txt -f .\deploy\docker-compose.dev.yml -p marmalade-test down
```