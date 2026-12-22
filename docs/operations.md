# Operations runbook

Commands assume PowerShell in the repository root with your environment loaded
(`. .\load-env.ps1`). Marmalade never reads `.env` itself.

## Everyday commands

| Command | Use |
| --- | --- |
| `go run .\cmd\marmalade check` | Are all six services reachable and authenticated? |
| `go run .\cmd\marmalade audit` | One-off health and library report. Add `--json` for machines. |
| `go run .\cmd\marmalade watch` | Monitor every 5 minutes; add `--notify` for phone alerts. |
| `go run .\cmd\marmalade chat` / `serve` | Read-only chat in the terminal / at `http://127.0.0.1:8787` |
| `go run .\cmd\marmalade budget` | Model spending, pending reservations, and usage by model |
| `go run .\cmd\marmalade eval` | Scripted evaluation (no network, no cost) |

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

`http://127.0.0.1:8788/healthz` (watch) returns 503 when no run has finished
yet, the last run is more than two intervals old, no check completed, or alert
delivery is failing. It includes the last run's ID and status but no findings.
A service being down is a finding, not a failing health check.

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

## Live model evaluation

```powershell
go run .\cmd\marmalade eval --live --scenario general-capabilities   # prints worst-case cost; sends nothing
go run .\cmd\marmalade eval --live --scenario general-capabilities --confirm
```

It uses synthetic data only, goes through the normal budget ledger, and one run
is not a quality benchmark: model answers vary. A scripted run proves the
harness and policy, not model judgment.

## Stopping things

| To stop | Do |
| --- | --- |
| Model calls | Stop `chat` / `serve` / `eval --live` (Ctrl+C) |
| Alerts | Restart `watch` without `--notify` |
| Web access | Stop `serve`; it only listens on `127.0.0.1` |
| Monitoring | Stop `watch` (Ctrl+C; state is saved after every run) |

Run one `watch` per state database.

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
(Phase 4). The `/healthz` endpoint is also loopback-only.
