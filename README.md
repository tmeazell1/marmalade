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

Run local validation with `go vet ./...` and `go test ./...`.