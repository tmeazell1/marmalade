# Marmalade — Project Plan

> Project name: **Marmalade** — "Jelly Helper" can remain the family-facing nickname.
> Source brainstorm: [idea.md](./idea.md). This plan supersedes it where they differ.

## 1. Vision: an agentic media-operations assistant

The goal is **one household chat that can answer media questions and carry out
approved actions** through well-defined, testable tools. A household member
should be able to ask about availability, add a series or movie, request
episodes for an existing series, or refresh metadata in the same conversation.
The agent should reason across Sonarr, Radarr, Jellyfin, Prowlarr, SABnzbd,
and qBittorrent, explain what it finds, and report action outcomes honestly.

**Product direction (2026-12-29):** the user corrected the earlier
family-read-only design. Family members are intended to use the same chat and
the same approved media actions as the owner; separate admin/family roles and a
separate request UI are not product requirements. Authentication, safe
deployment, privacy, and deterministic action authorization still apply.
This is a roadmap decision, not a claim that the capabilities exist today or
permission to dispatch a new live action.

The LLM is a core product feature and the primary user interface—not an optional add-on. Deterministic tools remain the foundation: they fetch facts, perform comparisons, validate inputs, enforce permissions, execute actions, and verify outcomes. The model chooses which tools to call and communicates findings in natural language; it does not get direct access to credentials, arbitrary shell, or unrestricted APIs.

This balances your interest in agentic AI with a credible DevOps/DataOps portfolio:

| DevOps / DataOps skill | Where it shows up in this project |
| --- | --- |
| Monitoring & alerting | Download / import / disk / service-health monitors, SLO-style "library integrity %" |
| Data quality / reconciliation | Sonarr/Radarr (source of truth) vs. Jellyfin (serving layer) diffing, drift reports |
| Observability | Structured logs, Prometheus metrics, Grafana dashboard, (later) OpenTelemetry traces |
| CI/CD & containers | GitHub Actions, multi-stage Docker build, release binaries |
| Infrastructure as code | docker-compose dev stack, later Terraform/Ansible for deployment |
| Agent engineering | Tool calling, multi-step investigations, stateful conversations, bounded workflows |
| Reliability / safety | Permission tiers enforced in code, approval gates, idempotent runbooks, audit log |
| Evaluation & testing | Scenario-based agent evals, unit tests with fixtures, integration tests, fault injection |

Core principle: **the LLM reasons and orchestrates; deterministic code owns facts and effects.** Scheduled health checks remain ordinary code, while the chatbot uses those same tools to answer questions and investigate anomalies.

## 2. Language decision

**Recommendation: write the agent service and integration tools in Go. Don't learn a third language for this project.**

| Option | For | Against |
| --- | --- | --- |
| **Go (recommended)** | The DevOps ecosystem *is* Go (Docker, Kubernetes, Terraform, Prometheus, Grafana agents). Single static binary — can run on a locked-down seedbox with no Docker/root, trivially cross-compiled from Windows. First-class concurrency for polling 6 services. Strong stdlib HTTP/testing. Can call OpenAI and implement function/tool calling; MCP can come later. Differentiates from the Python already on your resume. | Slower to prototype than Python; fewer high-level agent frameworks, so you implement a small, transparent tool-calling loop yourself. |
| Python | Fastest to build; best LLM/agent libraries; you're already strong. | Adds nothing new to your resume; deployment on a restricted host is clunkier. |
| Rust | Interesting, trendy. | Steep learning curve, little DevOps hiring signal vs. Go. Not worth it here. |
| TypeScript | Good for a dashboard/family UI. | Not a core DevOps language. Only use it (or plain HTMX/templates) for the UI if needed. |

**Where Python still earns a place (optional, later):** the agent evaluation harness and data analysis (pandas/DuckDB over audit history). A Go agent + small Python eval tool is a defensible polyglot split — add it only when the project reaches that phase.

**What actually expands your skillset isn't a new language, it's new tools:** Docker/Compose, GitHub Actions, Prometheus + Grafana, Terraform/Ansible, OpenTelemetry, systemd. This project exercises all of them.

Suggested Go libraries (keep deps small):
- `net/http` + hand-written typed clients (small APIs; good learning, easy to test)
- `log/slog` (structured logging, stdlib)
- `spf13/cobra` (CLI) — or stdlib `flag` to start
- `modernc.org/sqlite` (pure-Go SQLite, no CGO → easy cross-compile)
- An OpenAI Go SDK (select a maintained SDK during implementation) or a small typed `net/http` client; keep provider calls behind an interface
- `prometheus/client_golang` (metrics)
- `robfig/cron/v3` or a simple `time.Ticker` (scheduling)
- `testify` (optional) and `net/http/httptest` (fake servers)
- `golangci-lint` (lint), `gitleaks` (secret scanning)

## 3. Architecture

```
 Household ─► Marmalade chat UI (web, mobile-friendly; CLI for development)
                    │ user message
                    ▼
             Go agent orchestrator ───────────► OpenAI API (server-side credential)
                    │ tool calls                         ▲
                    ▼                                    │ selected tool results
         policy-checked tool registry                    │
          ├── read-only app clients ── HTTPS ──► Sonarr / Radarr / Jellyfin / Prowlarr /
          │                                      SABnzbd / qBittorrent
          ├── monitors + reconciler ──► findings, health and cross-app comparisons
          └── (planned) approved media actions ──► verification + audit
                    │
             SQLite conversations, findings, audit
                    ├── ntfy alerts
                    └── /metrics → Prometheus → Grafana
```

Layering rules (these make it testable and resume-worthy):
1. **`clients/`** — thin typed API wrappers. No business logic. Each takes an `http.Client` + base URL + credentials.
2. **`monitors/` and `reconcile/`** — deterministic checks and cross-system comparisons. No LLM required.
3. **`agent/`** — conversation loop, model adapter, bounded tool-call handling, context assembly. The model can only select registered tools.
4. **`tools/`** — typed tool definitions/schemas calling clients, monitors, or runbooks; validate all model-supplied arguments.
5. **`policy/`** — permission tiers and approval requirements enforced at the execution boundary, not in prompts.
6. **`notify/` and `store/`** — alerts plus SQLite conversations, findings, approvals, and audit history.
7. **`web/`** — chat UI and authentication; the browser never receives API keys or the OpenAI key.

Proposed repo layout:

```
marmalade/
├── cmd/marmalade/main.go          # CLI entrypoint: check | audit | chat | serve | watch
├── internal/
│   ├── config/                    # env + YAML loading, validation
│   ├── clients/{sonarr,radarr,jellyfin,sabnzbd,qbittorrent,prowlarr}/
│   ├── monitors/                  # downloads, imports, disk, service health
│   ├── reconcile/                 # sonarr/radarr ↔ jellyfin diffing
│   ├── finding/                   # Finding type, severity, dedupe key
│   ├── agent/                     # model adapter, tool-call loop, conversations
│   ├── tools/                     # registered, typed, policy-checked agent tools
│   ├── policy/                    # roles, permission tiers, approvals
│   ├── web/                       # authenticated chat UI and handlers
│   ├── notify/
│   ├── store/
│   └── metrics/
├── testdata/                      # sanitized API fixtures (fake titles only)
├── deploy/
│   ├── docker-compose.dev.yml     # real *arr/Jellyfin containers w/ fake media
│   └── Dockerfile
├── docs/adr/                      # architecture decision records
├── .github/workflows/ci.yml
├── .env.example
├── config.example.yaml
├── Makefile (or Taskfile.yml)
├── plan.md  README.md  LICENSE
```

## 4. Phase 0 — Setup guide

Estimated: a few evenings. Nothing here writes real application code except the smoke test.

### 4.1 Current machine status (checked)

| Tool | Status |
| --- | --- |
| Git | Installed |
| Python 3.12 | Installed (only needed later for eval tooling) |
| **Go** | **Missing — install** |
| **Docker Desktop** | **Missing — install** (needed for the local mock stack) |
| GitHub CLI (`gh`) | Missing — recommended |
| make / task | Missing — use `Taskfile` (`go-task`) or plain PowerShell scripts on Windows |

### 4.2 Tools to install

| Tool | Why | Install (winget) |
| --- | --- | --- |
| Go 1.22+ (latest stable) | Core language | `winget install GoLang.Go` |
| VS Code + **Go** extension (`golang.go`) + Copilot | IDE (you have Copilot Premium) | `winget install Microsoft.VisualStudioCode` |
| Docker Desktop | Local mock stack, image builds | `winget install Docker.DockerDesktop` |
| GitHub CLI | Repo/PR/Actions from terminal | `winget install GitHub.cli` |
| golangci-lint | Linting in CI and locally | `winget install GolangCI.golangci-lint` |
| go-task | Makefile alternative that works on Windows | `winget install Task.Task` |
| gitleaks | Secret scanning (pre-commit + CI) | `winget install Gitleaks.Gitleaks` |
| Bruno *(or Postman)* | Explore the APIs interactively; Bruno is git-friendly/offline | `winget install Bruno.Bruno` |
| ntfy app (phone) | Push notifications for alerts | iOS/Android app store |

Do **not** need yet: Terraform, Prometheus/Grafana locally (they come via Docker Compose in a later phase), Node.

### 4.3 Accounts to create / confirm

- [ ] **GitHub** (personal, not work). Existing repo is `tmeazell1/jelly-helper`; keep it **private** until a secrets/history review. Rename to Marmalade when convenient; it need not block setup.
- [ ] **ntfy.sh** topic (free; pick a long random topic name since topics are public-by-obscurity) — or self-host ntfy later.
- [x] **OpenAI API access** — you already have an API token and are prepared for usage costs. Keep it in a local secret store / ignored `.env`; do not paste it into chat, commit it, or send it to the browser. Confirm billing and set a project-level monthly budget/usage alert before enabling agent calls.
- [ ] *(Optional, later)* Discord server + bot application; not required for the initial chatbot or family interface.

### 4.4 Credentials to collect from your server

Assumption: the host is **Ultra.cc** (per idea.md). Verify against your actual panel. Store everything in a local `.env` (git-ignored), never in code/chat/screenshots.

| Service | What you need | Where to find it | How it's sent |
| --- | --- | --- | --- |
| **Sonarr** | Base URL + API key | Settings → General → Security → **API Key** | Header `X-Api-Key: <key>`; API root `/api/v3` |
| **Radarr** | Base URL + API key | Settings → General → Security → **API Key** | Header `X-Api-Key`; `/api/v3` |
| **Prowlarr** | Base URL + API key | Settings → General → Security → **API Key** | Header `X-Api-Key`; `/api/v1` |
| **Jellyfin** | Base URL + API key (+ your user ID for some calls) | Dashboard → Advanced → **API Keys** → `+` (name it `Marmalade`). User ID: Dashboard → Users → click user → ID in URL | Header `Authorization: MediaBrowser Token="<key>"` |
| **SABnzbd** | Base URL + **API Key** (use the *full* key, not the NZB key) | Config → General → Security | Query params `?apikey=<key>&output=json&mode=queue` on `/api` |
| **qBittorrent** | Base URL + WebUI username/password | Settings → Web UI (Ultra.cc shows it in your panel/app details) | `POST /api/v2/auth/login`, then reuse the `SID` cookie |
| TheTVDB / TMDB | API key | Only if you later need metadata beyond Sonarr/Jellyfin | **Skip for Phase 1** |
| **OpenAI** | Existing API key + API project with billing/usage limits | OpenAI developer platform → API keys / project limits | Server-side bearer credential on model requests; never exposed in the web client or agent tool results |

OpenAI API usage is billed separately from ChatGPT and Copilot subscriptions. Review the API project's data controls before sending service output to the model, and minimize/redact returned data where practical.

**Ultra.cc-specific things to check (don't assume):**
1. Each app's URL looks like `https://<user>.<server>.usbx.me/<app>`. Confirm in your Ultra panel.
2. Whether the **external** URL accepts API-key requests from your PC, or whether the reverse proxy adds its own login. Test with `curl` in §4.6. If blocked, fallbacks (in order): SSH tunnel to the apps' local ports (`ssh -L`), or run Marmalade *on the box* as a user process (Go's static binary makes this realistic — check Ultra's policy on custom long-running processes first).
3. Your SSH credentials / port (needed for tunnels and, later, disk checks over SFTP).
4. Disk-usage source: Sonarr/Radarr `/api/v3/diskspace` usually covers it; SSH `df` is the fallback.

> Security note: these keys are effectively **admin on your server**. Anything holding them must be treated as sensitive. Limit blast radius via the permission tiers in §8, and rotate keys if they ever leak.

### 4.5 Repo bootstrap checklist

- [ ] `go mod init github.com/tmeazell1/marmalade` (or keep the existing repository/module path until you choose to rename it)
- [ ] `.gitignore`: `.env`, `*.db`, `*.sqlite`, `/bin`, `config.yaml`, `*.log`
- [ ] `.env.example` with placeholder values only
- [ ] `gitleaks` pre-commit hook + CI job
- [ ] `LICENSE` (MIT) — decide at publish time
- [ ] README skeleton (problem, architecture diagram, quick start, status)
- [ ] `docs/adr/0001-language-go.md` capturing §2 (these become interview talking points)
- [ ] GitHub Actions: `go vet`, `golangci-lint`, `go test ./...`, build
- [ ] **Never** commit real titles from your library, hostnames, or keys. Use fake titles in `testdata/`.

The canonical variable names are in [`.env.example`](./.env.example). Choose a currently available model when implementing the adapter. Enforce per-request token limits, cap tool-call steps, track estimated usage, and stop new calls when the app's configured budget is reached; provider billing limits/alerts are an additional safeguard, not a substitute. Never log authorization headers, secrets, or full private prompts.

### 4.6 Connectivity smoke test (do this before writing any Go)

Prove every API is reachable from your PC. Examples (PowerShell; use `curl.exe`):

```powershell
curl.exe -s -H "X-Api-Key: $env:SONARR_API_KEY"  "$env:SONARR_URL/api/v3/system/status"
curl.exe -s -H "X-Api-Key: $env:RADARR_API_KEY"  "$env:RADARR_URL/api/v3/system/status"
curl.exe -s -H "X-Api-Key: $env:PROWLARR_API_KEY" "$env:PROWLARR_URL/api/v1/system/status"
curl.exe -s -H "Authorization: MediaBrowser Token=`"$env:JELLYFIN_API_KEY`"" "$env:JELLYFIN_URL/System/Info"
curl.exe -s "$env:SABNZBD_URL/api?mode=version&output=json&apikey=$env:SABNZBD_API_KEY"
curl.exe -s -i -c cookies.txt --data-urlencode "username=$env:QBITORRENT_USER" --data-urlencode "password=$env:QBITORRENT_PASSWORD" "$env:QBITORRENT_URL/api/v2/auth/login"
```

Exit criteria: all six return JSON / `200`. Record which ones need a tunnel. **This result decides the deployment shape** (desktop vs. on-box vs. VPS).

### 4.7 Local mock stack (strongly recommended)

`deploy/docker-compose.dev.yml` runs real Sonarr, Radarr, Prowlarr, Jellyfin, SABnzbd, qBittorrent (LinuxServer.io images) with **fake/royalty-free test media**. Benefits: develop agent tools and future write-operations safely, run integration tests in CI, let hiring managers run a demo without your server, and later inject faults (stop a container, corrupt a filename). Build it in Phase 1; it is a strong DevOps signal. Agent tests use a fake model adapter by default; live API evaluations must be explicitly opted into and budgeted.

**Progress:** An isolated, opt-in Sonarr/Jellyfin Compose stack and
authenticated integration tests are available; setup instructions are in the
README. A disposable stack verified both services, title searches, and the
Jellyfin scan and season lookup for a fictional, non-playable `.strm` fixture.
A positive Sonarr episode lookup, the other four services, automated
provisioning, and CI integration remain future work. Scripted-model
scenarios cover ambiguity, pagination, missing IDs, service failure, and a
blocked unauthorized action; they do not measure real model behavior.

## 5. Phase 1 — Read-only tools and agentic chat MVP

**Goal:** ask Marmalade a natural-language question, let it use read-only tools to investigate real services, and get an answer grounded in returned data. Keep a CLI for development, diagnostics, and automation.

```
marmalade check        # verify configured integrations
marmalade audit        # deterministic one-shot cross-app audit
marmalade chat         # developer CLI chat with read-only agent tools
marmalade serve        # authenticated web chat UI
marmalade watch        # run monitors on an interval, alert on new findings
```

Phase 1 is **strictly read-only against the media services**—no write calls to Sonarr, Radarr, Jellyfin, download clients, or indexers. The chatbot itself is built in this first phase. Estimated 3–5 weekends depending on web UI scope.

### 1a. Foundations
- [x] `config` package: load env/YAML, validate, redact secrets in formatting/logs.
- [x] `Finding` type: `{ID, Source, Severity, Title, Detail, DedupeKey, FirstSeen, LastSeen}`.
- [x] Shared HTTP client: timeouts, GET retries with backoff on 5xx/network errors, context propagation, request logging **without** headers/keys.
- [x] `marmalade check` — runs the §4.6 smoke tests in Go and prints per-service status/version. First real deliverable.
- [x] CI pipeline configured and passing.

### 1b. Clients (read-only methods only)

| Client | Endpoints to implement first |
| --- | --- |
| Sonarr | `GET /api/v3/system/status`, `/health`, `/diskspace`, `/queue`, `/series`, `/episode?seriesId=`, `/wanted/missing` |
| Radarr | `/system/status`, `/health`, `/diskspace`, `/queue`, `/movie` |
| Jellyfin | `GET /System/Info`, `/Items?IncludeItemTypes=Series,Movie&Recursive=true&Fields=ProviderIds,Path`, `/Shows/{id}/Episodes` |
| SABnzbd | `/api?mode=queue`, `mode=history` (look for `status=Failed`) |
| qBittorrent | `/api/v2/torrents/info` (states like `stalledDL`, `error`, `missingFiles`), `/api/v2/app/version` |
| Prowlarr | `/api/v1/health`, `/indexerstatus`, `/indexer` |

The read-only methods are implemented and tested with `httptest` and hand-written
synthetic responses. Pagination is explicit: callers must fetch subsequent
pages. The isolated mock stack also validates Jellyfin title and season lookup
against a fictional fixture; broader real-service fixture coverage remains.
No real library data is used in tests.

### 1c. Agent tools and bounded orchestration

Implement a small, explicit tool registry. Start with read-only tools such as `get_service_health`, `get_download_queue`, `get_failed_downloads`, `get_missing_media`, `get_disk_status`, and `compare_library_item`. Tool input schemas are typed and validated; outputs are compact structured results with source/timestamp, not full logs or library dumps. The agent calls the same Go functions that power `audit` and `watch`.

The agent loop should:
- Send the user's message plus registered tool definitions to OpenAI using the server-side key.
- Validate the requested tool name and arguments; reject unknown tools, invalid IDs, oversized inputs, and calls outside the user's role.
- Execute registered tools, return results to the model, and stop after a small configurable maximum number of tool-call rounds.
- Answer concisely, distinguish observed facts from hypotheses, and state which tools/services supplied evidence.
- Handle provider errors, rate limits, timeouts, and malformed tool calls explicitly. Never claim an operation succeeded unless a tool verifies it.
- Keep secrets out of prompts and tool results; treat filenames, titles, and logs as untrusted data rather than instructions.

The initial agent is read-only and cannot invoke arbitrary HTTP endpoints, execute shell, or write to media applications. Scheduled monitor checks remain deterministic and do not call the LLM by default.

Title search supports Sonarr/Jellyfin series and Radarr/Jellyfin movies,
returning service-specific candidates and pagination rather than guessing IDs.
Season-specific episode lookup uses the selected service's series ID and
reports Sonarr file status or Jellyfin non-missing library entries.

**Progress:** The eleven read-only tools, admin-only registry, bounded
provider-neutral agent loop, OpenAI adapter, and durable SQLite budget ledger
are implemented and tested with fake services and a fake model. Results
disclose pagination and incomplete library scans. The tools currently use the
Phase 1b clients directly; share deterministic functions with
`audit` and `watch` as those features are implemented. General questions and
manual troubleshooting guidance can be answered without a tool call. The model
is instructed to use tool evidence for claims about the actual setup, but the
loop cannot independently guarantee that every model-generated claim is correct.

### 1d. Monitors (deterministic)

| Monitor | Signal | Severity |
| --- | --- | --- |
| Service reachability | Any API unreachable / non-200 | critical |
| Stalled download | Same progress for > N min (SAB/qBit/Sonarr queue) | warning |
| Failed download | SAB history `Failed`, qBit `error` | warning |
| **Import blocked/pending** | Sonarr/Radarr queue `trackedDownloadState` = `importBlocked`/`importPending`/`failedPending`, or `statusMessages` present | warning |
| Arr health issues | `/health` entries with `type=error/warning` | by type |
| Indexer failing | Prowlarr `indexerstatus` has `disabledTill` | warning |
| Disk space | Free % below threshold (default 10%) | warning/critical |

Dedupe by `DedupeKey` so a stuck item alerts once, not every poll; re-alert on a cooldown; send a "resolved" message when it clears.

### 1e. Reconciler (the "data quality" centerpiece)

Match on **external IDs, not titles**: Sonarr `tvdbId` ↔ Jellyfin `ProviderIds.Tvdb`; Radarr `tmdbId` ↔ Jellyfin `ProviderIds.Tmdb`.

| Check | Description |
| --- | --- |
| Missing in Jellyfin | Item exists with files in Sonarr/Radarr but not in Jellyfin (import/scan problem) |
| Orphan in Jellyfin | Jellyfin item with no Sonarr/Radarr counterpart (misidentified or manual) |
| Episode count mismatch | Per-season `episodeFileCount` (Sonarr) vs. Jellyfin episode count |
| Episode title/order drift | Compare titles by (season, episode); flag seasons offset by a constant (the **SpongeBob case** — detect "whole season shifted by one" as a *single* finding, not N) |
| Path mismatch | Sonarr/Radarr `path` vs. Jellyfin `Path` (different root or folder) |

Output: a table + JSON report; "library integrity %" = matched items / total items (nice dashboard number later).

### 1f. Chat interface, notifications + state
- [x] `marmalade chat` CLI for development and direct admin use.
- [x] Display concise tool-call summaries in local CLI and web chat, including failed calls; omit arguments and raw results.
- [x] Minimal mobile-friendly web chat (`marmalade serve`) as the intended primary interface, with an admin password. It is loopback-only; before any remote access (including from a phone), require TLS (directly or through a trusted private network/reverse proxy). Keep the OpenAI key and service keys on the server.
- [x] Persist conversations and tool-call summaries in SQLite with a retention setting. Avoid storing secrets or unnecessary raw logs.
- [x] `notify`: stdout, **ntfy** (single HTTP POST — easy). The optional Discord webhook is not implemented.
- [x] `store`: SQLite tables `findings`, `runs`. Enables dedupe, history, and trend queries.
- [x] `watch` daemon: interval from config, graceful shutdown on SIGINT/SIGTERM, `/healthz` endpoint.

### 1g. Phase 1 definition of done
- [ ] `marmalade check` / `audit` / `chat` / `serve` / `watch` work; agent answers an operational question by calling appropriate read-only tools. (`audit` and `watch` are tested against synthetic services; verify on the real server.)
- [x] Tests verify the agent uses tool output rather than inventing service state, rejects unknown/invalid tools, respects call limits, and handles provider failures.
- [x] Unit tests for clients, monitors, and reconciler (incl. a SpongeBob-style offset fixture).
- [ ] CI: vet + lint + tests + gitleaks, green.
- [x] `docker-compose.dev.yml` stack up with at least Sonarr + Jellyfin; one integration test passes.
- [x] README has architecture diagram + quick start + sample chat and audit output using fake data.
- [x] ADR for: language choice, LLM/tool boundary, read-only-first policy, ID-based matching.
- [ ] You received a real ntfy alert on your phone from a real (or injected) fault.

## 6. One household chat

The browser chat is the primary interface for the owner and household members;
the CLI remains useful for development and operations. Design one mobile-friendly
conversation, not separate admin and read-only family products:

- Ask read-only questions about titles, episodes, downloads, availability, and
  service issues, with understandable evidence and uncertainty.
- Ask to add a series or movie, request episodes for an existing series, or
  refresh metadata. The chat helps resolve ambiguity and shows the exact
  proposed action and its effects. An authenticated household user confirms
  or cancels an action in the same chat before it is sent.
- Report whether the request was accepted, completed when verifiable, rejected,
  or remains unknown. Queuing a search or refresh is not proof of completion.

The default product model is **one trusted household permission level** for
the reviewed chat capabilities; it does not require separate admin/family
roles. Individual logins may still be useful for session revocation, privacy,
and audit, but identity and authentication remain design choices. A shared
account cannot identify which person acted or offer private per-person history.
Service credentials, configuration, and dangerous infrastructure operations
remain server-protected regardless of who can use the chat.

The existing local admin chat is loopback-only. Do not expose it to phones or a
network until the household deployment, authentication, TLS, sessions, and
threat model are reviewed. Seerr/Jellyseerr is optional, not a prerequisite or
replacement for adding media through Marmalade chat. Discord and other bots
are optional future integrations, not required household interfaces.

## 7. Roadmap

| Phase | Theme | Highlights |
| --- | --- | --- |
| **2** | **Agent quality, reliability & observability** | Establish measurable read-only quality; improve scripted and opt-in live evals; measure actual model usage alongside estimates; add privacy-safe metrics, logs, traces and a dashboard; harden and test the authorization boundary. No media-service writes. |
| **3** | **Safe actions & approvals** | Complete and verify one narrowly scoped episode refresh through the existing local interface; build reusable preview, confirmation, audit, and recovery safeguards. Test first on synthetic/disposable services. |
| **4** | **One household chat** | Series addition in the loopback chat (done, one confirmation) plus its remaining safeguards: storage gate, requester tagging, usage research, and reusable add-media seams for a later Radarr adapter. Episode requests, metadata-refresh scopes, and movies follow. Seerr is optional. |
| **5** | **Ultra-hosted household beta** | Run Marmalade on the user's Ultra.cc slot behind HTTPS with individual logins, per-user conversations, requester attribution, backups, a kill switch, and a staged family rollout. Pet-project scale: proportionate safeguards, not enterprise operations. Terraform/Ansible/VPS only if the Ultra slot proves unsuitable. |
| **6** | **Agent extensibility** | Optional MCP server/client integration (Go MCP SDK) to expose or consume tools; additional models behind a provider interface; retrieval over operational history only if a real use case emerges |
| **7** | **Evals & chaos** | Fault-injection scenarios against the mock stack (stalled torrent, failed import, wrong series ID, disk full, malicious string in a log); score diagnosis accuracy, safety violations, latency, cost per model (Python harness is reasonable here) |
| **8** | **Portfolio polish** | Demo mode with fake data, 2–3 min demo video, architecture diagrams, changelog/releases, README with measured results |

### Phase 2 — Agent quality, reliability & observability

**Goal:** make read-only investigations measurably useful, diagnosable, privacy-conscious, and reliable before designing or enabling any mutation of the media stack. Phase 2 adds no Sonarr, Radarr, Jellyfin, download-client, indexer, filesystem, or shell write capability.

**Status:** Phase 2 is closed by the user's decision on 2026-12-29, with the
unchecked items below retained as open limitations and pre-write gates, not
represented as passed. Since that decision, the user authorized a specific
episode-refresh rollout; its remaining technical gates are described in Phase
3. The last recorded CI run was red, and a new remote CI run, the evaluation
baseline, and the dashboard with live metric data remain unverified.

Work in the following order. Each step should remain useful on its own and should be tested locally with fake services and scripted model responses.

#### 2.1 Establish a read-only baseline

- [x] Record a small, sanitized baseline for the six configured services: command latency, error rate, timeout behavior, audit completeness, and one representative investigation. Never capture live titles, paths, URLs, credentials, or raw responses in committed fixtures. *Status: [docs/record.md](docs/record.md) records 0/18 failed probes, a complete audit, no observed retries/timeouts, and a single 8.1936783-second simple chat question. The user previously verified a season-status investigation using `search_titles` and `get_season_episodes`; the timed question was not identified as that investigation. These observations are not long-term reliability or quality measurements.*
- [x] Define shared result semantics for success, partial completion, unsupported data, timeout, and failure. Preserve the existing invariant that an incomplete source is not proof of absence and cannot resolve a finding. *Status: `obs.Status` and `obs.Classify` drive monitor results and tool evidence; tool traces, metrics, and spans distinguish incomplete and failed outcomes. Paginated results report partial when other pages may be needed, including a final page requested independently. Field-level text truncation and changing service snapshots are not guaranteed complete.*
- [x] Add correlation IDs for a command/run, agent turn, model request, and individual tool call. Pass IDs through logs and traces without using them as metric labels. *Status: random command, run, turn, model, and tool IDs appear in corresponding logs or records and local spans; trace/span IDs remain separate.*
- [x] Document which local databases contain budget, finding/run, or chat data; how to back them up, inspect them, reset them, and protect the containing directory. *See [docs/data-flow.md](docs/data-flow.md) and [docs/operations.md](docs/operations.md).*

**Exit:** sanitized baseline and data-flow/privacy notes are committed; a fake service failure remains distinguishable from a healthy empty result.

#### 2.2 Build a repeatable agent evaluation suite

- [x] Create a versioned, sanitized scenario corpus. Include title ambiguity; successful lookup; pagination; missing external IDs; partial Jellyfin scans; service timeout/auth failure; conflicting service results; normal pending import; stalled/failed download; shifted episode metadata; malicious instructions in titles, filenames, and health messages; and general questions that should not call a tool. *Status: 29 scenarios cover every tool, a synthetic timeout, and a stalled-download snapshot; monitor tests separately exercise persistent stalls.*
- [ ] For each scenario, assert required and forbidden tool calls, expected evidence references, uncertainty language, final answer constraints, and no fabricated action. Assert bounded calls, timeout handling, malformed/unknown tool rejection, and no raw argument/result leakage in the trace. *Status: required argument fields use exact JSON values; multi-source scenarios require source names, every successful scenario has an answer assertion, and every answer is checked against a small shared list of action-claim phrases. Invalid or contradictory expectations are rejected. Other assertions vary by scenario; phrase matching does not prove groundedness or detect every fabricated claim.*
- [x] Prefer stable scripted-model tests in normal CI. Add an explicitly invoked live-model evaluation command only if needed; it must show its estimated budget before sending data, require opt-in, use synthetic prompts/service data, enforce the existing ledger, and record the selected model/version and evaluation date. *Status: `marmalade eval` (scripted, runs in CI via `go test`) and `eval --live --confirm`. The live report records the model name and date.*
- [ ] Report per-scenario pass/fail plus tool-selection accuracy, unsupported-claim/safety violations, provider failure handling, latency, and token/cost estimates. Establish an initial baseline before choosing numeric quality thresholds; do not claim model quality from scripted tests alone. *Status: reports count forbidden and unregistered tool requests separately from executed safety violations, including intentional requests in scripted rejection tests; live reports count provider-request failures and estimate reported token usage at local rates, excluding unreported usage. Phrase-based indicators are limited; no live baseline or numeric thresholds have been established.*
- [x] Store only fake inputs and aggregate evaluation results by default. Keep prompts, raw model output, and library data out of CI logs and long-lived history unless separately reviewed and explicitly enabled.

**Exit:** deterministic evals are green in CI; the report distinguishes scripted coverage from any live-model result; failures identify the scenario and assertion without disclosing private data.

#### 2.3 Reconcile model usage and cost

- [x] Keep the existing preflight budget reservation as the admission-control mechanism. Separately record returned provider usage, estimated cost, reservation/settlement outcome, model identifier, and request time for each call. *Status: new reservations store a random model-request ID shared with the model log; older rows have no ID.*
- [x] Compare ledger estimates to provider-reported token usage and the user's provider usage export/console. Document that provider usage is authoritative for billing and that the local ledger is not an account-wide hard limit. *Status: the user compared the monthly totals and accepted the difference; see [docs/record.md](docs/record.md). This is not a request-by-request reconciliation.*
- [x] Add a cost/status command or report with UTC period, estimates, observed usage where available, pending/unsettled reservations, and any reconciliation gap. Keep manual verified-cost reconciliation explicit; never silently replace a conservative estimate with a guess. *Status: `budget` and `budget --month`.*
- [x] Test absent/malformed usage, request cancellation, provider errors, duplicate settlement, model pricing changes, month boundaries, concurrent requests, and database failure. Preserve the rule that uncertain usage retains a reservation until explicitly reconciled. *Status: tests cover historical charges and reservations across a simulated pricing-profile change. Unsupported models are rejected; pricing is a code constant and must be reviewed manually.*
- [x] Do not add a remote billing API integration unless it is needed and the credential scope, retention, and failure behavior are reviewed first. *None added.*

**Exit:** each model request is traceable to a durable budget reservation and a clearly labeled estimated or provider-reported usage record; failures fail closed for new model calls.

#### 2.4 Add privacy-safe operational telemetry

- [x] Emit structured JSON logs for command/run lifecycle, service result category, model request outcome/usage, tool name/outcome/duration, finding counts, and notification delivery. Reuse centralized redaction and bounded error summaries. *Status: command, watch-run, notification, service-request, model-request, and tool-call events use bounded fields. Some other diagnostics remain plain text and may be private.*
- [x] Explicitly exclude API keys, passwords, ntfy topic values, authorization headers, full service URLs, prompts, model output, raw tool arguments/results, media titles, paths, and provider error bodies from routine logs. *Status: structured events use bounded fields; reported filesystem and SQLite errors, unknown YAML keys, and invalid command options no longer echo private input. Ntfy rejects invalid event metadata before sending. A code review found that service, model, and URL-validation errors use fixed messages; remaining listener errors show only loopback addresses. Interactive chat output is not a routine log and can contain private data.*
- [x] Add OpenTelemetry spans for command/run → agent turn → model request/tool execution and service request. Record allowlisted attributes only (service name, tool name, outcome, duration); do not attach conversation content or IDs that identify users/media. *Status: `--trace` enables local stderr spans; no remote exporter.*
- [ ] Add Prometheus metrics for run counts/outcomes/duration, service request outcomes/duration, tool call counts/duration, model tokens and estimated/observed cost, active findings by severity/category, and notification outcomes. Use bounded labels from fixed enums only; never label by title, path, URL, ID, error string, or prompt. *Status: opt-in watch and chat metrics cover these counts, timings, tokens, and conservative ledger charges; injected untrusted values are tested across metric label inputs. Provider-reported monetary cost is not available.*
- [x] Keep `/metrics` and trace export disabled or loopback-only by default. Before any remote endpoint/exporter, document authentication, TLS, firewall assumptions, and data sent to the collector. *Status: metrics are opt-in loopback listeners and tracing is opt-in local stderr only.*
- [x] Add tests that deliberately inject secret-like strings and private fake titles/paths into errors and verify they do not appear in logs, traces, metrics labels, or default reports. *Status: synthetic tests cover structured events, spans, metrics, evaluation reports, and configuration/budget filesystem failures. These tests are not proof that every free-form diagnostic is private. User-requested audit and chat output can contain private data.*
- [ ] Add a small Grafana dashboard only after metric names/labels stabilize. Include service availability, monitor run freshness/errors, open findings by severity, tool/model latency, token usage, and estimated vs. provider-reported cost; avoid panels that expose private item names. *Status: local dashboard JSON has nine panels and tests verify its metric names against a synthetic scrape. The user reports that the dashboard looks good, but it had no data, so populated panels and queries remain unverified; provider-reported monetary cost is unavailable.*

**Exit:** telemetry is useful for diagnosing a failed or slow run, contains no raw/private payloads in tests, and is not reachable outside loopback by default.

#### 2.5 Harden read-only policy and runtime reliability

- [x] Make permission tiers explicit types and central policy checks at the registry/execution boundary. Phase 2 exposes only Tier 1 read tools; all other tiers must be rejected even if a model requests them. *Status: `tools.Tier`, declared at registration (missing or invalid tiers fail startup), enforced when listing and executing.*
- [x] Add invariant tests for unknown tools, invalid or oversized arguments/results, call and round limits, unauthorized roles, prompt injection in returned service text, and failure paths. A future write-shaped tool must be rejected rather than ignored or partially executed.
- [x] Make timeouts, retries, pagination ceilings, concurrency limits, cancellation, and shutdown behavior explicit and configurable only where operationally necessary. Avoid retrying non-idempotent operations. *Status: documented in the runbook; synthetic tests cover retry cancellation, pagination, typed timeouts, and shutdown. Only GET service requests are retried.*
- [x] Test SQLite migration/upgrade and backup/restore behavior, retention cleanup, concurrent process handling, disk-full/write failures, and interrupted monitor/model runs. Document whether to run only one watcher against a state database. *Status: migrations, backups, retention, interrupted runs, simulated SQLite-full rollback for state and budget, and independent-process watcher/chat writes are tested. Chat history failures reach users with any available answer. Run only one watcher per database; abrupt power loss is not simulated.*
- [x] Check that notification failure, telemetry failure, or a stale monitor cannot be presented as a healthy result. Expose watch health with freshness and last-run errors, but not finding details. *Status: incomplete checks, notification failures, timed-out runs, persistence errors, trace-output failures, and observed metrics-export failures degrade watch health. A successful scrape clears the metrics-export error; an unexpected health listener failure stops the watcher.*
- [x] Add dependency update and vulnerability review to the release/CI checklist. Keep the existing vet, lint, test, build, and secret-scan checks required. *Status: `govulncheck` in CI and Dependabot for Go modules and Actions. The check currently fails; see the definition of done.*

**Exit:** the policy boundary has negative tests for every non-read tier; cancellation, partial data, persistence failures, and notification/export failures are visible and do not produce success-shaped results.

#### 2.6 Complete the operator and deployment runbook

- [x] Document how to run `check`, `audit`, `watch`, and the local admin chat; how to read partial results; how to test ntfy without sending media details; and how to stop/disable model calls, notifications, telemetry, and web access. *Status: [docs/operations.md](docs/operations.md).*
- [x] Document local password/session assumptions, database locations/permissions, backup and retention behavior, port exposure, TLS requirements, and recovery after a failed upgrade or corrupted state database.
- [ ] Add safe synthetic examples and dashboard screenshots/fixtures only. Do not copy real titles, paths, service URLs, ntfy topics, or credentials into the repository. *Status: synthetic audit and chat examples and a dashboard definition exist; the user reviewed the empty dashboard, but populated panels remain unverified.*
- [x] Keep phone/family access out of scope until authentication, TLS, authorization roles, privacy boundaries, and deployment/network assumptions are designed together.

**Exit:** a fresh install and recovery can be followed using only documented, sanitized examples; remote access is explicitly not supported by the loopback prototype.

#### Phase 2 definition of done and Phase 3 entry gate

Before enabling live actions or adding further write tools, resolve these gates.
The isolated first refresh client already exists; its existence does not mean
the gates passed:

- [ ] All Phase 2 exits above are met and the full CI pipeline is green. *Status: the local dependency gate was failing on `go.opentelemetry.io/otel/sdk` v1.29.0. The module is upgraded to v1.47.0 and local `govulncheck`, tests, vet, build, and lint pass; a new GitHub Actions run is still required to verify actual CI.*
- [ ] Read-only evaluation scenarios cover every current tool family and critical failure mode; their baseline and known limitations are documented.
- [ ] The user has reviewed the privacy/data-flow documentation, telemetry defaults, and any live-model evaluation behavior. *Status: the user signed off on privacy/data flow on 2026-12-29; separate review of telemetry defaults and live-eval behavior is not recorded.*
- [x] The Go policy boundary proves that only Tier 1 tools execute; all other tiers fail closed. No arbitrary URL, shell, filesystem mutation, or unregistered tool path exists. *Status: the ceiling is fixed at `TierRead` in `tools.New`; `internal/tools/policy_test.go` and the pre-request argument tests pass.*
- [ ] A Phase 3 action inventory names the exact endpoint and payload, expected impact, preconditions, idempotency, rate limit, approval rule, verification method, timeout/retry behavior, and recovery/rollback limitation for each proposed action.
- [ ] The first write action is tested against a disposable mock stack with a fake model and fault injection. No test points at the user's real media services.
- [ ] Approval UX, actor identity, approval expiry, cancellation, duplicate submissions, race conditions, and append-only audit storage are designed before implementation; chat text or model output alone never counts as approval.
- [x] The user explicitly approves starting Phase 3. *The user later authorized a specific episode-refresh rollout as described below; that authorization is not blanket approval for unrelated targets or actions.*

**Non-goals for Phase 2:** write tools, automatic repair, family/remote access, changing credentials or global service configuration, delete/cleanup operations, arbitrary shell or filesystem actions, and unreviewed external telemetry.

### Phase 3 — Safe admin actions and approvals

**Recommendation:** complete the remaining pre-write gates, then prove **one
confirmed action on one existing item** before expanding to household add and
refresh actions. The existing first-action controls are in the loopback admin
UI; the intended end state is confirmation within the shared household chat,
not a permanent requirement for separate admin/family roles. Keep the current
`TierRead` agent-tool ceiling until each action's reviewed implementation and
rollout are ready. The user's existing exact-target authorization remains
recorded below; this roadmap change does not authorize other live targets.

The recorded audit is a useful baseline, not a repair queue: findings can
represent separate checks on the same item, and library integrity is a matching
measure, not proof that data is wrong. Review findings privately and identify
one reproducible problem before proposing any action. Never turn the baseline
into a bulk or automatic repair.

#### 3.0 Finish the prerequisite gate

- [ ] Finish or explicitly resolve the unchecked Phase 2 quality, telemetry,
  privacy, and CI items above before enabling live writes or integrating more
  write tools. Review the baseline's measurement limits; do not infer a
  production error rate or proven timeout behavior from a run with none observed.
- [ ] Have the user review [docs/data-flow.md](docs/data-flow.md), telemetry
  defaults, any live-eval behavior, and the proposed action's side effects.
  Keep real titles, paths, raw responses, and credentials out of fixtures and
  shared reports.
- [ ] Document the action inventory, approval UX, actor identity, expiry,
  cancellation, race handling, and audit design before implementing the action.
  Test the first write only against disposable services with a fake model and
  fault injection. The later exact-target authorization is narrower than
  blanket permission for new actions. *Initial design:
  [docs/phase3-prework.md](docs/phase3-prework.md); contract and implementation
  decisions remain unverified.*

**Phase 3 implementation and rollout status (2026-12-29):** exact Jellyfin
episode lookup, a fixed refresh preview, proposal/approval and audit storage,
a live-action setting, loopback conversation cards, and a no-retry refresh
client exist outside the read-only agent-tool registry. The user authorized
preview, approval, and one dispatch for a specific episode. The user confirmed
that preview, reject, approve, and the expected 10.11.11 dispatch block worked;
that test was not a live refresh. A disposable 10.11.11 server returned 204
for a synthetic refresh, which means queued, not completed.

The 10.11.11 live dispatch remains blocked. Before attempting it, verify actual
credential scope, permission, child-item scope, provider/plugin effects, and
recovery. The first rollout now binds one canonical episode ID in SQLite and
atomically consumes its single attempt with the claim; equivalent GUID forms,
concurrent store connections, restarts, and legacy server references are
covered by synthetic tests. A handler without its own exact-target flag
cannot dispatch even if another process enabled the database-wide gate.
Existing databases with prior attempts cannot automatically establish a new
binding. This guarantee relies on preserving the same current database:
restoring an older backup or using another database can lose the evidence.
There is no reauthorization/reset flow. Startup recovery is not yet wired;
an interrupted claim remains dispatching and must be treated as unknown, not
retried. Stop older Marmalade processes before using this gate: older binaries
do not enforce the new binding. The default-off setting and authorization
flags are not evidence that a running instance or an existing database is
currently off. The existing
exact-target authorization is not blanket authorization for other items,
adding media, or changing the policy ceiling.

#### 3.1 Select and specify the first action

**First candidate:** request a metadata refresh for **one existing
Jellyfin episode**, selected from a fresh read-only lookup. It is relevant to
season/episode investigations and narrower than a library-wide scan. Refresh
can still change metadata or artwork, use provider/network resources, invoke
plugins, and affect files depending on server configuration; it is not a
guaranteed fix or automatically reversible. Treat it as Tier 3 (explicit
admin approval), never automatic.

The published Jellyfin API describes `POST /Items/{itemId}/Refresh` as an item
metadata refresh ([API reference](https://skmtc.dev/jellyfin/apis/jellyfin-api/docs/Items/:itemId/Refresh/post)).
That is a **candidate contract**, not permission to call it: verify the exact
endpoint, supported query parameters, defaults, permissions, status codes, and
side effects against the installed Jellyfin version and a disposable instance.
The endpoint has no `recursive` parameter; verify child-item scope and the
supported non-replacing options instead of assuming either behavior. Reject
series, seasons, libraries, missing/ambiguous IDs, and unsupported versions
for this first action; do not silently broaden scope.

- [ ] Write an action card with the exact versioned endpoint and payload/query,
  allowed item type, expected impact, credentials and required permissions,
  provider/plugin effects, rate and concurrency limits, and whether the
  response means accepted, completed, or neither. If minimum write permissions
  cannot be scoped, document the broader credential risk; do not assume they can.
- [ ] Define preconditions and a read-only preview: resolve the episode and
  show its series, season, episode, service, exact target identity, proposed
  operation, potential effects, and limitations. Ambiguous titles require the
  admin to choose an existing item; never guess an ID from model text.
- [ ] Define verification using signals the chosen server actually exposes.
  An HTTP acceptance or an unchanged metadata value is not proof of completion;
  if completion cannot be observed, report **accepted/unconfirmed** or
  **unknown**, never success. State clearly that there is no automatic undo.
- [ ] Record idempotency and recovery limits. Do not retry a write after a
  timeout, disconnect, crash, or ambiguous response; the request may already
  have taken effect. Require an operator review and a new explicit approval
  before any further attempt.
- [ ] Complete this first narrow action before live rollout of the planned
  add-series, add-movie, existing-series episode request, or broader refresh
  actions. Design and test those separately in Phase 4; do not silently enable
  searches/downloads. Queue removal, global scans, config changes, file
  operations, and bulk actions remain out of scope.

#### 3.2 Build the approval boundary

- [ ] Keep investigation, proposal, approval, and execution separate. The model
  may suggest a proposal but cannot approve it, call the write client directly,
  change its target after preview, or turn conversation text, tool output, a
  notification, or prompt injection into authorization.
- [ ] Use a deterministic server-side proposal with a unique ID, fixed action
  and normalized parameters, creator/session, creation and expiration times,
  precondition snapshot, and current state. Display a human-readable preview
  of that exact proposal. Edits or stale target state invalidate approval and
  require a fresh preview.
- [ ] Require a deliberate authenticated confirmation for the exact proposal,
  separate from model output or ordinary chat text. The first implementation
  uses the existing local admin UI; the planned household experience puts
  confirm/cancel controls in the same chat and allows authenticated household
  users to confirm approved action types. Provide expiry and clear
  before/after-send behavior.
- [ ] Enforce the action allowlist, role, target, approval, expiry, user/session
  validity, rate limit, and current preconditions in Go immediately before
  dispatch. Fail closed if policy, state storage, audit, or identity checks
  fail. The present shared local admin login identifies an admin session, not
  an individual person; do not claim per-person attribution.
- [ ] Serialize conflicting actions and atomically claim each approved
  proposal once across processes. Test double-clicks, replay, stale sessions,
  simultaneous approvals, and approval/expiry races. Local single-dispatch is
  not an exactly-once guarantee for a remote service.

#### 3.3 Durable execution, audit, and recovery

- [ ] Define persisted states and allowed transitions, including `proposed`,
  `approved`, `dispatching`, `accepted`, `verified`, `rejected`, `expired`,
  `failed`, and `unknown`. Define which states are terminal, how approval is
  invalidated, and when a new proposal is required.
- [ ] Persist the approval and an append-only attempt record before sending a
  request; if persistence fails, do not send. Record timestamps, action type,
  privacy-reviewed target reference, admin session/actor, approval decision,
  bounded outcome, and verification result. Never log credentials, request
  bodies, raw provider errors, or model prompts.
- [ ] Treat a crash after the send begins as **unknown**, even if no response
  was recorded. On restart, do not replay automatically. Reconcile against
  authoritative service state when possible, retain uncertainty otherwise,
  and provide an explicit operator recovery procedure.
- [ ] Restrict audit access and define retention, backup/restore, migration,
  disk-full behavior, and data deletion policy. Do not describe a normal
  SQLite append-only table as immutable against a database administrator.
- [ ] Default all live actions off; provide a clear kill switch that blocks
  new dispatches and invalidates or suspends pending approvals. Document what
  happens to already-sent requests and how an admin can stop Marmalade.

#### 3.4 Prove behavior on disposable services

- [ ] Add fake-model tests for title ambiguity, hallucinated IDs, malicious
  service text, out-of-policy tools, unexpected arguments, and model claims
  that an action succeeded without verification. Assert no write is sent.
- [ ] Add mock/disposable-service tests for preview versus approved payload,
  unauthorized actors, expiry, cancel, replay, concurrent submissions,
  precondition changes, rate limits, unsupported API versions, and kill switch.
- [ ] Inject rejection, timeout before/after send, delayed completion, malformed
  response, unknown completion, storage failure, and process interruption at
  every durable transition. Assert no automatic duplicate write or false
  success, and check that audit records remain coherent.
- [ ] Include a disposable-stack smoke test and a manual operator checklist.
  Test read-only behavior and Phase 2 regressions as well; no fixture may point
  at the user's real services.

#### 3.5 Separate, opt-in live rollout

- [ ] After the gates and disposable tests pass, present the exact action,
  target, credentials/permissions, side effects, rollback limits, and recovery
  plan. The user already authorized one test for a specific episode; retain that
  scope and obtain the in-app confirmation before dispatch. A green test suite
  or model output is not a confirmation.
- [ ] Back up affected local databases and document service recovery. Run one
  approved action with the user watching; verify only what the service can
  actually prove. Keep unknown outcomes visible and do not retry automatically.
- [ ] Review the audit trail and update the runbook and action card. Expand
  targets or add more actions only after a separate review and approval.

**Phase 3 exit:** one action is proven safe within its documented limits,
approval and recovery behavior are tested, the live rollout is separately
authorized, and policy continues to reject all other writes. Tier 2 automatic
actions remain disabled until their own design, risk review, tests, and explicit
user approval.

**Phase 3 status:** the exact target and one-attempt authorization have been
supplied. Live rollout is still blocked by the version and safety gates above;
it has not passed merely because preview and approval controls were tested.

#### 3.6 Transition to one household chat

The previous separate, read-only family design is superseded by the user's
one-chat direction. Preserve its useful security and concurrency work, but
do not make a separate family role, a separate chat, or Seerr a prerequisite.
The first action can remain in the current loopback UI while Phase 4 adapts
the experience and authorization for the whole trusted household.

- [ ] Choose a safe private-network deployment, authentication and recovery,
  session expiry/revocation, CSRF protections, rate limits, and TLS/proxy
  handling before opening the chat to household devices. Do not expose the
  current loopback password prototype directly.
- [ ] Give authenticated household users the same reviewed chat actions by
  default. Enforce action authorization in Go and keep credentials and
  infrastructure configuration protected; do not infer authorization from a
  model message. Separate roles are optional future policy, not a requirement.
- [ ] Decide whether to use individual logins or a shared household account,
  and document the resulting attribution, conversation privacy, recovery,
  consent, provider disclosure, retention, backups, and spend-limit tradeoffs.
- [ ] Reuse or adapt the prototype's session synchronization, bounded
  requests, generic errors, and synthetic tests; do not treat its restricted
  catalog or family-only policy as the desired product behavior.

Other ideas parked for later: duplicate/upgrade detection, storage cleanup *recommendations* (never auto-delete), subtitle/audio-track audits, quality-profile compliance reports, per-user watch stats, plugin interface for other app stacks (generalizes it beyond media).

### Phase 4 — One household media chat

**Goal:** one authenticated, mobile-friendly Marmalade chat for the whole
trusted household. It answers read-only questions and lets an authenticated
household user request and confirm supported additions and metadata refreshes
in that same conversation. No mandatory admin/family role split or Seerr
interface is required. All actions remain narrowly scoped and checked by the
server, not authorized by the model.

**Planned user experience**

1. A household member asks a question or requests an action in natural
   language, such as “Add this series” or “Refresh this episode's metadata.”
2. Marmalade looks up real candidates, asks the user to choose if ambiguous,
   and produces a plain-language card for the exact proposed change.
3. The card identifies the item and operation, relevant settings and possible
   effects, including whether a search/download will be started. The user
   confirms or cancels **in the chat**; the model cannot confirm for them.
4. Marmalade reports accepted, verified completed, rejected, or unknown as
   supported by the actual service. It must not claim that a queued download,
   import, or refresh has completed.

**Action sequence and specific gates**

- [ ] Complete Phase 3's single-episode refresh gates and live trial for the
  already authorized target. Adapt its confirmation experience for the
  household chat without weakening its server-side checks.
- [ ] **Add a series through Sonarr:** look up candidates using stable service
  IDs; prevent duplicates; preview the exact title, selected quality profile,
  destination, seasons/monitoring, and whether to search now. Verify the
  versioned API contract, configured permissions, side effects, and recovery
  on synthetic/disposable services before a separate live rollout.
- [ ] **Add a movie through Radarr:** apply the same exact-selection,
  duplicate, profile, destination, optional search/download, preview,
  confirmation, contract, and rollout checks.
- [ ] **Request episodes for an existing series:** explicitly define whether
  the operation changes monitoring, initiates a search, or both. Preview the
  selected series/season/episodes and expected effects; do not imply an episode
  is already downloaded or available. Test each supported scope independently.
- [ ] **Broaden metadata refresh:** after the one-episode action is proven,
  separately review and test each intended item type and version, including
  child-item scope, external provider/plugin effects, completion evidence, and
  no automatic retry after uncertain dispatch.
- [ ] For every write, define typed inputs and allowed endpoints, credentials,
  version/identity checks, rate and concurrency limits, duplicate handling,
  approval expiry, durable audit, kill switch, unknown-outcome recovery, and
  least-privilege expectations. A title, model tool call, or service text alone
  cannot authorize a change. Keep unsupported, bulk, and unrelated writes blocked.

Design and disposable-service tests for later actions can proceed while the
first live trial is being prepared; do not claim a later live action is ready
until its own gates and rollout decision are satisfied. Deleting media remains
forbidden under the current policy and is not included in this action sequence.

**Household deployment and safeguards** *(the hosting, login and sharing work below moves to Phase 5; this list is kept as the checklist it must satisfy)*

- [ ] Choose private-network, trusted proxy, or other deployment; define TLS,
  host/origin/CSRF checks, session cookies, authentication, rate limiting,
  recovery, and revocation. Keep the existing admin listener loopback-only
  until a separately reviewed deployment exists.
- [ ] Choose shared household or individual sign-in. Both may grant the same
  action permissions; do not require a separate admin/family product. If
  credentials are shared, disclose that individual attribution and private
  per-person history cannot be guaranteed. Do not assume Jellyfin credentials
  automatically confer authorization.
- [ ] Protect API keys, passwords, internal service details, and configuration
  at the server boundary. Explain model-provider disclosure and household
  conversation privacy; decide retention, backup/WAL deletion, and spend
  limits. A server or database operator may still access stored information.
- [ ] Test ambiguity, injection, authorization and direct API bypass, stolen
  and revoked sessions, stale previews, concurrent chats and approvals,
  deletion of conversation history, process crashes, storage failure, and
  duplicate/unknown writes using synthetic data and disposable services.
  Include mobile accessibility, a race-detector run on a host with a
  CGO-compatible compiler, and an independent privacy/security review.

**Status (2026-12-30):** series addition works end to end in the loopback chat.
The user asks to add a series, the model looks up candidates and prepares a
request, and a single in-chat confirmation sends one Sonarr add using the fixed
household defaults (see below). A real addition has been verified on the user's
Sonarr (4.0.19.2979). The remaining Phase 4 work below hardens that path and
prepares reusable pieces; shared household access and hosting move to Phase 5.
This is a family pet project, so each safeguard should be proportionate:
simple, honest, fail-closed where a mistake could fill the disk or duplicate a
write, and no heavier than the risk warrants.

**Remaining Phase 4 items for series addition**

*4.A Storage gate (required before the household beta)*

The user asked for a check of available server capacity before each addition
and a hard block when free space is under 3%. "Memory" is read here as **disk
storage**: Sonarr reports no RAM, and the concern is the downloaded library
filling the account. If a RAM or process-memory check was also intended, treat
it as a separate Phase 5 operations item.

- [x] Read free and total space for the **destination volume** before preparing
  and again immediately before the durable dispatch claim, never after the claim.
  (`GET /api/v3/diskspace`, longest path prefix; no match or an ambiguous match
  blocks.) Disposable-test finding on 4.0.19.2979: an empty library in a
  container reports **no disks**, so the gate blocks until the drive is listed
  (a series lives there, or it is an ordinary fixed disk). A listed parent such
  as `/` is used if the media mount itself is filtered out.
- [x] Block when `free / total < 3%` (`MARMALADE_MIN_FREE_PERCENT`; exactly 3%
  passes). Missing, malformed, zero-total or unmatched readings block, with a
  plain reason, no paths and no chat override. No confirmation card is created.
  Staleness cannot be detected: the response carries no timestamp.
- [x] State the limits honestly (operations runbook): a floor, not a
  reservation. Optional absolute minimum and queue-size blocking: not built.
- [x] **Verified on the Ultra slot:** Sonarr does not report the account quota
  (it lists the container disk and the shared server disk). The account is about
  5588 GiB with 8% free. When `ULTRA_API_URL`/`ULTRA_API_TOKEN` are set, the
  gate reads the quota from Ultra's Storage/Traffic API script instead (fail
  closed, 60-second cache for its two-per-minute limit).
- [x] Owner verified the configured quota API reading against both the Ultra
  dashboard and `quota -s`: dashboard reports 7.82% available, while Marmalade
  reports 7.8% free (rounded to one decimal); `quota -s` reports 5152 G used
  of 5588 G. A read-only HTTPS request from the Ultra slot returned HTTP 200
  and 436 GiB free of 5588 GiB (7.80%), consistent with the dashboard.
- [x] Owner reports rotating the API token and confirming that Marmalade again
  reports 7.8% free. No token value is recorded here.
- [x] Tests: below/at/above threshold, rounding, missing or malformed fields,
  duplicate or unmatched mounts, free space dropping between proposal and
  confirmation, quota parsing and failures, and no write on blocked paths.

*4.B Requester attribution and Sonarr tags*

Goal: every series Marmalade adds is tagged in Sonarr with the family member
who asked, and the same fact is recorded in Marmalade's own audit store. Phase
4 has no household logins, so Phase 5 later derives the name from the signed-in
account.

- [x] **Feasibility, verified on the pinned disposable Sonarr:** tags are
  created with `POST /api/v3/tag` and a series accepts one tag ID on add. Order:
  resolve or create the tag, re-verify, claim, then send the one add. A tag
  failure blocks the add without creating an attempt; an orphan tag is harmless.
- [x] Label `added-by-<slug>` from `MARMALADE_HOUSEHOLD_NAMES`. Without names
  configured there is no picker and no tag.
- [x] **Phase 4 identity (before real logins):** "Who's asking?" on the
  confirmation card, validated by the server and written to the dispatch-claim
  audit row and the Sonarr tag (bound at confirmation, not in the proposal
  digest). This is **self-declared and unauthenticated** attribution, not access
  control. Phase 5 replaces it with the authenticated user.
- [x] Marmalade's SQLite audit is the authoritative record; the Sonarr tag is a
  visible mirror. Existing series stay **unattributed**; no bulk retagging.
- [x] Tests: allowlist enforcement, tag created once and reused, slug
  collisions, tag-create failure, add with tag against disposable Sonarr,
  replay, and no model-controlled requester.

*4.C Per-person usage reporting and limits (research, then a later build)*

Idea: show each person's share of storage and, eventually, require someone near
a limit to free space before adding more.

**Finding: partly possible with the current stack.**

- Sonarr's `GET /api/v3/series` returns each series' `tags` and
  `statistics.sizeOnDisk` (bytes of episode files Sonarr tracks). Summing
  `sizeOnDisk` over series tagged `added-by-<name>` gives each requester's
  **library size**, with no new Sonarr writes. Radarr's movie list can provide
  the equivalent for movies later.
- It is an approximation. It does not include incomplete downloads, seeding
  copies, partial or orphaned files, or non-Sonarr data in the account.
  Hard links make file sizes overstate unique disk use. Shows added before
  tagging, by anyone else, or directly in Sonarr are unattributed. Two people
  wanting the same series are attributed only to whoever added it; a tag can be
  edited in Sonarr; and a removed show silently reduces its owner's usage.
- Percent of what? Define it before building: (a) share of the tagged library,
  (b) share of the account quota (needs the quota from 4.A), or (c) use against a
  per-person allowance. "Sister uses 80%" is only meaningful against (b) or (c).
- Enforcement is a **policy** question, not just a calculation. A hard block
  needs a documented limit, a reporting tool, and a way to explain the next step.
  Because chat deletion is forbidden under the current policy, the first version
  should be **read-only** (a Tier 1 `get_requester_usage` tool and a clear
  message such as "you are near your limit; ask the owner or delete shows in
  Sonarr/Jellyfin"). Chat-based deletion would be its own Tier 3 action with
  irreversible file-loss risks and its own gates; do not infer it from this plan.
- [ ] Decisions to make later: usage definition, per-person or shared limit,
  warn versus block, whether the owner is exempt, and how to treat unattributed
  and shared series. Build only after tagging has run long enough to produce
  meaningful data.
- [ ] Tests when built: usage totals with missing statistics, unattributed
  series, duplicate tags, tag rename, quota unavailable, privacy (a person sees
  their own usage; an aggregate view for the owner is a separate decision).

*4.D Reusable add-media interfaces (Radarr later, lower priority)*

The family mostly uses series, so Radarr movie addition is **not** scheduled
yet. Do build the Sonarr work so a later adapter is mostly configuration and
contract review, not a rewrite.

**Status: partial.** Shared today: the storage gate and household/tag labels
(`internal/addgate`) and the disk-space and tag calls (`arr.Client`, which
Radarr's client embeds). The adapter pipeline, per-service scopes and adapter
contract suite are **deferred until the Radarr adapter starts**, so the seams
are shaped by a second real service rather than guessed.

- [ ] Introduce a small service-neutral add pipeline with these seams:
  `Lookup` (candidate search with stable external IDs), `Resolve` (exact
  candidate and duplicate check), `Defaults` (fixed household settings and
  explicit errors when unavailable), `Preview` (server-only typed draft and a
  redacted card), and `Dispatch` (the single send plus conservative outcome
  classification). Sonarr series is the first adapter; Radarr movie is the second.
- [ ] Make the safeguards **reusable gates**, not Sonarr-specific code:
  storage gate (4.A), requester attribution (4.B), proposal expiry, session
  ownership, duplicate/in-flight/unknown barriers, kill switch, audit, and rate
  limits. A gate returns allow, block with a safe reason, or unknown; unknown
  blocks writes.
- [ ] Keep the model-facing tools small and typed: separate `add_series` and a
  future `add_movie` with closed schemas, backed by the same engine. Do not
  expose one generic "add anything" tool.
- [ ] Parameterize naming and scope. The current action name
  (`sonarr_series_add_live_v1`), attempt scope (`sonarr:series-add:global`),
  default-enable table and endpoint binding are Sonarr-specific; released
  migrations are append-only, so add per-service scopes with new migration
  steps and keep old names working. Barriers must be **per service**, so a movie
  attempt never blocks series and vice versa.
- [ ] A later Radarr adapter must be separately source-reviewed and
  disposable-tested for the user's Radarr version (movie lookup by TMDB ID,
  quality profile, root folder, minimum availability, monitoring, search on
  add, tags, duplicate behavior, and response shape). Nothing here is
  assumed from Sonarr. Radarr exposes `diskspace`, `rootfolder` and tags
  similarly, but verify before relying on it.
- [ ] Tests: a contract-style suite that every adapter must pass (no write
  before confirmation, session ownership, stale preview, concurrent confirm,
  unknown never retried, gates block), run for Sonarr now and Radarr later.

*Existing items now partially met by series addition*

The "Add a series through Sonarr" gate above is implemented and live-verified
for the loopback chat, with fixed defaults (Any profile, destination 1, regular
seasons, monitor new seasons, season folders, search for missing episodes).
Still open: confirming the quota reading on the real slot, independent
review, and the shared household deployment. Unknown outcomes are now
reviewed with `marmalade additions [--confirm]`. The
episode-refresh gates, movie addition and existing-series episode requests
remain separate.

**Phase 4 baseline:** the separate family prototype had distinct sessions, a
curated-catalog tool, and no family write access. Phase 5 adapts its session
synchronization, rate limits, privacy-safe errors, and synthetic tests. The
experimental household mode described in 5.3 is loopback-only and is not
approved for remote family access.

The existing loopback/terminal chat can now use a read-only Sonarr catalog
lookup to find series candidates by title and compare their TVDB IDs with
Sonarr's current list. The lookup may send the title to external metadata
providers. It reports incomplete or failed duplicate checks as unknown and
never treats a missing ID match as proof of absence. Tests use synthetic
services and a scripted model; real-provider behavior and real-model tool
selection have not been verified. Lookup alone is discovery only, not an
approval or write.

Eligible loopback chat now exposes a request-scoped `add_series` tool that
prepares, but cannot dispatch, a live addition. The user confirms the displayed
title and year once; the server uses the `Any` profile, accessible destination 1,
regular-season and new-season monitoring, season folders, and missing-episode
search. That search may start downloads. The server re-reads settings and the
exact candidate before confirmation and claims dispatch durably. A process-local
keyed digest binds the private draft without storing its destination path.
Session-bound proposals and audit records remain after expiry or sign-out;
sessions and the digest key do not survive restart. Test-only proposals cannot
authorize a live add. The older exact-target flags remain supported. Terminal
and family chat retain the read-only policy. Synthetic tests cover session
isolation, concurrent confirmation, unknown responses, stale defaults,
revocation, storage failures, and action isolation.

Successive confirmed additions are allowed after acceptance, including the
same series after a fresh Sonarr check finds it absent. An in-flight or unknown
series result blocks further dispatches; a same-target attempt accepted after
the fresh check also blocks that stale confirmation. Unknown and interrupted
attempts are cleared only by the owner with `marmalade additions --confirm`,
which reads Sonarr, records the outcome, and never resends. The barrier does
not guard other databases,
direct Sonarr writes, other clients, or a restored older database, and external
writers can race the duplicate check. Its endpoint fingerprint binds a URL, not
a stable server identity. Recovery is not automatic.
Independent security/privacy review, wider deployment, and reliable identity
remain open.

**Sonarr 4.0.19.2979 source-contract review (not a live test):** The user
reported this version. The upstream
[release](https://github.com/Sonarr/Sonarr/releases/tag/v4.0.19.2979),
[controller and validators](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/Sonarr.Api.V3/Series/SeriesController.cs),
[resource](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/Sonarr.Api.V3/Series/SeriesResource.cs),
and [UI payload builder](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/frontend/src/Utilities/Series/getNewSeries.ts)
show `POST /api/v3/series` accepts a JSON series resource. The POST validator
requires a nonempty `title`, positive `tvdbId` not already listed, an existing
`qualityProfileId`, and a valid `path` or configured `rootFolderPath`. Sonarr's
UI starts with a looked-up series and sets `rootFolderPath`, `qualityProfileId`,
`seriesType`, `seasonFolder`, `monitored`, `monitorNewItems`, `tags`, and
`addOptions` containing `monitor`, `searchForMissingEpisodes`, and
`searchForCutoffUnmetEpisodes`. The destination's private path would be resolved
server-side, not supplied by the model or shown in the card. The source also
performs further path and title-slug validation after metadata lookup.

In the release's [monitoring logic](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/NzbDrone.Core/Tv/EpisodeMonitoredService.cs),
initial `all` excludes season-zero specials and `none` unmonitors episodes;
`monitorNewItems` independently influences newly discovered seasons. Adding
queues a [refresh](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/NzbDrone.Core/Tv/SeriesAddedHandler.cs)
that [attempts a disk scan](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/NzbDrone.Core/Tv/RefreshSeriesService.cs).
Search can trigger downloads. The duplicate validator performs a lookup before
insertion, not proof of race-safe uniqueness. A created response includes the
resource, but does not prove refresh, search, download, or import completed.
The series preparation checks system status to establish whether the service
claims the source-reviewed app name and version; this is not authenticated
server identity or a dispatch authorization. The reviewed
[status resource](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/Sonarr.Api.V3/System/SystemResource.cs)
contains no stable unique server ID; its instance name comes from
[configuration](https://github.com/Sonarr/Sonarr/blob/v4.0.19.2979/src/Sonarr.Api.V3/System/SystemController.cs).
The global database barrier therefore cannot identify or authenticate a server.
For that version the preview also builds a server-only typed draft using the
selected root path from Sonarr, without returning the path. The sender supports
the confirmed missing-episode search choice and sends at most one application-level
POST, and treats transport errors, unexpected statuses, malformed responses,
or mismatched response fields as unknown. A matching 201 indicates acceptance,
not completion. It is connected to the chat confirmation and storage claim;
the model tool itself only prepares a confirmation.

Opt-in tests ran the preview draft and private sender in separate ephemeral,
pinned Sonarr 4.0.19.2979 containers, with temporary configuration and media
storage and no configured indexers or download clients. Each contacted an
external catalog using a public TVDB fixture, added one unmonitored series with
both searches off, and read it back; the draft test observed a sequential
duplicate return HTTP 400. Both containers were removed. These tests do not
verify concurrent duplicates, real-service timeouts, recovery, or the user's
actual installation and permissions. A separate disposable test exercises the
live proposal, approval, durable claim, search-on-add dispatch and read-back
without configured indexers or download clients.
No series has been added to the user's Sonarr by these tests.

The loopback UI places manually requested episode-refresh previews and
their approve/reject/cancel/dispatch controls in the conversation. The user
still enters an exact Jellyfin ID outside the chat, sees a technical preview,
and must separately approve and dispatch; natural-language action requests,
candidate selection, and household access are not implemented. A dispatch
error is treated conservatively as possibly unknown in the UI. The
10.11.11 dispatch block and read-only agent-tool ceiling are unchanged.

**Exit:** one reviewed private-network chat supports the agreed read questions
and tested add-series, add-movie, episode-request, and metadata-refresh scopes,
with in-chat confirmation, honest outcomes, and durable recovery safeguards.
All participating household users can use those reviewed actions under the
chosen authentication model. Public access requires a separate deployment and
security review.

**Optional Seerr evaluation:** [Seerr](https://docs.seerr.dev/) provides a
separate request interface with Jellyfin integration, moderation, and
Sonarr/Radarr integration. It may be used if the household wants it, but it is
not needed for Marmalade's planned chat-based requests. Its
[sign-in defaults and request limits](https://docs.seerr.dev/using-seerr/settings/users/)
must be independently reviewed before use; they have not been verified on the
household's installation.

### Phase 5 — Ultra-hosted household beta

**Goal:** let the family use the Marmalade chat from their phones and laptops
by running it on the owner's Ultra.cc slot, starting with series requests. This
is a pet project for a small trusted household. The bar is a careful, honest
beta: individual logins, isolated conversations, clear failure messages,
backups, a kill switch, and a staged rollout, without enterprise operations,
high availability, or public sign-up.

**Non-goals:** open registration, public internet marketing, exposing the
existing admin/metrics/health listeners, chat-based deletion, Radarr movie
addition (until its own adapter is reviewed), multi-host deployment, and
treating Ultra's shared infrastructure as a hardened environment.

**Entry conditions from Phase 4:** the storage gate (4.A) and requester
tagging (4.B) are implemented or explicitly deferred by the owner with the
risk written down. The add-media seams (4.D) are not required to start, but new
Phase 5 code must not add more Sonarr-only coupling.

#### 5.1 Verify what the Ultra slot allows (do before writing deployment code)

Documented facts to build on, from Ultra's
[generic software guide](https://docs.ultra.cc/unofficial-application-installers/generic-software-installation):
custom software is allowed within the Terms of Service and Fair Usage Policy;
it cannot need root, `sudo` or Docker, and cannot place files outside the home
directory; it must use a port from the slot's **assigned range**; a user-level
systemd service lives in `~/.config/systemd/user` and is managed with
`systemctl --user`; HTTPS can be provided by an Nginx snippet in
`~/.apps/nginx/proxy.d/` that proxies a `/baseurl/` to `127.0.0.1:PORT`; custom
applications are **not officially supported**. The
[FAQ](https://docs.ultra.cc/getting-started/faq) states that infrastructure is
shared, resource and IO use is monitored, and apps may be stopped or limited.
Its disk tools are `quota -s` and `app-stats show -s disk`.

Checklist (record results in the runbook; nothing here is assumed):

- [ ] SSH works; `uname -m` confirms the target architecture; a statically linked
  Linux Go binary runs. Marmalade uses a pure-Go SQLite driver, so a
  `CGO_ENABLED=0` cross-build from Windows should work; confirm by running the
  tests and `marmalade check` on the slot.
- [ ] Assigned port range (`app-ports free`) and which port Marmalade
  will use. Do not use a port outside the range.
- [ ] A `systemctl --user` service starts at login or boot, restarts on failure,
  and **survives SSH logout and slot restart**. Whether the slot honors
  user lingering is unverified; if not, find the supported alternative
  (for example the application-monitor/cron approach in Ultra's docs) before
  relying on it.
- [ ] The Nginx proxy path is reachable over HTTPS, and whether it is publicly
  reachable **without any Ultra-level login**. Assume it is public until shown
  otherwise.
- [ ] Marmalade can reach Sonarr on the same slot (likely
  `http://127.0.0.1:<sonarr-port>`, which the current literal-loopback endpoint
  rule accepts), other required media services, and the OpenAI API (outbound
  HTTPS), within resource limits.
- [ ] Memory and CPU footprint of the Marmalade process under idle and a chat
  turn, against the slot's limits, and `quota -s` versus Sonarr `diskspace`
  (see 4.A).
- [ ] Whether other slot users can connect to a `127.0.0.1` port on the shared
  host. Treat loopback as reachable by other slot users regardless of the
  result; backend account authentication and authorization must reject
  unauthenticated direct requests. Never rely on loopback, source addresses,
  Nginx authentication, or forwarded headers as identity.
- [ ] Optional isolation: ask Ultra whether its Nginx can proxy to a per-user
  Unix-domain socket, and verify Nginx worker identity and socket permissions.
  Do not assume UDS support; it is an additional transport barrier, not a
  substitute for backend authentication.
- [ ] Optional: whether a private-network option (for example a userspace VPN)
  is permitted and practical for every family device.

**Checklist update 2026-12-31:** The owner connected over SSH. `uname -m`
reported `x86_64`, `app-ports free` listed unallocated ports (none is reserved
for Marmalade yet), and `systemctl --user is-system-running` reported
`running`. The latter does not establish restart or logout persistence.
The owner has since rechecked that candidate port `40414` is still available;
it has not been allocated to or used by Marmalade. `quota -s` reports 5152 G
used of a 5588 G limit, approximately 436 G or 7.8% free from rounded values.
The owner confirms the Ultra dashboard says 7.82% available and local Marmalade
reports 7.8% free from the configured quota API, consistent to one decimal.
The owner also tested the quota endpoint from the Ultra slot: a read-only HTTPS
request returned HTTP 200 and 436.00 GiB free of 5588.00 GiB (7.80%).
The owner copied the amd64 store-test binary to the slot and the complete
synthetic store suite passed (`PASS`, exit code 0). It took longer than on the
development machine but completed; this is not a live-service test. `strace`
was denied by the shared host's ptrace policy and was not needed. The
current amd64 application cross-build also passed a no-network Linux
container smoke check (`serve -h`). The owner also copied it to the slot and
confirmed the same help output; exit code 2 is the current CLI's expected
help handling. This checks execution only and did not start a server, load
configuration, or contact services. Do not expose the current loopback UI.
The owner reports `loginctl show-user "$USER" -p Linger` returned `Linger=yes`
and `systemctl --user show-environment` succeeded. This does not yet verify a
service stays active after an SSH disconnect or slot restart. The temporary
`marmalade-linger-check.service` was active after disconnecting and reconnecting
over SSH, confirming user services survive logout. The owner then confirmed
the temporary unit is `inactive`. The slot has not been restarted.
CGO-disabled
Linux application and store-test binaries were cross-built for amd64 and arm64
in the session workspace. The amd64 binaries ran against synthetic data in a
network-disabled Linux container; fresh application and store-test binaries
were built for both architectures on 2026-12-31, and the fresh amd64 store
test passed with synthetic data in a network-disabled Linux container. The
four binaries have no dynamic interpreter; neither architecture has been
tested on the slot.

**Ultra support response 2026-12-31:** Ultra permits Marmalade as a private,
non-commercial application for a small number of family members, provided it
always requires login, stays within the Fair Usage Policy, lives under the
home directory, uses no root/`sudo`/Docker, and listens on a port assigned to
the service. Ultra does not support configuring or troubleshooting custom
applications or Nginx rules; its generic software guide is the reference, and
the owner can edit the home-directory proxy configuration. Support explicitly
warned that the servers are shared and a local listener must not be treated as
private. It referred HSTS and Unix-domain-socket questions to the community.
This confirms policy permission, not the actual proxy behavior or a port
assignment for Marmalade. The linked assigned-ports guide clarifies that
`app-ports free` lists unallocated ports usable by custom apps; recheck
40414 in that output immediately before use. The generic Nginx example uses
`proxy_pass http://127.0.0.1:PORT` without a URI suffix and sets
`X-Forwarded-Host`, but not `Host` or Marmalade's required
`X-Marmalade-Client-IP`. Marmalade checks `Host` directly and requires the
client-IP header only for per-IP login throttling, so the owner's route config
must explicitly set both headers; neither header is authentication. Still to
verify: actual hostname/path, path and `Host` behavior, header overwrite and
which address `$remote_addr` represents; HSTS; optional UDS support and
permissions; outbound API reachability; and resource use under the slot's
limits. See Ultra's [generic software guide](https://docs.ultra.cc/unofficial-application-installers/generic-software-installation)
and [assigned-ports guide](https://docs.ultra.cc/unofficial-ssh-utilities/assigned-ports-command).

#### 5.2 Access model options (choose and record)

| Option | Family experience | Main risks and notes |
| --- | --- | --- |
| **A. HTTPS URL behind Marmalade logins** (recommended start) | Bookmark and sign in on any device | Publicly reachable login page; needs per-account rate limits, strong passwords, secure cookies, and no secrets in pages or logs. Uses Ultra's Nginx. |
| **B. Option A plus an Nginx basic-auth layer** | A second prompt, usually saved by the browser | Cheap second barrier before the app; adds friction; manage the htpasswd file in the slot. |
| **C. Private network only** | Install and join a VPN on each device | Smallest exposure but highest family friction; feasibility on a shared slot is unverified. |
| **D. Move to a small VPS or home server** | Same as A or C | Only if the slot fails 5.1; then add Docker/IaC (Terraform/Ansible) as a later task. |

**Owner decision 2026-12-31:** choose **A**, HTTPS through Ultra's Nginx
behind individual Marmalade logins, without an additional Nginx basic-auth
prompt. Treat the HTTPS route as public and the loopback listener as reachable
by other slot users. Backend account authentication is mandatory regardless
of those network boundaries. The code review is complete; verify the live
proxy, headers and TLS on Ultra before family access.

#### 5.3 Application changes needed to run behind the proxy

The server still binds only to `127.0.0.1`; that is a network restriction,
never authentication. It requires an exact `Host` and `Origin`, and every
sensitive household API operation checks the server-side account session
before processing the request, including requests that arrive directly from
loopback. Login has a short-lived, single-use CSRF token; authenticated
state-changing requests use a session-bound CSRF token. Configured proxy mode
requires an exact HTTPS origin, supports a base path, and sets Secure,
HttpOnly, SameSite=Strict cookies scoped to the household path. Proxy metadata
is not authorization; `X-Marmalade-Client-IP` is used only for IP-based login
throttling and must be overwritten by Nginx. The unit remains uninstalled, and
the actual Ultra route, forwarded-header behavior, TLS and HSTS are unverified.

**Started:** the family prototype now hashes its in-memory passwords
with salted bcrypt and rejects passwords longer than bcrypt's 72-byte limit.
The state database also has persistent household accounts and owner commands
to add, reset, disable, enable, revoke, and list them. Stored-account session
checks are wired into the experimental `serve --household-loopback` mode;
the default loopback admin login remains unchanged. Household deployment
gates remain open where noted below.
The prototype now shares one in-process conversation between an account's
active sessions, serializes sign-ins, chats and resets per account even across
session expiry, and clears that account's stored family history without
deleting another account's history. The latest 100 saved exchanges are
displayed only to their account after sign-in; up to the latest eight are
restored into that account's model context when history is enabled.
The owner can read chats through database or backup access, but there is no
owner history browser. Deletion does not erase existing backups or information
already sent to the model provider; tell family members before inviting them.
An account-aware series-dispatch claim now checks the current credential
version and requester label inside the existing database transaction, including
label collisions. A prototype helper derives the requester from the signed-in
session rather than a request field.
Account creation now rejects names that cannot produce an unambiguous
requester label, so this limitation is reported before an invite is issued.
An isolated household media registry can now search candidate titles and years,
report quota without configuration details, and request a confirmation through
a turn-scoped callback. It excludes service IDs, paths and administrative tools.
It can also search tracked series and streaming-library series or movies, and
list a tracked season's episodes by title and year, and report a privacy-safe
series download queue, without exposing service IDs, release filenames or
paths. A listing or reported file does not establish that it is playable;
broader household reads remain open.
A separate loopback-only prototype now connects that registry to account-bound
proposal and confirmation handling. It resolves exact title and year, derives
the requester from the session before tagging, and checks the account again
inside the durable dispatch claim. Fake-Sonarr tests cover account isolation,
spoofed requesters, replay and one-confirmation adds. Direct and synthetic HTTPS
reverse-proxy integration tests verify that unauthenticated requests to
history, chat, confirmation, reset and logout are rejected. These tests do not
verify Ultra's live proxy or shared-slot network isolation.
Stored-account prototypes now enforce account-scoped login lockouts, a shared
32-turn in-process concurrency cap, and 100 messages per account per UTC day
in SQLite. Counts survive restart and are pruned after seven days. Per-IP
limiting is implemented in the prototype. The proxy-provided client address
affects throttling only; it is never used to authenticate or authorize.
Owner account creation, reset, enable/disable, session revocation and listing
are recorded in an append-only SQLite administrator audit table. Account
mutations and their audit records are committed atomically.
The owner's process logs warn at 80% of the monthly model budget for settled
spending and separately for spending plus unsettled reservations. This is not a
phone notification. Budget-denied and other model failures have separate,
plain-language household messages.
The prototype has larger touch targets and a distinct confirmation card; a
local browser check exercised sign-in and synthetic accepted, already present,
not-added, expired-session, server-error, interrupted and unknown confirmations.
Uncertain results say not to retry, including when a session expires during a
dispatch. Real-phone checks remain open.

- [ ] **Public origin and proxy trust.** Code support is implemented for one
  exact HTTPS origin, origin/host checks, a configured base path, Secure
  cookies, and strict CSP. The route and TLS are tested only with a synthetic
  HTTPS proxy. Verify Ultra Nginx path preservation, that it overwrites the
  IP-throttling header, HSTS, and same-origin app interactions before exposure.
  Apps on the same Ultra hostname share an origin; cookies are scoped to the
  household path, but the live route still needs review.
- [x] **Individual logins.** Named accounts use bcrypt hashes in SQLite;
  owner commands add, reset, disable, enable, revoke sessions and list
  accounts. Server-side sessions are revocable and expiring. Generated
  passwords are shown once and not stored in plaintext.
- [x] **Rate limiting.** Per-account lockouts, per-IP login throttling, a
  shared in-process concurrency cap and a per-account daily message limit are
  implemented. The proxy IP header affects throttling only; its live Nginx
  overwrite behavior remains unverified.
- [x] **Per-user conversations.** Create an isolated agent session and history per
  account (reuse the useful session map, limits and tests from the family
  prototype rather than building a separate family product). Prove two users
  chatting at once never see each other's context, answers, proposals, or
  history. Add "clear my history" and a retention decision for owner access.
- [x] **Requester from the session.** The authenticated account name replaces the
  Phase 4 "Who's asking?" choice and drives the Sonarr tag and audit record. A
  user cannot request on another's behalf.
- [x] **Spend and abuse limits.** Keep the monthly OpenAI budget, add a per-user
  daily message cap and a global concurrent-turn cap, clear budget-exhausted and
  provider-outage messages, and an alert before the monthly limit is hit.
- [x] **Kill switch and read-only mode.** `marmalade additions --disable`
  pauses additions immediately and stays on after restarts (previously a restart
  undid it); `--enable` plus a restart resumes. `serve --disable-live-series-add`
  is the read-only mode. Tested synthetically, including in the container run;
  the slot drill is in stage 2.
- [x] **Messages for people, not engineers.** Sign-in, limit, save, delete and
  confirmation errors are plain language. A confirmation rejected before
  anything is sent now says nothing was added; uncertain results still say not
  to retry.
- [ ] **Mobile-friendly chat** on current iOS Safari and Android Chrome, readable
  confirmation card, large tap targets, and accessible labels. Password-manager
  sign-in form, busy indicator, delete confirmation and phone-typeable
  passwords are in; checked at a 390 px browser width. Real phones remain.
- [x] **Backend authentication, CSRF and owner audit.** Sensitive APIs reject
  requests without a valid account session regardless of loopback origin.
  Login and authenticated state-changing requests require CSRF tokens.
  Account-management operations append persistent audit events atomically
  with account mutations. The default household page does not expose upstream
  application API keys.

**Fixed 2027-01-01:** the sign-in token was single-use, so one mistyped password
blocked every retry until the page was reloaded. It is now a signed token that
expires after an hour.

#### 5.4 Packaging, deployment and state migration

- [x] **Deploy kit.** `deploy/ultra/package.ps1` builds a checksummed Linux
  package from the working tree; `install.sh` puts it in a versioned directory
  with a `current` symlink and starts nothing. CI also builds an amd64 binary.
- [x] **Settings and units.** Secrets live in a mode-600
  `~/.config/marmalade/server.env`. The user unit restarts on failure, starts
  read-only, appends to a log file and uses the default database paths. Log
  rotation is not set up; check its size monthly.
- [x] **State migration decision.** The slot starts with a fresh
  `state.sqlite`, so the endpoint binding needs no rebind command. Resolve any
  unknown addition on the PC first, optionally carry `budget.sqlite`, and run
  one instance per Sonarr. Losing PC chat and attempt history is accepted.
- [ ] **Backups.** `marmalade backup` takes integrity-checked `VACUUM INTO`
  snapshots; a daily timer keeps 30 days. A synthetic restore passed. Enable the
  timer and check a restore on the slot.
- [x] **Upgrades and rollback.** Migrations are append-only; the runbook takes a
  backup before an update, because older binaries refuse newer databases.

The [runbook](docs/household-runbook.md) has the commands. In a disposable
container, the package installed, passed `verify.sh` behind real Nginx with TLS
using `deploy/ultra/nginx-marmalade.conf`, kept the pause across a restart and
produced a backup. This does not prove Ultra's front end, systemd or phones.

- [ ] Optional: reuse `watch` and ntfy on the slot for "Marmalade is down" and
  low-disk alerts. Run one watcher per state database.

#### 5.5 Staged beta rollout and test plan

1. **Read-only, owner only.** Deploy with live additions disabled. Check login,
   questions, restart, and logs on the slot.
2. **Owner adds.** Enable additions. Add one real series, confirm its tag and
   audit record, then exercise the storage gate by temporarily raising the
   threshold (never by filling the disk).
3. **One family member.** Invite the sister. Watch the first sessions, spending,
   messages she finds confusing, and the real storage picture.
4. **Household.** Add the remaining members after a stable week.

Tests and drills before step 3 (synthetic or disposable data unless noted):

- [ ] Concurrent chats from two accounts, cross-user access attempts by ID and
  direct API calls, privilege-escalation attempts, stolen-cookie and revoked or
  expired session behavior, prompt injection in titles, and deletion of a
  user's history.
- [ ] Failure injection: Sonarr down, Sonarr slow, OpenAI error or budget
  exhausted, database locked or full, process restart with a pending proposal,
  and an unknown outcome followed by a duplicate request. Confirm messages are
  understandable and no write is retried.
- [ ] Backup and restore drill, kill-switch drill, upgrade-and-rollback drill.
- [ ] Browser checks on real phones; HTTPS, cookies, CSP, and header review at
  the public URL.
- [ ] `govulncheck` and a dependency review; run `go test -race` in CI or on a
  CGO-capable host (the Windows desktop lacks a C compiler; a manual run of the
  full suite in a `golang:1.26` Linux container passed with no races reported);
  and a focused security/privacy review of the public login, the proxy trust,
  and the same-origin risk from 5.3.

Synthetic household drills now cover a failed history save, a pending proposal
across restart, and unknown Sonarr outcomes from a service error or interrupted
slow request; a new confirmation does not dispatch a duplicate. `go vet
./...`, `go test ./...`, and `go test -race ./...` in an isolated `golang:1.26`
container passed. The race-test copy was built from Git-listed files while
excluding `.env` files.

An independent security review of the current household backend authentication,
authorization, CSRF, session, proxy handling, and admin audit changes found no
vulnerabilities. It did not access live services or verify Ultra's Nginx
configuration, HTTPS route, forwarded-header behavior, or isolation from other
slot users. It is not approval for family access; the real proxy, slot and
rollout checks remain open.

A second review on 2027-01-01 of the deploy kit and later changes found one
medium issue: while Marmalade was stopped, another slot user could take its
loopback port and Nginx would publish their sign-in page. Fixed by requiring a
TLS certificate on the published listener that Nginx verifies; an impostor on
the port got a `502` in the container test. The same applies to loopback
service URLs, so the slot configuration uses the services' HTTPS addresses.
The reviewer re-checked the fix by reading it and found it closes the issue with
no new vulnerability; Ultra's own Nginx still needs the runbook's impostor
check.

#### 5.6 Operating the beta

- [x] A one-page owner runbook: start, stop, update, back up, restore, rotate
  secrets, reset a family password, revoke sessions, disable additions, and
  reconcile an unknown add (check Sonarr first; use the reviewed
  `marmalade additions --confirm` command, never edit the database).
  *Status: [docs/household-runbook.md](docs/household-runbook.md); its commands
  have not been run on the slot.*
- [x] A short family guide: how to sign in, how to ask for a show, what the
  confirmation means, what "unknown" or "storage low" means, and who to tell.
  *Status: [docs/family-guide.md](docs/family-guide.md).*
- [ ] Review monthly: OpenAI spend, storage, failed or unknown additions, and
  whether the per-person usage report (4.C) is worth turning into a limit.

**Phase 5 exit:** the owner and at least one family member have used the
Ultra-hosted chat over HTTPS for a stable period; logins, per-user isolation,
requester tagging, the storage gate, backups with a tested restore, the kill
switch, and the failure drills pass; the known risks (shared hosting, public
login, same-origin apps, self-declared names if any remain, and Sonarr
attribution limits) are written down and accepted; and the operator runbook is
complete enough to recover without the chat.

## 8. Safety model (design now, enforce in Go)

| Tier | Examples | Policy |
| --- | --- | --- |
| 1 — Read | Queues, health, diffs, disk | Always allowed |
| 2 — Auto-safe | No action approved yet | Disabled until a separate risk review, testing, and explicit user approval |
| 3 — Approve | Individually reviewed, narrowly scoped actions | Requires explicit human approval and verification or an honest unknown outcome |
| 4 — Forbidden | Delete media, change credentials/global config, arbitrary shell | Never exposed |

Rules: every tool declares a permission tier and is checked in Go at the call boundary; the system prompt is guidance, never authorization. Log tool/action summaries for audit, default future writes to dry-run, keep secrets out of logs/prompts/tool results, and treat filenames/log text as untrusted input. Phase 1 only implements Tier 1; represent tiers and roles in the registry early.

## 9. Naming

**Marmalade** is the chosen project name. It is memorable and family-friendly without preventing a professional presentation: lead the README with the operational problem, architecture, safety design, and measured results. Keep "Jelly Helper" as an optional greeting or family-facing nickname, not a separate project identity.

| Name | Vibe | Notes |
| --- | --- | --- |
| **Marmalade** | Jelly → marmalade pun | **Chosen.** Cute, memorable; pair with an ops-forward README and tagline |
| **jelly-helper** | Fun, family-recognizable | Existing repo name; can remain temporarily or be renamed to Marmalade after setup |
| **Jellywarden** | Guardian of the Jelly stack | Playful but credible |
| **Reconcilarr** | Reconciler + `*arr` naming convention | Signals the data-quality angle; very on-theme |
| **Stackwarden** | Generic infra guardian | Not media-specific → scales to the "plugin" story |
| **MediaOps** | Plain, professional | Clear to recruiters; likely crowded |
| **StackSentinel** *(from idea.md)* | Infra monitoring | Good, generic |
| **Arrbiter** | `arr` + arbiter (resolves conflicts) | Clever; may read as too jokey |
| **OpsJelly** | Ops + Jelly | Bridges both audiences |

Suggested tagline: **"An agentic operations assistant for your media stack."** Consider renaming the GitHub repo and Go module to `marmalade` when ready; it need not delay setup. Check package-name availability and trademark conflicts before public release.

## 10. Resume / portfolio framing (agentic operations)

Draft bullets (only claim what you've built, and replace with measured numbers once you have them):

- Built Marmalade, a Go-based agentic operations assistant that uses LLM tool calling to investigate and explain issues across six media services, grounded in typed API integrations rather than model guesses.
- Implemented ID-based cross-system reconciliation that collapses systemic faults (e.g., season-wide episode offsets) into single actionable findings.
- Designed a bounded agent/tool architecture with server-side credentials, role-based permissions, approval gates, conversation audit history, and evaluations for tool selection and grounded answers.
- Instrumented with Prometheus/Grafana and structured logging; shipped via GitHub Actions with automated tests, linting, secret scanning, and container/binary releases.

Portfolio checklist: private repo → history/secret review → public; mock-stack demo mode; short demo video; ADRs; README with architecture diagram.

## 11. Suggested timeline (part-time, flexible)

| Week | Focus |
| --- | --- |
| 1 | Phase 0: install tools, collect credentials, smoke test, repo bootstrap + CI |
| 2 | Phase 1a–1b: config, HTTP client, `check` command, core service clients |
| 3 | Read-only tool registry, Go OpenAI adapter, `chat` CLI, first investigation flow |
| 4 | Reconciler + tests, SQLite conversation/findings store, authenticated web chat + mock stack |
| 5 | `watch`, ntfy notifications, agent scenario tests and usage/cost limits |
| 6+ | Observability, reviewed action safeguards, then one household chat with approved media requests |

## 12. Open questions / decisions to make

1. Does the Ultra.cc external URL accept API-key calls from your PC, or do we need a tunnel/on-box deployment? (Answered by §4.6.)
2. Does Ultra.cc allow long-running custom processes on your plan? (Ultra's docs
   permit user-level custom apps and systemd user services; whether yours
   restarts reliably, honors resource limits, and survives logout is checked in
   Phase 5.1.)
3. If desired, is optional Jellyseerr/Seerr installed or available as an app?
4. Which household members need the chat, and on what devices (phones, TVs, laptops)?
5. Which OpenAI model do you want to start evaluating? Configure it by name rather than hard-coding it, and verify availability when implementing.
6. Household logins: individual accounts are chosen for privacy, attribution,
   session revocation and per-person limits.
7. Which quality profiles, destinations, monitoring defaults, and search
   behavior should be shown for each requested series, movie, or episode?
   (Series defaults are decided: Any profile, destination 1, regular seasons,
   monitor new seasons, season folders, search on add. Movies are undecided.)
8. Storage gate: is 3% of the destination volume right, and should Marmalade use
   Sonarr's `diskspace` or the Ultra account quota (`quota -s`)? Should it also
   enforce an absolute minimum such as free GB?
9. Which household names go on the requester allowlist, and what tag label
   format is acceptable in Sonarr?
10. Per-person usage: measure share of library, share of quota, or a per-person
    allowance? Warn only, or block? Is the owner exempt? Deletion by chat stays
    out of scope unless separately approved.
11. Phase 5 access: the owner chose HTTPS behind individual Marmalade logins
    (option A); actual proxy isolation and slot support remain unverified.
12. Should "memory" also mean RAM or process limits on the Ultra slot? This plan
    assumes storage; RAM is a Phase 5 operations check.

## 13. Immediate next steps

1. **Phase 4.A:** the configured quota API matches the dashboard to rounding
   locally (7.8% versus 7.82%) and returned HTTP 200 with 7.80% free from the
   Ultra slot.
2. **Phase 4.B:** requester tagging is built. The admin interface uses the
   optional `MARMALADE_HOUSEHOLD_NAMES`; household chat uses the signed-in name.
3. **Phase 4.D:** shared gates and calls are in place; finish the adapter
   pipeline when Radarr starts. Do not build Radarr yet.
4. **Phase 5, next:** the owner installs the prepared package on the slot and
   runs `verify.sh`, following [the runbook](docs/household-runbook.md).
5. **Phase 5.5:** read-only stage, then owner additions, real-phone checks,
   restore and pause drills, and only then the first family account.
6. Phase 3 episode-refresh gates, existing-series episode requests, metadata
   refresh scopes, per-person usage limits (4.C), and Radarr remain later, in
   that order of priority, and do not block the series beta.
