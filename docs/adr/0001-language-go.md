# 1. Use Go

Date: 2026-12

## Context

Marmalade talks to several HTTP APIs, runs a long-lived monitor, and may later
run directly on a shared media host where installing runtimes is limited.

## Decision

Write the application in Go, using the standard library for HTTP, the web UI,
and concurrency. Use a pure-Go SQLite driver so no C toolchain is needed.

## Consequences

A single static binary simplifies deployment. Python stays an option for
separate evaluation tooling. Service clients are hand-written and typed.
