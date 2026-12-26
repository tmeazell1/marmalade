# Data flow and privacy

This describes what Marmalade stores, logs, and sends, as implemented today.
Marmalade is read-only against your media services. Everything below applies
to the loopback prototype; remote or family access is not supported.

## What leaves your machine

| Destination | Data | When | Notes |
| --- | --- | --- | --- |
| Your media services | API requests with your credentials | `check`, `audit`, `watch`, and chat tool calls | Reads only. The one POST is qBittorrent's session login. |
| OpenAI | System prompt, your messages, up to the last 8 turns (120 KB), tool definitions, and tool results | Each chat model request, and `eval --live` | Tool results are bounded (32 KB each) and have configured secrets redacted. Titles, filenames, paths, and service messages are **not** anonymized. |
| ntfy | Counts, severity, service name, and problem type only | `watch --notify`, `watch --test-notification` | No titles, paths, or details. Your topic name acts as the secret: use a long random one. |

Nothing is sent to OpenAI by `check`, `audit`, `watch`, `budget`, or
`eval` (scripted). `eval --live` sends only the synthetic corpus and fixture
data, never your library, credentials, or `.env` contents.

## What is stored locally

Default location: `%APPDATA%\marmalade\` (created with a private directory;
rely on your Windows profile permissions). Never place these files in the repository.

| File | Contents | Retention |
| --- | --- | --- |
| `budget.sqlite` | One row per model request: random request ID, UTC month, model, reserved or settled estimate, provider-reported token counts, settlement source, timestamps | Kept indefinitely: it is the spending record |
| `state.sqlite` (+ `-wal`, `-shm`) | Open and resolved findings (titles, details), watch runs (run ID, status, error summaries), stall-detection samples, saved chat questions, answers and tool summaries | Resolved findings and runs 30 days, samples 7 days, chat `MARMALADE_HISTORY_DAYS` (default 30; `0` saves nothing and deletes saved history) |

Findings and chat history can contain media titles and paths. Configured
secrets are redacted before saving; other private text is not detected.

The application does not intentionally store API keys, passwords, the OpenAI
key, `MARMALADE_WEB_PASSWORD` (sessions are in memory only), or raw tool
results. It does store chat questions and answers when history is enabled;
these are also included in model prompts. Redaction only covers configured
secret values and cannot guarantee removal of other sensitive text.

## What is logged

Diagnostic logs go to the terminal (stderr). Service-request events are JSON
with allowlisted service and method names, outcome, status, attempt, and
duration. Model-request JSON events include a random request ID, outcome,
duration, and provider token counts when available. Tool-call JSON events contain
a fixed tool name, outcome, duration, and random turn/tool IDs. These events omit
prompts, answers, tool arguments, and provider response bodies. Other diagnostic messages remain plain text. These messages contain
run IDs, check failure summaries (configured
secrets redacted), and notification or budget errors. Request logging omits
URLs, headers, and response bodies, but error summaries are not yet restricted
to a privacy-safe allowlist. Command output and console notifications can
contain media titles, paths, questions, and answers. Treat terminal output as
private.

Correlation IDs (run, turn, model request, tool call) are intended to identify
no person or media. Run IDs appear in watch logs and saved runs; turn and tool
IDs appear in tool summaries. Model request IDs appear in model logs and new
budget reservations; older reservations have no ID.

Opt-in watch and chat metrics use separate loopback-only, unauthenticated
listeners. They expose aggregate run, service, tool, model-token, estimated
ledger-charge, finding, and notification measurements with fixed labels, not
item names, paths, URLs, credentials, or IDs. They are process-local and
disabled by default; see [operations.md](operations.md).

Opt-in `--trace` writes local OpenTelemetry span events to stderr; it has no
remote exporter. Spans contain only random trace/span IDs, time and duration,
and bounded command, service, tool, and outcome attributes. Span IDs are not
the existing run/turn/model/tool log correlation IDs. Other stderr output is
not restricted to this span allowlist, so protect any captured log file.

## Controls

- Stop sending data to OpenAI: do not run `chat`, `serve`, or `eval --live`.
- Stop notifications: omit `--notify`.
- Stop metrics: omit `--metrics` from `watch` and `--metrics-addr` from `serve`.
- Stop traces: omit `--trace`.
- Stop saving chat: set `MARMALADE_HISTORY_DAYS=0` (also deletes saved history).
- Delete everything local: stop Marmalade, then see [operations.md](operations.md).
