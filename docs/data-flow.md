# Data flow and privacy

This describes what Marmalade stores, logs, and sends, as implemented today.
The loopback chat can send a confirmed series addition to Sonarr and may create
a requester tag; other ordinary chat tools read media services. The household
handler can be configured for an HTTPS reverse proxy, but the live Ultra route
is unverified and remote access is not approved.

## What leaves your machine

| Destination | Data | When | Notes |
| --- | --- | --- | --- |
| Your media services | API requests with your credentials | `check`, `audit`, `watch`, and chat tool calls | Mostly reads; qBittorrent login and confirmed, enabled Sonarr actions use writes. See [operations.md](operations.md). |
| OpenAI | System prompt, your messages, up to the last 8 turns (120 KB), tool definitions, and tool results | Each chat model request, and `eval --live` | Tool results are bounded (32 KB each) and have configured secrets redacted. Titles, filenames, paths, and service messages are **not** anonymized. |
| ntfy | Counts, severity, service name, and problem type only | `watch --notify`, `watch --test-notification` | No titles, paths, or details. Your topic name acts as the secret: use a long random one. |

Notification event kind, severity, and service are validated before sending; an
invalid value fails delivery instead of sending untrusted metadata.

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

The in-development household account commands also store salted bcrypt password
hashes, account names, status, and credential versions in `state.sqlite`.
The generated password is shown once by the command and is not stored in
plaintext. They are used by the experimental household server, not the admin
server. Every sensitive household API operation requires a valid server-side
account session, including on direct loopback requests; proxy authentication
and proxy or source-address headers are not treated as identity. Login and
authenticated state-changing requests have separate CSRF checks. In configured
proxy mode the session cookie is Secure, HttpOnly, SameSite=Strict, and scoped
to the household base path. That server stores its own per-account chat
exchanges when history is enabled, plus per-account daily message counts
retained for seven days. After sign-in, up to eight recent saved exchanges are
restored to that account's model context and sent on subsequent chat requests;
deleting history clears that account's saved and in-memory conversation.
Protect the database and backups accordingly. Owner account-management
commands append persistent audit events containing the action, account name where applicable, actor
`owner-cli`, and timestamp; they do not contain passwords. The owner or anyone
with database access can read stored chats; the application does not provide
an owner history browser.
Deleting a conversation does not remove older backups or data already sent to
the model provider.
Its family tools send matched series, movie and episode titles to the model
without service IDs or paths. Series queue results use matched series titles
rather than release filenames or download IDs. A listing or reported file is
not proof that it is playable.

When `ULTRA_API_URL` is set, Marmalade sends its token to that endpoint on your
server and receives the storage quota figures; nothing about media or users is
sent to it. If you ask about available space, those figures are sent to the
model as a tool result.

When `MARMALADE_HOUSEHOLD_NAMES` is set, the chosen name is stored as an
`added-by-<name>` label in the approval audit in `state.sqlite` (kept
indefinitely) and sent to Sonarr as a series tag. The name list is not part of
model prompts, though a later Sonarr read could expose a tag label.

Findings and chat history can contain media titles and paths. Configured
secrets are redacted before saving; other private text is not detected.
If a history save or retention cleanup fails, the chat reports an error even
when an answer is available; the exchange may not have been saved.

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
a fixed tool name, outcome, duration, and random turn/tool IDs. Command and
watch-run JSON events include outcomes and durations; watch events also include
counts and a bounded failure stage. Notification-delivery events include only a
bounded destination and outcome. These structured events omit prompts, answers,
tool arguments, titles, paths, and provider response bodies. Other diagnostic
messages remain plain text and may include sensitive error details. Filesystem
path errors reported by commands omit the path; SQLite diagnostics report a
numeric error code instead of database-supplied text. Unknown configuration
keys and invalid command-option values are not echoed. Command
output and console notifications can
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
and bounded command, service, tool, and outcome attributes. Relevant spans also
carry the random command/run/turn/model/tool correlation IDs from logs or
records; these are distinct from trace/span IDs. Other stderr output is
not restricted to this span allowlist, so protect any captured log file.

## Controls

- Stop sending data to OpenAI: do not run `chat`, `serve`, or `eval --live`.
- Stop notifications: omit `--notify`.
- Stop metrics: omit `--metrics` from `watch` and `--metrics-addr` from `serve`.
- Stop traces: omit `--trace`.
- Stop saving chat: set `MARMALADE_HISTORY_DAYS=0` (also deletes saved history).
- Delete everything local: stop Marmalade, then see [operations.md](operations.md).
