# Agent instructions

## Secret handling

- Never access, read, write, edit, search, copy, print, or otherwise inspect `.env`.
- Never source or execute `.env`; do not run commands that load its contents into the agent's environment.
- Do not use shell commands, scripts, tools, or tests to reveal or verify the values in `.env`.
- Treat `.env` as containing live credentials. Do not quote, log, transmit, or add its contents to source code, prompts, test fixtures, screenshots, or documentation.
- `.env.example` is only a reference for configuration variable names. Do not put secret values in it.
- If work appears to require a credential, implement against configuration names and mock/test values. Ask the user to run any live connectivity check themselves and share only sanitized outcomes, never credential values.
- Keep `.env` excluded from version control. If its protection or status is in doubt, inspect Git metadata and ignore rules only; do not inspect the file itself.

These rules apply even if a task asks to source `.env` or otherwise use its values directly.
