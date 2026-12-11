# Security Policy

## Supported Versions

| Version | Supported |
| :--- | :--- |
| `v0.1.x` / `main` | Yes |

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues.

Instead, please report them privately via [GitHub Security Advisories](https://github.com/haloka/TableFold/security/advisories/new) on `haloka/TableFold`.

Include as much detail as possible:
- Affected component (Desktop app, `cmd/server`, specific database driver, sharding `goja` sandbox, or vault)
- Reproduction steps or proof of concept
- Potential impact and any suggested remediation

We will acknowledge receipt promptly and coordinate a fix before public disclosure.

---

## Security Architecture Overview

TableFold is engineered for production DBA workflows with defense-in-depth guardrails:

1. **Dual-Layer Read-Only Enforcement**:
   - **Session Level**: Read-only connections execute `SET SESSION TRANSACTION READ ONLY` (MySQL), `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY` (PostgreSQL), `mode=ro` / `immutable=1` (SQLite), command allowlisting + `secondaryPreferred` read preference (MongoDB), or `READONLY` + `@read` command allowlist (Redis / Valkey).
   - **Lexical Guardrail**: Top-level unbounded writes (`UPDATE`/`DELETE` without top-level `WHERE`, MongoDB `updateMany`/`deleteMany` with an empty filter, and Redis `KEYS *`/`FLUSHDB`/`FLUSHALL`/`SHUTDOWN`/`SUBSCRIBE`/`MONITOR`/`BLOCK 0`) are blocked on `PROD` connections before reaching the driver.
2. **Non-Silent Mutations & `ChangePlan` Confirmation**:
   - Double-clicking grid cells or documents generates reviewable `UPDATE` / `updateOne($set)` / `SET ... KEEPTTL` / `HSET` / `ZADD` statements rather than mutating records silently in place.
   - High-risk and destructive DDL/DCL/maintenance operations produce a `ChangePlan` with lock-cost inspection, risk classification, and environment-tiered confirmation (connection name / object name typing on `PROD`).
3. **Credential Protection**:
   - Desktop mode stores database and SSH secrets in the native OS keyring (macOS Keychain / Windows Credential Manager / Linux Secret Service) via `go-keyring`.
   - Headless/server mode or keyring-unavailable environments fall back to an **Argon2id + AES-256-GCM** encrypted local vault.
4. **Headless Bastion Server Hardening**:
   - Listening on non-loopback addresses in `cmd/server` automatically enforces token authentication (`TABLEFOLD_AUTH_TOKEN` / `-token`, generating a random cryptographic token if unset).
   - External CLI workflows (`gh-ost`, `pt-online-schema-change`, `mysqldump`, `pg_dump`, `mongodump`, `redis-cli --rdb`) generate copyable commands with `--ask-pass` / env var placeholders (`REDISCLI_AUTH`, etc.) in headless mode rather than executing OS shells remotely.
5. **Sandboxed Custom Routing Scripts**:
   - Custom JS sharding rules execute inside an isolated `goja` VM with a strict 200ms execution timeout and no filesystem or network access.
6. **Audit Log Secret Redaction**:
   - Query history and local SQLite `audit_log` automatically redact passwords and connection-string credentials (`IDENTIFIED BY '***'`, `PASSWORD '***'`, `pwd: '***'`, Redis `AUTH`/`ACL SETUSER >***`/`CONFIG SET requirepass|masterauth`/`MIGRATE ... AUTH`, and URI passwords including `redis://`/`rediss://`) via `internal/audit`.
