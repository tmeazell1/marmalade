# 2. The model only selects registered tools

Date: 2026-12

## Context

Titles, filenames, and service messages are untrusted and may contain text that
tries to instruct the model. Service credentials are effectively admin access.

## Decision

The model can only request tools from a fixed registry. Go code checks the
role, argument schema, size limits, and call limits, redacts secrets, and bounds
results. The model never receives credentials and cannot call arbitrary URLs or
run commands. Monitors and reconciliation are deterministic and do not use the
model.

## Consequences

New capabilities require new typed tools. Prompt instructions are guidance
only; permissions are enforced in code. Model answers can still be wrong.
