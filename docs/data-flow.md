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
| `budget.sqlite` | One row per model request: UTC month, model, reserved or settled estimate, provider-reported token counts, settlement source, timestamps | Kept indefinitely: it is the spending record |
| `state.sqlite` (+ `-wal`, `-shm`) | Open and resolved findings (titles, details), watch runs (run ID, status, error summaries), stall-detection samples, saved chat questions, answers and tool summaries | Resolved findings and runs 30 days, samples 7 days, chat `MARMALADE_HISTORY_DAYS` (default 30; `0` saves nothing and deletes saved history) |

Findings and chat history can contain media titles and paths. Configured
secrets are redacted before saving; other private text is not detected.

Not stored: API keys, passwords, the OpenAI key, `MARMALADE_WEB_PASSWORD`
(sessions are in memory only), raw tool results, or prompts sent to OpenAI.

## What is logged

Logs go to the terminal (stderr) only. They contain service names, request
methods and status codes, run IDs, check failure summaries (secrets redacted),
and notification or budget errors. They never contain request URLs, headers,
credentials, prompts, model output, or raw service responses.

Correlation IDs (run, turn, model request, tool call) are random and
identify no person or media. They appear in logs, in saved run records, and
in the tool summaries chat shows; they are not metric labels.

## Controls

- Stop sending data to OpenAI: do not run `chat`, `serve`, or `eval --live`.
- Stop notifications: omit `--notify`.
- Stop saving chat: set `MARMALADE_HISTORY_DAYS=0` (also deletes saved history).
- Delete everything local: stop Marmalade, then see [operations.md](operations.md).
