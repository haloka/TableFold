<p align="center">
  <img src="./docs/assets/logo.png" alt="TableFold Logo" width="96" height="96" />
</p>

<h1 align="center">TableFold</h1>

<p align="center">
  <strong>面向 60,000+ 分表与单表多 GB 数据的原生多数据库 DBA 工作台</strong>
</p>

<p align="center">
  <a href="./README.md">English</a> | 简体中文
</p>

<p align="center">
  <a href="https://github.com/haloka/TableFold/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/haloka/TableFold/ci.yml?branch=main&label=CI" alt="CI" /></a>
  <a href="https://github.com/haloka/TableFold/releases"><img src="https://img.shields.io/github/v/release/haloka/TableFold?display_name=tag&sort=semver" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.26+" />
  <a href="./LICENSE"><img src="https://img.shields.io/github/license/haloka/TableFold" alt="License: GPL-3.0" /></a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/MySQL-4479A1?logo=mysql&logoColor=white" alt="MySQL" />
  <img src="https://img.shields.io/badge/PostgreSQL-4169E1?logo=postgresql&logoColor=white" alt="PostgreSQL" />
  <img src="https://img.shields.io/badge/SQLite-003B57?logo=sqlite&logoColor=white" alt="SQLite" />
  <img src="https://img.shields.io/badge/MongoDB-47A248?logo=mongodb&logoColor=white" alt="MongoDB" />
  <img src="https://img.shields.io/badge/Redis-DC382D?logo=redis&logoColor=white" alt="Redis" />
</p>

<p align="center">
  <img src="./docs/assets/screenshots/01-workbench-sharding.png" alt="TableFold 工作台 — 60,000+ 分表折叠与路由" width="100%" />
</p>

---

## 为什么做 TableFold？

通用数据库客户端通常默认一个库里只有几十到几百张表。当生产环境膨胀到 **60,000+ 按日期/哈希切分的分表** 以及 **多 GB 单表** 时，连接时全量拉取 `INFORMATION_SCHEMA` 行数/字节统计、渲染巨型 DOM 树，或是隐式触发 `SELECT COUNT(*)` 和深分页 `OFFSET`，会同时拖垮客户端与数据库实例。

**TableFold** 是一款轻量级原生桌面端工作台，底层采用 Go 核心引擎（全零 CGO 数据库驱动）与本地 SQLite FTS5 元数据缓存，让超大规模分表检索、分片查询与深度 DBA 诊断始终毫秒级响应且安全可控。

| 维度 | 通用数据库客户端 | TableFold |
| :--- | :--- | :--- |
| **60,000+ 分表启动** | 连接即全量扫描 `INFORMATION_SCHEMA` + 巨型树节点卡死界面 | 两阶段轻量同步表名到本地 SQLite + **FTS5 `< 20ms` 极速搜索** 与自动后缀/规则折叠 |
| **大表数据浏览** | 隐式 `COUNT(*)` 与深分页 `OFFSET` 引发 I/O 飙升 | 默认估算行数（按需手动精确统计）+ **Keyset 游标分页** + 流式读取 |
| **数据修改安全** | 表格内直接编辑易静默提交，存在误改整表风险 | **拒绝静默写入**：双击生成可审查的 `UPDATE` / `$set` / `SET ... KEEPTTL` / `HSET`（主键 → 唯一键 → 手动 `WHERE` 占位符） |
| **分表跨片查询** | 手写几十上百张表的 `UNION ALL` | **分表规则包 v2** YAML 模板 + `@logical_table` 交互式路由栏 + 有界并发池扇出执行 |
| **原生 DBA 诊断深度** | 仅提供通用最小公约数标签页 | 深入各数据库内核（**InnoDB 死锁回放**、**PG XID/膨胀与 `BUFFERS`**、**SQLite `dbstat`/12 步重建**、**Mongo 聚合流水线**、**Redis KeyFold / BigKey / 集群槽位**） |
| **原生桌面交付** | 常依赖较重运行时（JVM/Electron）且安装包偏大 | **轻量原生桌面端**：基于 Wails v3 提供 **macOS (Apple Silicon `.dmg`)** 与 **Windows (`amd64` 安装包及便携 `.zip`)** 独立分发包 |

---

## 五大数据库 DBA 能力矩阵

TableFold 将统一的能力感知工作台与各数据库深度内核诊断相结合：

| 数据库 | 核心与大规模能力 | DBA 诊断与治理 |
| :--- | :--- | :--- |
| [**MySQL / MariaDB**](./docs/dba/10-mysql.md) | 64 位 `BIGINT`/`DECIMAL` 无损解码、独立手动事务、真 `KILL QUERY`、流式导出 | InnoDB 状态解析与**死锁回放**、`data_locks`/MDL 锁阻塞树、`performance_schema` Top SQL、**Online DDL 预检 + `gh-ost` 命令生成**、分区与主从/GTID 延迟监控 |
| [**PostgreSQL**](./docs/dba/11-postgresql.md) | 三级 `Database → Schema → Object` 目录树、数组/UUID/`JSONB`/范围类型无损呈现、`pg_cancel_backend` | **MVCC 膨胀与 XID 回卷雷达**、`xmin` 阻塞源定位、`VACUUM` 进度、**`EXPLAIN (ANALYZE, BUFFERS, WAL)`**、`pg_stat_statements` Top SQL、复制槽与索引治理 |
| [**SQLite**](./docs/dba/12-sqlite.md) | 纯 Go `modernc.org/sqlite`、安全只读快照（`mode=ro&immutable=1` + 非空 `-wal` 告警）、`ATTACH DATABASE`、亲和性漂移徽标 | WAL Checkpoint 与 `VACUUM INTO` 热备、**`dbstat` B-Tree 页与溢出分析**、`PRAGMA` 控制台、`foreign_key_check` 跳转定位、**12 步事务重建表**生成器 |
| [**MongoDB**](./docs/dba/13-mongodb.md) | 副本集拓扑与 SSH 隧道、无损 **Extended JSON v2**、MQL 子集执行器与 `$set` 生成、`killOp` 取消 | 可视化 **Pipeline Studio**（逐阶段抽样预览）、Schema 抽样与 `$jsonSchema` 校验、Classic/SBE Explain、`$currentOp`、副本集与 Oplog 监控 |
| [**Redis / Valkey**](./docs/dba/14-redis.md) | Standalone / Sentinel / Cluster + SSH 隧道、**KeyFold** 有界 `SCAN` 与 `CRC16` Hash Tag 槽位路由、二进制安全值展示、`KEEPTTL` 安全回写 | 内存/碎片率 KPI 与 16,384 槽位倾斜分析、**限速 BigKey 与 TTL 巡检**（生成可审查 `UNLINK` 变更计划）、`CLIENT LIST` / `SLOWLOG` / `ACL LIST`、生产 `KEYS *`/`FLUSH*` 护栏 |
| [**跨数据库治理**](./docs/dba/20-cross-engine.md) | `@logical_table` 扇出与 `big.Rat` 精确两阶段聚合、统一 `tables:` / `collections:` / `keys:` 规则包、全栈中英双语（`en` & `zh-CN`） | **60,000+ 分表组内结构漂移审计**、跨环境 **Schema Diff**（正向与回滚脚本）、表设计器、逻辑备份/恢复与 50 行 Dry-Run 导入、权限编辑、脱敏审计日志中心 |

---

## 功能导览

<table>
  <tr>
    <td width="50%" valign="top">
      <strong>分表规则包 v2 与路由沙箱</strong><br />
      直接照着物理表名写模板（如 <code>~_{user_id % 128:000}</code>、日期切片 <code>col[:8]:yyyyMMdd</code>、回退链、<code>switch/cases</code> 或 200ms 沙箱 <code>goja</code> JS）。支持从已折叠分组自动推断草稿并实时演练路由。
      <br /><br />
      <img src="./docs/assets/screenshots/02-sharding-rules-v2.png" alt="分表规则包 v2" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>会话监控与级联锁阻塞树</strong><br />
      查看活跃会话，沿级联 MDL/行锁链路快速追踪根阻塞源（自动折叠下游长队列），左右对比 InnoDB 死锁现场，并分析 Top SQL Digest 增量变化。
      <br /><br />
      <img src="./docs/assets/screenshots/03-monitor-locks.png" alt="锁阻塞树监控" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>按需容量快照与分表组内倾斜分析</strong><br />
      不扫表即可将轻量元数据快照落盘至本地 SQLite，追踪 24h/7d 增长趋势、磁盘构成、可回收碎片，以及数万张物理分片间的热点倾斜。
      <br /><br />
      <img src="./docs/assets/screenshots/04-capacity-skew.png" alt="容量快照与分片倾斜" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>MongoDB 聚合流水线工作室与无损 EJSON</strong><br />
      基于副本集抽样数据逐阶段编排与预览聚合管道，全链路严格保留 <code>Decimal128</code>、<code>Int64</code>、<code>ObjectId</code> 等 BSON 类型精度。
      <br /><br />
      <img src="./docs/assets/screenshots/05-mongodb-pipeline.png" alt="MongoDB 聚合流水线工作室" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>Redis / Valkey KeyFold 工作台与集群槽位路由</strong><br />
      按模式或 YAML <code>keys:</code> 规则折叠数十万 Key，支持带 <code>CRC16</code> Hash Tag 槽位徽标的有界 <code>SCAN</code> 及 Hash/List/Set/ZSet 集合查询，并生成安全的 <code>SET ... KEEPTTL</code> / <code>ZADD</code> 写回命令。
      <br /><br />
      <img src="./docs/assets/screenshots/07-redis-keyfold-workbench.png" alt="Redis KeyFold 工作台与集群槽位" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>Redis 内存、集群倾斜与限速 BigKey 扫描</strong><br />
      实时观测内存碎片率、命中率与集群主节点槽位倾斜，运行限速 <code>SCAN</code> 前缀 TTL 治理画像与 Top BigKey 扫描，并生成可审查的 <code>UNLINK</code> 变更计划。
      <br /><br />
      <img src="./docs/assets/screenshots/08-redis-capacity-bigkeys.png" alt="Redis 内存、集群倾斜与 BigKey 扫描" width="100%" />
    </td>
  </tr>
</table>

<p align="center">
  <strong>安全护栏、变更计划与脱敏审计日志</strong><br />
  所有高危或破坏性操作均需按环境分级二次确认，落盘本地 SQLite 并记录 SHA-256 摘要，自动脱敏凭证（<code>***</code>）。
</p>
<p align="center">
  <img src="./docs/assets/screenshots/06-dba-safety-governance.png" alt="审计日志中心与安全护栏" width="100%" />
</p>

---

## 分表规则包 v2 速览

> **设计原则**：*物理表名长什么样，模板就怎么写。*

```yaml
name: team-sharding-pack

tables:
  # 1. 取模分表并补齐 3 位前导零（wallet_transactions_000 .. _127）
  wallet_transactions: ~_{user_id % 128:000}

  # 2. 从复合单号/批次号中切片提取日期（batch_order_20261207）
  batch_order: ~_{batch_no[:8]:yyyyMMdd}

  # 3. 多维分表（渠道 + 日期），覆盖数万张物理表
  biz_detail_log:
    label: Channel Daily Detail Log
    tables:
      - ~_{channel_id:0}_{created_at:yyyyMMdd}
      - ~_{channel_id:0}_{period}

keys:
  # 4. Redis KeyFold 与集群 {{hash_tag}} CRC16 槽位路由
  user_profile: "user:{user_id}:profile"
  cart_items: "cart:{{user_id}}:items"
```

直接查询 `@logical_table`——TableFold 会自动解析 `WHERE` 条件（支持 `=`、`IN`、`BETWEEN`、`>=`/`<=` 及前缀 `LIKE`），与路由栏中的 `/*+ SHARD(...) */` Hint 保持同步，并仅向实际存在的目标物理分片安全扇出：

```sql
SELECT channel_id, COUNT(*) AS cnt, SUM(amount) AS total_amt
FROM @biz_detail_log
WHERE channel_id = 101
  AND created_at BETWEEN '2026-12-01' AND '2026-12-07'
GROUP BY channel_id;
```

完整语法（`|` 回退链、`switch/cases`、`goja` JS 脚本与 CLI 导入）请参阅 [Sharding Rule Pack v2 手册](./docs/sharding-rules.md)。

---

## 架构与安全模型

```mermaid
flowchart TD
    UI["React 18 + TypeScript + CodeMirror 6 + TanStack Virtual"]
    Bridge["Wails v3 桌面桥接层 (Native Bindings)"]

    subgraph Core["Go 核心引擎（零 CGO 数据库驱动）"]
        Meta["元数据与折叠引擎<br/>(两阶段同步 · FTS5 <20ms · 前缀/规则折叠)"]
        Shard["分表 v2 与扇出执行<br/>(YAML 模板 · goja 200ms 沙箱 · big.Rat 两阶段聚合)"]
        Exec["受控执行器<br/>(Keyset 游标 · 主键/唯一键 UPDATE 生成 · 流式导出)"]
        DBA["多数据库 DBA 套件<br/>(监控 · 容量 · 结构对比 · 漂移审计 · 表设计 · 备份)"]
    end

    Store[("本地 SQLite<br/>目录缓存 · FTS5 · 容量快照 · 审计日志")]
    Vault["系统钥匙串 / Argon2id + AES-256-GCM 加密保险库"]
    Drivers["驱动层 (MySQL · PostgreSQL · SQLite · MongoDB · Redis/Valkey + SSH 隧道)"]

    UI <--> Bridge
    Bridge <--> Meta & Shard & Exec & DBA
    Meta & Shard & DBA <--> Store
    Drivers <--> Vault
    Meta & Exec & DBA --> Drivers
```

- **双层只读防护**：结合会话级只读约束（`SET SESSION TRANSACTION READ ONLY` / `mode=ro&immutable=1` / Redis `READONLY` 与 `@read` 白名单）以及面向生产环境的词法安全护栏（拦截无 `WHERE` 写操作、空过滤条件以及 `KEYS *`/`FLUSH*` 等高危命令）。
- **凭证加密与进程内 SSH 隧道**：敏感凭证优先存入操作系统钥匙串（`go-keyring`），不可用时降级至 Argon2id + AES-256-GCM 本地加密保险库；内置 SSH 隧道在进程内存中直接拨号目标数据库，不占用本地 TCP 端口，彻底避免端口冲突。
- **安全的外部 CLI 命令生成**：涉及 `gh-ost`、`mysqldump`、`pg_dump`、`mongodump`、`redis-cli --rdb` 等外部工具时，生成带 `--ask-pass` 或环境变量占位符（如 `REDISCLI_AUTH`）的可复制命令，绝不暴露明文密码。

---

## 快速开始

### 1. 下载桌面安装包（推荐）

前往 [GitHub Releases](https://github.com/haloka/TableFold/releases) 下载预构建安装包：

- **macOS (Apple Silicon / `arm64`)**：`TableFold-darwin-arm64.dmg`
- **Windows (`amd64`)**：`TableFold-windows-amd64-installer.exe`（NSIS 安装包）或 `TableFold-windows-amd64-portable.zip`（便携免安装版）

> **平台与首次启动说明**：目前预构建安装包覆盖 macOS Apple Silicon 与 Windows `amd64`（Linux 和 Intel macOS 用户可参考下方从源码构建）。发布包当前为本地自签名 / 未签名状态：macOS 若触发 Gatekeeper 拦截，可执行 `xattr -cr /Applications/TableFold.app`；Windows 若触发 SmartScreen 提示，请点击 **更多信息 → 仍要运行**。

> **无需安装任何数据库即可体验**：首次启动且无已保存连接时，TableFold 会自动进入内置交互式 **Demo Mode**（预置 59,000+ 示例分表与逻辑 Key 分组，覆盖全部 5 种数据库）。

### 2. 从源码构建与运行

**前置依赖**：Go `1.26+`、Node.js `22+` 与 npm、Wails v3 CLI（`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`）。

```bash
git clone https://github.com/haloka/TableFold.git
cd TableFold

# 启动桌面开发模式（Wails v3）
wails3 dev

# 构建生产桌面二进制（或打包安装包）
wails3 build
wails3 task package
```

#### 运行测试与初始化 60,000 表本地沙箱

```bash
go test ./internal/... ./scripts/...

# 一键拉起本地 MySQL 8.4 + PostgreSQL 16 + MongoDB 7.0（副本集）+ Redis 7.4
docker compose -f docker-compose.dev.yml up -d

# 向本地数据库灌入数千张分表用于压测
go run ./scripts/bench-seed \
  --dialect mysql \
  --dsn "root:tablefold_dev@tcp(127.0.0.1:13306)/app_core" \
  --tables 6000
```

---

## 文档导航

| 文档 | 说明 |
| :--- | :--- |
| [docs/README.md](./docs/README.md) | 完整文档地图（系统架构、设计规格、37 画板 UI 设计稿） |
| [docs/sharding-rules.md](./docs/sharding-rules.md) | 分表规则包 v2 用户手册与 CLI 指南 |
| [docs/dba-multi-engine-design.md](./docs/dba-multi-engine-design.md) | 多数据库 DBA 架构与能力模型总设计 |
| [docs/dba/README.md](./docs/dba/README.md) | 分数据库 DBA 实现规格（MySQL、PG、SQLite、MongoDB、Redis/Valkey） |
| [docs/dba/14-redis.md](./docs/dba/14-redis.md) | Redis / Valkey KeyFold Pro 规格：Standalone/Sentinel/Cluster、`SCAN`、BigKey、`ACL` |
| [docs/i18n/README.md](./docs/i18n/README.md) | 全栈国际化（`en` / `zh-CN`）架构与语言包指南 |
| [CONTRIBUTING.md](./CONTRIBUTING.md) | 本地开发配置、测试命令与贡献指南 |
| [SECURITY.md](./SECURITY.md) | 安全漏洞上报与安全架构说明 |
| [CHANGELOG.md](./CHANGELOG.md) | 版本更新日志 |

---

## 开源协议

TableFold 基于 **GNU General Public License v3.0 (or later)** 开源协议发布，详情见 [LICENSE](./LICENSE)。
