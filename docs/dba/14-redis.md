# 14 · Redis / Valkey (Phase 10 · KeyFold Pro)

Dependency: `github.com/redis/go-redis/v9` (pure Go, zero CGO). Primary support targets **Redis 6.0–7.4+** and **Valkey 7.2–8.0+** across **Standalone**, **Sentinel**, and **Cluster** topologies; Redis 5.x is supported with automatic `KEEPTTL` and `ACL` fallbacks.

## 0. Version & Feature Thresholds

| Feature | Minimum Version | Fallback / Behavior Below Threshold |
| :--- | :--- | :--- |
| `UNLINK` (async non-blocking delete) | 4.0 | Fall back to `DEL` only on explicit legacy override; prefer `UNLINK` everywhere |
| `STREAM` (`XADD`, `XRANGE`, `XINFO GROUPS`) | 5.0 | — |
| `SET ... KEEPTTL` | 6.0 | Read `PTTL <key>` and emit `SET "<key>" "<val>" PX <pttl>` (or plain `SET` if `pttl < 0`) |
| `SCAN ... TYPE <type>` server-side filter | 6.0 | Run plain `SCAN` and pipeline `TYPE` in batches |
| `ACL LIST` / `ACL WHOAMI` / `AUTH user pass` | 6.0 | Legacy `AUTH <password>`; `internals.security` marks `ACL` as `none` |
| `listpack` compact encodings (`hash-max-listpack-*`) | 7.0 | Compare against `*-max-ziplist-*` config keys on 5.x–6.x |
| `EVAL_RO` / `FCALL_RO` (read-only scripts) | 7.0 | Disallow `EVAL`/`FCALL` on read-only connections |
| `CLUSTER SHARDS` | 7.0 | Fall back to `CLUSTER SLOTS` + `CLUSTER NODES` |
| Redis Stack `ReJSON-RL` (`JSON.GET`, `JSON.SET`) | Module | Detected via `TYPE` returning `ReJSON-RL` / `COMMAND INFO JSON.GET` |

---

## 1. Topologies, Sub-Pools, and SSH Tunneling

- **Unified Client**: `RedisDriver` wraps `redis.UniversalClient` (`Standalone` single host, `Sentinel` via `MasterName` + sentinel addrs, `Cluster` via seed addrs).
- **Per-DB Lazy Sub-Pools (`SELECT` Race Prevention)**:
  - Redis `SELECT <db>` mutates per-socket state; sharing one pool across tabs bound to `db0` and `db3` causes cross-DB races.
  - `driver.Manager` reuses `driverPoolKey(connID, DialectRedis, dbName)` (`connID + "\x00" + dbN`) in Standalone and Sentinel modes so each accessed logical DB gets its own isolated lightweight `*redis.Client` sub-pool (evicted after 15 minutes of idle time), sharing one `SSHTunnel`.
  - Cluster mode pins `db0` (Redis Cluster does not support multiple logical DBs).
- **SSH Tunneling & NAT Mapping**:
  - `SSHTunnel.DialContext` is injected into `UniversalOptions.Dialer` so Sentinel-discovered primaries/replicas and Cluster shard endpoints (`CLUSTER SHARDS`) tunnel automatically over the same SSH bastion connection.
  - Optional `RedisConfig.AddrMap` (`internalHost:port -> mappedHost:port`) rewrites announced private/Docker addresses before dialing.
- **Read-Only Routing & Proxy Resilience**:
  - `PROD` read-only connections default `ReadFromReplica = true` (`RouteRandomly` / `RouteByLatency` + `READONLY` on Cluster/Sentinel replicas).
  - Managed cloud services (AWS ElastiCache, Aliyun Tair) and proxies (Twemproxy, Codis) may restrict `INFO`, `CONFIG`, `ACL`, `CLIENT LIST`, or `LATENCY`. `Ping()` requires only `PING` to succeed; `Capabilities()` probes each diagnostic command individually with a short timeout and degrades cleanly to `partial` or `none` without failing connection setup.

---

## 2. KeyFold Catalog Sync, Drift Suppression, and Rule Pack v2 `keys:`

### 2.1 Bounded Adaptive `SCAN` Sampling
- Redis instances frequently hold tens of millions of ephemeral keys. `SyncCatalog` NEVER runs `KEYS *` and NEVER exhaustively enumerates the full keyspace.
- Instead, `ListTables` executes a **bounded `SCAN`** up to `ScanSampleBudget` (default `10,000` keys total, distributed evenly across master shards in Cluster mode, `COUNT 500` per iteration).
- `table_catalog` stores the **folded Logical Key Groups** plus capped representative sample names to support `< 10 ms` `Ctrl+P` Quick Open search.
- Expanding any group or prefix in the Object Explorer (`ListGroupShards`) always executes a **live `SCAN MATCH <glob> COUNT 500` cursor** rather than trusting cached ephemeral keys.

### 2.2 `CheckCatalogDrift` Suppression
- Because `DBSIZE` fluctuates continuously from writes and TTL expirations, comparing `DBSIZE` against the bounded sample count would cause perpetual drift banners.
- For `DialectRedis`, `CatalogFingerprint` returns a stable structural digest (`NeverSynced` triggers the initial prompt; live `DBSIZE` is shown as informational metadata on the DB node rather than triggering catalog drift alerts). Users can trigger a fresh pattern sample at any time via **Re-sample Key Patterns**.

### 2.3 Rule Pack v2 `keys:` Section & Cluster `{{hash_tag}}`
- `sharding.RulePack` extends v2 YAML alongside `tables:` and `collections:` with a `keys:` section:

```yaml
version: 2
name: prod-redis-keypack
keys:
  user_profile: "user:{user_id}:profile"
  cart_items:   "cart:{{user_id}}:items"
  rate_limit:   "rl:{api}:{ts:yyyyMMddHHmm}"
```

- **Delimiter-Aware Segment Regex**: Under `keys:`, plain `{param}` compiles to `[^:]+` (or `[^<KeySeparators>]+` from connection config) rather than SQL's `[^_]+`, preventing greedy cross-colon matches (`user:1:order:2:profile`).
- **Cluster Hash Tag Syntax `{{expr}}`**: Double braces render outer literal `{...}` in the physical key (`cart:{10086}:items`), match `\{...\}` in regex, and designate `expr` as the `CRC16` Hash Tag input (`CRC16("10086") % 16384`).
- **Glob Compiler `Rule.ToRedisMatchGlob()`**: Translates template AST segments into Redis `SCAN MATCH` globs (fixed-width `\d{N}` / date tokens → `?` repetitions such as `????????`; variable segments → `*`), followed by Go-side exact regex post-filtering.

### 2.4 Heuristic Token Folder
- Keys not matched by an explicit `keys:` rule are split by `KeySeparators` (default `":"`, `"/"`, `"."`) and normalized into logical patterns:
  - Pure integers (`10086`), UUIDs/ULIDs, `yyyyMMdd` dates, and hex strings (`>= 16` hex chars) collapse to `*` (e.g., `order:9817234:lock` → `order:*:lock`).

---

## 3. `redisql` Execution, Cursors, and Binary-Safe Lossless Round-Trip

### 3.1 Script Parsing & Execution
- `internal/redisql/parser.go` parses `redis-cli` script lines: double-quoted strings with `\xHH` / `\n` / `\r` / `\t` / `\"` / `\\` escapes, single-quoted literal strings, `#` / `--` line comments, trailing `\` line continuations, and `@logical_key` template expansion.
- `internal/redisql/runner.go` dispatches commands, maps values into `executor.ResultSet` + `CellEnvelope`, and streams `.jsonl` / `.redis` exports.

### 3.2 Opaque 64-Bit `RedisCursor` Strings
- Redis `dictScan` uses bit-reversed `uint64` cursors whose MSB is set early (`>= 2^63`, exceeding JS `Number.MAX_SAFE_INTEGER = 2^53 - 1`).
- `executor.KeysetCursor.RedisCursor` stores `[]ShardCursor{NodeAddr, CursorDecStr}` as an opaque serialized JSON string where every cursor is a decimal string. The frontend passes `backendCursor` verbatim without numeric conversion.

### 3.3 Binary-Safe `CellEnvelope` & Type Mapping
- Every key name, hash field, set/list/zset member, and string value is checked with `utf8.Valid` and control-character inspection.
- Non-UTF-8 or binary payloads (Protobuf, Java serialization, gzip, raw UUID bytes) are wrapped in `CellEnvelope{K: CellBinary, V: hexEscapedStr, Raw: "bytes", M: {"base64": b64, "byteLen": n}}` and emitted as `"\xHH..."` literals in `setgen.go` for lossless byte-for-byte round-tripping.

| Redis Structure | Grid Columns (Cursor-Paged) | Safe Write-Back (`setgen.go`) |
| :--- | :--- | :--- |
| Key Scan (`SCAN`) | `key` (PK), `type`, `ttl` (`PTTL`), `bytes`, `encoding`, `slot` | `EXPIRE "<k>" <sec>`, `PERSIST "<k>"`, `UNLINK "<k>"` |
| `string` | `key` (PK), `value` (`CellJSON`/`CellInt`/`CellBinary`/`CellString`), `pttl`, `bytes` | `SET "<k>" "<v>" KEEPTTL` (6.0+) / `PX <pttl>` (<6.0) |
| `hash` | `field` (PK), `value`, `bytes` (`HSCAN`) | `HSET "<k>" "<field>" "<v>"` / `HDEL "<k>" "<field>"` |
| `list` | `index` (PK), `value` (`LRANGE`) | `LSET "<k>" <idx> "<v>"` (annotated for head/tail index shift) |
| `set` | `member` (PK) (`SSCAN`) | `MULTI` / `SADD` / `SREM` / `EXEC` |
| `zset` | `rank`, `member` (PK), `score` (`CellFloat`) (`ZSCAN`/`ZRANGE WITHSCORES`) | `ZADD "<k>" <score> "<member>"` / `ZREM` |
| `stream` | `id` (PK), flattened fields + `XINFO GROUPS` / `XPENDING` sub-panel | `XADD`, `XDEL`, `XACK` |
| `ReJSON-RL` | `key` / JSON path rows (`CellJSON`) | `JSON.SET "<k>" "$.path" '<json>'` |
| `Geo` / `Bitmap` | `member`, `lon`, `lat` (`CellGeometry`) / bit offset (`CellBits`) | `GEOADD` / `SETBIT` |

- **Preflight Optimistic Digest Guard**: Single-key edits executed via `ChangePlan` record the pre-edit value SHA-256 digest and re-verify it in Go immediately before writing (without requiring server `@scripting` Lua permissions).

### 3.4 Static Complexity & Cluster Slot `Explain`
- `internal/redisql/explain.go` builds a unified `executor.PlanResult`:
  - Time complexity badge (`O(1)`, `O(log N)`, `O(N)`) and memory/blocking risk diagnostics.
  - Extracted keys → `CRC16` Hash Slot(s) (`0–16383`) → owning Cluster shard node(s).
  - Multi-key `CROSSSLOT` preflight error if keys in one command map to different slots on a Cluster connection.

---

## 4. Safety Guardrails, Cancellation, and Redaction

- **Read-Only Allowlist (`internal/redisql/guard.go`)**: Allows `@read` commands, diagnostic commands (`INFO`, `SCAN`, `SLOWLOG GET`, `CLIENT LIST`, `CONFIG GET`, `CLUSTER INFO/NODES/SHARDS`, `MEMORY USAGE/STATS`, `LATENCY LATEST`, `ACL LIST/WHOAMI`), `EVAL_RO` / `FCALL_RO`, and read-only module commands (`JSON.GET`, `JSON.TYPE`, `FT.SEARCH`, `FT.INFO`, `FT._LIST`, `TS.GET`, `TS.RANGE`, `TS.INFO`, `BF.EXISTS`, `BF.INFO`).
- **Streaming & Blocking Command Interception**: Rejects `SUBSCRIBE`, `PSUBSCRIBE`, `SSUBSCRIBE`, `MONITOR`, and `BLOCK 0` infinite waits inside the batch query runner with clear error messages.
- **PROD & Large-Collection Guardrails**:
  - `KEYS` is hard-rejected on `PROD` with a 1-click `SCAN 0 MATCH <pattern> COUNT 500` replacement suggestion.
  - `FLUSHDB`, `FLUSHALL`, `SHUTDOWN`, `DEBUG`, `SWAPDB`, and `MIGRATE` are rejected on `PROD` (destructive confirmation elsewhere).
  - Explicit `HGETALL <k>` / `SMEMBERS <k>` / `ZRANGE <k> 0 -1` scripts run an `O(1)` `HLEN` / `SCARD` / `ZCARD` preflight check first and block/warn above `10,000` elements in favor of `HSCAN` / `SSCAN` / `ZSCAN`.
  - Pattern-based mass deletion executes via a cancellable background `Job` (`SCAN` + batched `UNLINK`).
- **Cancellation (`query.cancel = partial`)**: Canceling an in-flight command cancels the Go `ctx` (dropping the dirty socket rather than returning it to the pool); `CLIENT KILL ID` is issued only for pinned blocking wait commands (`BLPOP`, `XREAD BLOCK`, `WAIT`) whose `CLIENT ID` was captured before execution.
- **Audit Redaction (`internal/audit/redact.go`)**: Masks passwords in `AUTH`, `ACL SETUSER ... ><pwd>`, `CONFIG SET requirepass|masterauth`, `MIGRATE ... AUTH|AUTH2`, and `redis://` / `rediss://` URLs with `***`.

---

## 5. DBA War Room Modules (`internal/dba/redis_dba.go`)

1. **Object Inspector & Key Group Profile**:
   - Single Key: `TYPE`, `OBJECT ENCODING`, `MEMORY USAGE SAMPLES 5`, `PTTL`, `OBJECT IDLETIME / FREQ`, `CRC16` slot & shard node, **Encoding Threshold Advisor** (alerts when cardinality crosses `hash-max-listpack-entries`, `set-max-intset-entries`, `zset-max-listpack-entries`, etc.), plus Stream `XINFO GROUPS / CONSUMERS / XPENDING` lag summary.
   - Logical Key Group Profile (`redisKeyProfile` Job): samples up to `N` keys via `SCAN MATCH` to compute type distribution drift, **TTL Hygiene (`% expiring` vs `% immortal TTL=-1` leaks)**, memory percentiles (`p50`, `p95`, `max`), and Cluster slot skew.
2. **Capacity v2 & Throttled BigKey Scanner**:
   - 4 KPI Cards: `Used Memory / maxmemory` & eviction policy alert, `mem_fragmentation_ratio` + `MEMORY STATS` breakdown, cache hit ratio + `evicted_keys`, RDB/AOF status + `latest_fork_usec`.
   - Cluster Per-Master Memory & Key Skew (`max / median`).
   - Throttled `redisBigKeyScan` Job (`<= 5,000 keys/s`, replica-preferred): bounded Top-50 min-heaps by bytes and cardinality + TTL histogram, outputting a reviewable `UNLINK` `ChangePlan`.
3. **Monitor (`CLIENT LIST`, `SLOWLOG`, `LATENCY`)**:
   - `CLIENT LIST` parses `id`, `addr`, `name`, `user`, `db`, `age`, `idle`, `flags` (`b` blocked, `O` monitor, `S` replica), `omem` (output buffer bytes), and `cmd`. Highlights `omem` hogs and blocked clients; `CLIENT KILL ID` requires confirmation.
   - `SLOWLOG GET` aggregates across Cluster masters and folds physical keys into Logical Key Groups (`HGETALL user:*:profile`); pairs with `LATENCY LATEST` (`fork`, `aof-fsync`, `expire-cycle`).
4. **Internals, Security & Transfer**:
   - `ListSettings`: `CONFIG GET *` with unit normalization for Settings Diff (degrades gracefully on managed clouds).
   - `ReplicationReport`: `INFO replication` byte-offset lag + backlog window + Cluster 16,384 slot coverage & shard topology.
   - `PrivilegeMatrix`: Redis 6+ `ACL LIST` audit flagging `default` `nopass`, `+@all` / `+@dangerous`, `~*`, and `protected-mode no`.
   - `RunHealthCheck`: 6 checks (`memory_eviction`, `fragmentation`, `persistence_fork`, `replication_backlog`, `cluster_slots`, `slowlog_on`).
   - `TransferView`: Streaming `.jsonl` / `.redis` export & Dry-Run import + `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli --rdb` CLI command generator.
