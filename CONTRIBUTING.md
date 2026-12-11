# Contributing to TableFold

Thank you for considering contributing to **TableFold**! Whether you are fixing a bug, adding a database engine diagnostic, improving sharding template inference, or refining the UI, we welcome your pull requests.

## Prerequisites

- **Go**: `1.26+` (pure Go; zero CGO required)
- **Node.js**: `22+` and `npm`
- **Wails v3 CLI** (optional, required only for desktop shell builds):
  ```bash
  go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
  ```
- **Docker** (optional, for running local MySQL 8.4, PostgreSQL 16, MongoDB 7.0, and Redis 7.4 test containers)

## Development Workflows

### 1. Frontend-Only Demo Mode (Fastest UI Iteration)

TableFold includes an interactive built-in Demo Mode whenever no saved connections exist:

```bash
cd frontend
npm install
npm run dev
```

Open `http://localhost:5173` in your browser.

### 2. Headless Web / Bastion Server Mode

```bash
cd frontend && npm ci && npm run build && cd ..
go run ./cmd/server -addr 127.0.0.1:8080
```

Open `http://localhost:8080` in your browser.

### 3. Desktop Mode (Wails v3)

```bash
wails3 dev
```

### 4. Local Multi-Engine Dev Containers & 60k-Table Seeder

```bash
docker compose -f docker-compose.dev.yml up -d

# Seed thousands of sharded tables into local MySQL 8.4 or PostgreSQL 16
go run ./scripts/bench-seed \
  --dialect mysql \
  --dsn "root:tablefold_dev@tcp(127.0.0.1:13306)/app_core" \
  --tables 6000
```

## Running Tests & Verification

Before opening a pull request, verify both the Go backend and TypeScript frontend:

```bash
# Run all Go unit & integration tests
go test -v ./...

# Run frontend TypeScript unit tests (i18n & SQL/command completion)
node --experimental-strip-types --test frontend/tests/i18n.test.ts frontend/tests/sql-completion.test.ts

# Type-check and build production frontend assets
cd frontend && npm run build
```

## Project Layout

```text
├── cmd/server/           # Headless HTTP/WebSocket bastion server
├── internal/
│   ├── app/              # Wails & HTTP service layer
│   ├── audit/            # Secret redaction & audit export
│   ├── creds/            # OS Keyring + Argon2id/AES-256-GCM encrypted vault
│   ├── dba/              # Multi-engine DBA diagnostics, ChangePlan, diff, backup/restore
│   ├── driver/           # EngineDriver abstraction (MySQL, PostgreSQL, SQLite, MongoDB, Redis, SSH)
│   ├── executor/         # Guarded SQL execution, keyset pagination, fan-out, streaming export
│   ├── i18n/             # Backend localization catalogs & locale context (en, zh-CN)
│   ├── jobs/             # Cancellable background job manager
│   ├── metadata/         # Prefix folding & logical table grouper
│   ├── mongoql/          # MQL subset parser, safety guard, Pipeline Studio, $set generator
│   ├── monitor/          # Sessions, lock blocking tree, Top SQL digest delta
│   ├── redisql/          # Redis/Valkey command parser, guards, KEEPTTL write-back, BigKey/TTL jobs
│   ├── sharding/         # v1/v2 YAML rule packs (tables/collections/keys), template compiler, goja router
│   ├── stats/            # On-demand capacity snapshots & skew analyzer
│   └── store/            # Local pure-Go SQLite cache, FTS5 catalog, audit log
├── frontend/             # React + TypeScript + CodeMirror 6 + TanStack Virtual UI
├── scripts/              # bench-seed and import-rules CLI utilities
└── docs/                 # Architecture, sharding rule manual, and DBA specs
```

## Coding & Safety Guidelines

1. **Zero CGO**: Do not introduce C-dependent libraries; keep cross-platform builds pure Go.
2. **Scale-First**: Never issue unbounded `SELECT COUNT(*)` or heavy `INFORMATION_SCHEMA` full-table scans on connect.
3. **No Silent Writes**: All mutations must go through explicit SQL/MQL generation, `ChangePlan` confirmation, and lexical safety guards.
4. **Sanitized Fixtures**: Never commit real credentials, internal company hostnames/IPs, or production business data in tests, demo data, or docs. Use RFC 5737 documentation IPs (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`).

## License

By contributing to TableFold, you agree that your contributions will be licensed under the **GNU General Public License v3.0 or later (`GPL-3.0-or-later`)** as specified in [LICENSE](./LICENSE).
