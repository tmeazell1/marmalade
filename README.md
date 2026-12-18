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

## Agent tools (in development)

The read-only registry provides service health, download queues, failed
downloads, missing episodes, disk status, ID-based library comparison, indexer
status, and episode listings. Calls are restricted to the admin role and
return bounded, timestamped results with pagination or scan-completeness
information. Configured credentials are redacted; service titles and other
operational details can still be private and require care.

The bounded agent loop and OpenAI adapter are tested with fakes only. The
adapter requires a durable, fail-closed budget implementation, which is not
implemented yet, and no chat command is wired up. Do not enable live model
calls until budget enforcement, model configuration, and data-sharing choices
are in place. Model output may still be incorrect and must be checked against
its sources.

Run local validation with `go vet ./...` and `go test ./...`.