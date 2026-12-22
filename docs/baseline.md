# Read-only baseline

Procedure for recording a baseline of your real stack **without** putting
private data in the repository. Marmalade cannot take this for you, because it
must never read your `.env`. Run these yourself in a terminal where your
environment is loaded, and record only the sanitized values below.

## Measure

Run each command three times:

```powershell
1..3 | ForEach-Object { (Measure-Command { go run .\cmd\marmalade check } ).TotalSeconds }
1..3 | ForEach-Object { (Measure-Command { go run .\cmd\marmalade audit } ).TotalSeconds }
```

Use a built binary (`go build -o marmalade.exe .\cmd\marmalade`) to exclude compile time.

Then run `audit --json` once and note only: the `status` value, the number of
entries in `errors`, the number of `findings`, and `integrity.percent`.

## Record (sanitized)

Copy this table into a note or commit it **only** with these generic values:

| Item | Value |
| --- | --- |
| Date | |
| Marmalade version (commit) | |
| `check` wall time (s), median of 3 | |
| `audit` wall time (s), median of 3 | |
| `audit` status | complete / partial / timeout / failed |
| Incomplete checks | count only |
| Findings | count only |
| Library integrity % | |
| Services needing retries or timeouts | names of services only |

Do **not** record titles, paths, hostnames, URLs, topic names, IDs, or raw
output. A baseline is a reference for noticing regressions, not an inventory.

## Representative investigation

Ask `chat` one question you know the answer to (for example, whether a specific
title's season exists) and note only: which tools were called, whether the
answer matched what you know, and the elapsed time. Leave out the title.
