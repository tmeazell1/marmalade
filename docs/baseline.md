# Read-only baseline

Procedure for recording a baseline of your real stack **without** putting
private data in the repository. Marmalade cannot take this for you, because it
must never read your `.env`. Run these yourself in a terminal where your
environment is loaded, and record only the sanitized values below.

## Measure

Run each command three times:

```powershell
1..3 | ForEach-Object { (Measure-Command { go run .\cmd\marmalade check | Out-Host }).TotalSeconds }
1..3 | ForEach-Object { (Measure-Command { go run .\cmd\marmalade audit | Out-Host }).TotalSeconds }
```

`Out-Host` displays each command's output while timing it, so you can count
failures; the audit output may be private. Use a built binary
(`go build -o marmalade.exe .\cmd\marmalade`, then replace
`go run .\cmd\marmalade` with `.\marmalade.exe`) to exclude compile time.
For a simple sampled service error rate, count the `FAILED` service lines
across the three `check` runs and divide by 18 (six services per run). Record
the numerator and denominator; this is a small sample, not a long-term rate.

Run `go run .\cmd\marmalade audit` once more and use its summary lines:
`Audit status`, `Findings`, `Incomplete check reports`, `Services retried`,
and `Services with timeouts`. Record only the counts, status, integrity
percentage, and service names. The full report can contain private titles and
paths, so do not share or commit it.

`Findings` counts reported findings, not distinct media items. The incomplete
count is the number of error entries from checks and reconciliation, not a
count of distinct scopes or checks skipped after a prerequisite failed. A
complete audit has zero incomplete reports but can still have findings.
Retries and timeouts are observed HTTP events during that audit: a service can
appear even if a later attempt succeeded. `none observed` is not a guarantee of
future reliability; timeouts or retries from a separate `check` run are not
included.

Alternatively, `audit --json` exposes `status`, `finding_count`,
`incomplete_check_reports`, `retried_services`, `timed_out_services`, and
`integrity.percent`; the existing `findings` and `errors` arrays contain
details and may be private.

## Record (sanitized)

Copy this table into a note or commit it **only** with these generic values:

| Item | Value |
| --- | --- |
| Date | |
| Marmalade version (commit) | |
| `check` wall time (s), median of 3 | |
| `check` failed service probes / total probes | / 18 |
| `audit` wall time (s), median of 3 | |
| `audit` status | complete / partial / timeout / failed |
| Incomplete check reports | count only |
| Findings | count only |
| Library integrity % | |
| Services retried / with timeouts (audit) | names of services only |

Do **not** record titles, paths, hostnames, URLs, topic names, IDs, or raw
output. A baseline is a reference for noticing regressions, not an inventory.

## Representative investigation

Ask `chat` one question you know the answer to (for example, whether a specific
title's season exists) and note only: which tools were called, whether the
answer matched what you know, and the elapsed time. Leave out the title. To
measure a web-chat turn, start this timer in PowerShell just before submitting
the question, then stop it when the answer finishes:

```powershell
$timer = [System.Diagnostics.Stopwatch]::StartNew()
# Submit the question and wait for the answer.
$timer.Stop()
$timer.Elapsed.TotalSeconds
```
