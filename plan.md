# Marmalade — Project Plan

> Project name: **Marmalade** — "Jelly Helper" can remain the family-facing nickname.
> Source brainstorm: [idea.md](./idea.md). This plan supersedes it where they differ.

## 1. Vision: an agentic media-operations assistant

The goal is an **LLM-powered chatbot that can investigate and manage your media stack through well-defined, testable tools**. The agent should reason across Sonarr, Radarr, Jellyfin, Prowlarr, SABnzbd, and qBittorrent, explain what it finds, and eventually carry out approved repairs.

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
 Family ───► Marmalade chat UI (web, mobile-friendly; CLI for development)
                    │ user message
                    ▼
             Go agent orchestrator ───────────► OpenAI API (server-side credential)
                    │ tool calls                         ▲
                    ▼                                    │ selected tool results
         policy-checked tool registry                    │
          ├── read-only app clients ── HTTPS ──► Sonarr / Radarr / Jellyfin / Prowlarr /
          │                                      SABnzbd / qBittorrent
          ├── monitors + reconciler ──► findings, health and cross-app comparisons
          └── (later) approved actions ──► runbooks with verification + audit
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

## 6. Chatbot and family interface

The chatbot is the primary way to use Marmalade; the CLI is for developer workflows and scheduled automation. Keep the UI simple and mobile-friendly, and don't make family adopt Discord.

| Audience | Need | Recommended UI |
| --- | --- | --- |
| **You (admin)** | Investigate, understand, and later approve repairs | Authenticated Marmalade web chat + CLI; ntfy push notifications for unattended issues |
| **Family** | "Can I get show X?" and "Where's my episode?" | Jellyseerr for requests; later limited, plain-language Marmalade chat |

Family options, roughly in order of recommendation:

1. **Jellyseerr / Seerr (request manager)** — the standard solution. Family logs in with their *existing Jellyfin account*, searches, clicks "Request"; it feeds Sonarr/Radarr automatically. Check whether Ultra.cc offers it as a one-click app. This solves "request things" with **zero custom code** — Marmalade then adds the ops brain behind it.
2. **Marmalade web chat** (Phase 1 for admin, later family access) — a mobile-friendly chat where people can ask "Where's my episode?" and receive a sourced, plain-language status. Add to phone home screen as a PWA if useful. Go templates + HTMX is enough; no SPA required.
3. **Email notifications** from Jellyseerr/Jellyfin ("your request is available") — families already read email.
4. **Family access to the agent** (later phase) — authenticate family accounts and restrict them to a small read-only tool set; answer request/download status without exposing admin controls or server details.
5. **SMS/WhatsApp/Telegram bot** — possible (Twilio costs money; Telegram is easy but only helps if family uses it). Low priority; ask them.
6. **Discord** — keep for **you only** (alerts/approvals via webhook, maybe slash commands later). Don't make family adopt it.

Decision for now: Phase 1 = authenticated Marmalade web chat + CLI + ntfy. Use Jellyseerr for requests when ready; expand Marmalade chat to family only after authentication, role boundaries, and privacy behavior are tested.

## 7. Roadmap

| Phase | Theme | Highlights |
| --- | --- | --- |
| **2** | **Agent quality, reliability & observability** | Establish measurable read-only quality; improve scripted and opt-in live evals; measure actual model usage alongside estimates; add privacy-safe metrics, logs, traces and a dashboard; harden and test the authorization boundary. No media-service writes. |
| **3** | **Safe actions & approvals** | After the Phase 2 readiness gate: one narrowly scoped admin action, preview and explicit approval, durable audit and conservative verification. Prototype only against synthetic/disposable services first. |
| **4** | **Family access + Jellyseerr** | Separately gated read-only family chat, per-user identity and privacy, safe deployment, and an evaluation of Jellyseerr for requests. No family access to admin actions. |
| **5** | **Deployment & IaC** | Cross-compiled release binaries (GoReleaser), systemd user service or on-box process, or small VPS via Docker; Terraform/Ansible; secrets handling; automated releases via GitHub Actions |
| **6** | **Agent extensibility** | Optional MCP server/client integration (Go MCP SDK) to expose or consume tools; additional models behind a provider interface; retrieval over operational history only if a real use case emerges |
| **7** | **Evals & chaos** | Fault-injection scenarios against the mock stack (stalled torrent, failed import, wrong series ID, disk full, malicious string in a log); score diagnosis accuracy, safety violations, latency, cost per model (Python harness is reasonable here) |
| **8** | **Portfolio polish** | Demo mode with fake data, 2–3 min demo video, architecture diagrams, changelog/releases, README with measured results |

### Phase 2 — Agent quality, reliability & observability

**Goal:** make read-only investigations measurably useful, diagnosable, privacy-conscious, and reliable before designing or enabling any mutation of the media stack. Phase 2 adds no Sonarr, Radarr, Jellyfin, download-client, indexer, filesystem, or shell write capability.

**Status:** Phase 2 is closed by the user's decision on 2026-12-29, with the
unchecked items below retained as open limitations and pre-write gates, not
represented as passed. Phase 3 design and disposable-test preparation are
authorized; live writes are not. In particular, CI is red and the evaluation
baseline and dashboard with live metric data remain unverified.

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

Phase 3 must not begin adding live write calls until all of these are true:

- [ ] All Phase 2 exits above are met and the full CI pipeline is green. *Status: CI on `main` fails at commit 3b966ce ([run](https://github.com/tmeazell1/marmalade/actions/runs/52587948498)). `govulncheck` reports three reachable vulnerabilities in `go.opentelemetry.io/otel/sdk` v1.29.0. The dependency upgrade was denied and has not been applied; subsequent CI checks remain unverified.*
- [ ] Read-only evaluation scenarios cover every current tool family and critical failure mode; their baseline and known limitations are documented.
- [ ] The user has reviewed the privacy/data-flow documentation, telemetry defaults, and any live-model evaluation behavior. *Status: the user signed off on privacy/data flow on 2026-12-29; separate review of telemetry defaults and live-eval behavior is not recorded.*
- [x] The Go policy boundary proves that only Tier 1 tools execute; all other tiers fail closed. No arbitrary URL, shell, filesystem mutation, or unregistered tool path exists. *Status: the ceiling is fixed at `TierRead` in `tools.New`; `internal/tools/policy_test.go` and the pre-request argument tests pass.*
- [ ] A Phase 3 action inventory names the exact endpoint and payload, expected impact, preconditions, idempotency, rate limit, approval rule, verification method, timeout/retry behavior, and recovery/rollback limitation for each proposed action.
- [ ] The first write action is tested against a disposable mock stack with a fake model and fault injection. No test points at the user's real media services.
- [ ] Approval UX, actor identity, approval expiry, cancellation, duplicate submissions, race conditions, and append-only audit storage are designed before implementation; chat text or model output alone never counts as approval.
- [x] The user explicitly approves starting Phase 3. *Status: the user requested Phase 3 pre-work on 2026-12-29; design and disposable-test preparation only. This does not authorize implementation of live write calls or a production action.*

**Non-goals for Phase 2:** write tools, automatic repair, family/remote access, changing credentials or global service configuration, delete/cleanup operations, arbitrary shell or filesystem actions, and unreviewed external telemetry.

### Phase 3 — Safe admin actions and approvals

**Recommendation:** complete the remaining pre-write gates, then start with **one
admin-approved action on one existing item**, not a general-purpose write API
or family access. Design and disposable-mock work can happen while preparing
the gate; no live media-service mutation is authorized by this plan. Keep the
current Tier 1 policy ceiling until the pre-write gate is met and the user
separately approves live write implementation. A later live rollout needs a separate explicit
approval for the exact action and target.

The recorded audit is a useful baseline, not a repair queue: findings can
represent separate checks on the same item, and library integrity is a matching
measure, not proof that data is wrong. Review findings privately and identify
one reproducible problem before proposing any action. Never turn the baseline
into a bulk or automatic repair.

#### 3.0 Finish the prerequisite gate

- [ ] Finish or explicitly resolve the unchecked Phase 2 quality, telemetry,
  privacy, and CI items above before live write implementation. Review the baseline's measurement
  limits; do not infer a production error rate or proven timeout behavior from
  a run with none observed.
- [ ] Have the user review [docs/data-flow.md](docs/data-flow.md), telemetry
  defaults, any live-eval behavior, and the proposed action's side effects.
  Keep real titles, paths, raw responses, and credentials out of fixtures and
  shared reports.
- [ ] Document the action inventory, approval UX, actor identity, expiry,
  cancellation, race handling, and audit design before implementing the action.
  Test the first write only against disposable services with a fake model and
  fault injection. User approval to start Phase 3 does not authorize a live
  request by itself. *Initial design: [docs/phase3-prework.md](docs/phase3-prework.md);
  contract and implementation decisions remain unverified.*

#### 3.1 Select and specify the first action

**Candidate, not yet approved:** request a metadata refresh for **one existing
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
Choose and pin explicit non-recursive, non-replacing options only if that
version supports and actually honors them. Reject series, seasons, libraries,
missing/ambiguous IDs, and unsupported versions; do not silently broaden scope.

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
- [ ] Defer adding media, searches/downloads, queue removal, global scans,
  config changes, file operations, and bulk actions. Each future action needs
  its own inventory, tests, and explicit rollout decision; no arbitrary URL,
  shell, or filesystem mutation tool.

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
- [ ] Require a deliberate authenticated admin action in the local UI,
  separate from chat text, for the exact proposal. Provide reject, cancel,
  expiry, and clear before/after-send behavior. Cancellation before dispatch
  prevents sending; cancellation after dispatch cannot promise to undo it.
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

- [ ] After all Phase 2 gates and disposable tests pass, present the exact
  action, target, credentials/permissions, side effects, rollback limits, and
  recovery plan to the user. Get explicit permission for a single live test;
  a green test suite or chat request is not permission.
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

#### 3.6 Family interface: design now, implement separately

**Recommendation:** retain a loopback-only admin interface during Phase 3 and
plan a separate Phase 4 read-only family interface. If family access becomes
the higher priority, it may be scheduled before live write rollout, but only
after Phase 2 and its own identity, authorization, privacy, and deployment
gates; it does not depend on enabling writes. Evaluate Jellyseerr/Seerr as the
family request UI rather than building request/download actions into Marmalade
first.

- [ ] Choose the intended deployment and trust boundary: local network,
  private network, or public service. Specify TLS termination, trusted proxies,
  host/origin checks, firewall rules, session cookies, and incident/revocation
  procedures before exposing anything. The current loopback password prototype
  is not suitable for remote or family use as-is.
- [ ] Design individual accounts, authentication and recovery, role changes,
  session expiry/revocation, CSRF protections, abuse/rate limits, and server-side
  authorization. Review whether Jellyfin identity can be integrated safely;
  do not assume its accounts or API keys supply the required authorization.
- [ ] Define a minimal family read-only allowlist and per-user visibility.
  Never expose admin health details, paths, credentials, findings, approvals,
  model traces, or another person's chat/history. Enforce every restriction
  at the tool and data boundary, not just in the UI or model prompt.
- [ ] Design separate per-user sessions and conversation storage, deletion and
  retention, OpenAI data disclosure, consent and household privacy, and spend
  limits. The existing shared admin session/history and global budget are not
  sufficient evidence of family isolation.
- [ ] Test cross-user access, role escalation, session theft/revocation, prompt
  injection, direct API access, concurrent chats, privacy-safe errors, and
  mobile accessibility using synthetic users and data. Perform a privacy and
  security review before a separately approved limited family rollout.

Other ideas parked for later: duplicate/upgrade detection, storage cleanup *recommendations* (never auto-delete), subtitle/audio-track audits, quality-profile compliance reports, per-user watch stats, plugin interface for other app stacks (generalizes it beyond media).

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
| 6+ | Observability, family roles/Jellyseerr, then approved remediation |

## 12. Open questions / decisions to make

1. Does the Ultra.cc external URL accept API-key calls from your PC, or do we need a tunnel/on-box deployment? (Answered by §4.6.)
2. Does Ultra.cc allow long-running custom processes on your plan? (Check their docs/support.)
3. Is Jellyseerr/Seerr already installed or available as an app?
4. Which family members actually need an interface, and on what devices (phones, TVs, laptops)?
5. Which OpenAI model do you want to start evaluating? Configure it by name rather than hard-coding it, and verify availability when implementing.
6. Should family access initially be restricted to read-only status questions, with requests still submitted through Jellyseerr?

## 13. Immediate next steps

1. Install Go, Docker Desktop, `gh`, golangci-lint, go-task, gitleaks (§4.2).
2. Gather credentials into a local `.env` (§4.4) and run the smoke tests (§4.6).
3. Report back which services were reachable — then scaffold the Go module, CI, `check` command, and first read-only agent tool.
