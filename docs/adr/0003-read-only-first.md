# 3. Read-only first

Date: 2026-12

## Context

A wrong diagnosis is recoverable; a wrong deletion or re-download may not be.

## Decision

Phase 1 clients only read from media services (qBittorrent's login POST is the
one exception). Writes wait for a later phase with approval, dry runs,
verification, and an audit log. The web UI stays on loopback until it has TLS
and per-user roles.

## Consequences

Marmalade can report problems but not fix them yet. Manual fix instructions are
allowed; claims that something was changed are not.
