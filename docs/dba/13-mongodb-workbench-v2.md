# 13b · MongoDB Workbench v2（P0 + P1 全栈体验增强设计）

> 本文档是 [13-mongodb.md](./13-mongodb.md) 的操作体验与功能补全扩展规范，对应 `ui/tablefold.pen` 画布中的 **`S21–S24`** 四个主画板，聚焦将 TableFold 已有的强 DBA 能力拉通到日常高频工作流，并补齐文档完整 CRUD、可视化建索引、上下文智能补全、驱动代码生成与 Change Streams 实时监听。

---

## 0. 设计总览与画板映射

| 优先级 | 模块 | 核心解决痛点 | 对应画板 |
| :--- | :--- | :--- | :--- |
| **P0-1** | MongoDB 专属对象资源树 & 集合右键菜单 | 当前 Mongo 复用 SQL 表分支（显示 `Tables`、无集合徽标、缺导出/运维/直接跳转入口） | `S21` |
| **P0-2** | 文档完整 CRUD（Insert / Clone / Replace / `$unset` / Staged Delete） | 当前仅支持单字段 `$set`，缺新建文档、整篇替换、加减字段、列表批量暂存删除 | `S22` |
| **P0-3** | 可视化索引创建向导（Create Index → `ChangePlan`） | 当前仅支持查看/隐藏/删除索引，缺图形化多键/TTL/Partial/Hidden 索引创建 | `S22` |
| **P1-1** | 上下文感知 MQL 智能补全 & 双向同步 Filter Bar | 当前 `mongoCompletionSource` 未接入采样字段与操作符分流；缺快捷过滤条 | `S21` / `S23` |
| **P1-2** | 业务驱动代码生成（`Code` 模式） | 调试好 `find`/`aggregate` 后需手写 Java/Go/Node/Python 驱动或 Spring Data 代码 | `S23` |
| **P1-3** | 实时变更流监听（`Watch Collection` · Change Streams） | 线上排查定时任务写入/谁刚改了记录缺少实时事件流与字段 Diff 视图 | `S24` |
| **P1-4** | Monitor 自动轮询 + 迷你实时趋势条 + `ns` 集合直达过滤 | 当前 `$currentOp` 仅手动刷新，缺少从集合右键一键过滤及 60s 滚动微趋势 | `S24` |

---

## 1. 模块 1（P0-1）· MongoDB 专属对象资源树 & 集合级右键菜单

### 1.1 目的与入口
- **目的**：将 MongoDB 从通用 SQL 树分支中解耦（去 SQL 化），把已有强的 DBA 能力（Pipeline Studio、Schema 采样、索引治理、`$currentOp`）与高频运维操作直接放上左树与右键菜单，做到开箱即顺手。
- **入口**：左侧 `ObjectExplorer`（`frontend/src/components/ObjectExplorer.tsx`），激活连接 `dialect === 'mongodb'`。

### 1.2 采集与后端接口
- **资源树元数据透传**（`internal/driver/mongo.go` → `internal/app/service.go` → `GroupInfo`）：
  - `ListChildren` 已识别 `TS`（Time-Series）、`Capped`、`View`、`GridFS`、`System` 徽标；扩展透传字段：`collectionType`、`hasValidator`、`validationLevel`（`strict` / `moderate` / `off`）、`indexCount`。
  - 集合子节点懒加载（展开集合时触发 `DescribeTable` / `getGroupSchema`）：
    1. `Fields (N sampled)`：20 条文档采样字段与类型；
    2. `Indexes (N)`：索引列表，支持右键 `新建索引...`；
    3. `Validator (moderate/strict/off)`：点击直达 `InspectorView` Validator 编辑区；
    4. `Buckets (N)`：当匹配 RulePack v2 `collections:` 日期分桶折叠规则（如 `room_log_202612*`）时保留分桶子列表与漂移审计入口。
- **新增集合运维计划接口**（`internal/dba/mongo_dba.go`）：
  - `PlanMongoCollectionAction(ctx, drv, dbName, collName, action, params) (*ChangePlan, error)`
  - 支持 `action`：`rename`、`duplicate`、`createView`、`validate`、`compact`、`clear`（`deleteMany({})`）、`drop`。
- **MQL 解析扩展**（`internal/mongoql/parser.go` / `runner.go`）：
  - 支持 `db.coll.renameCollection(target, dropTarget)`、`db.coll.validate({ full: ... })`、`db.runCommand({ compact: ... })`、`db.createView(view, source, pipeline)`。

### 1.3 处理与交互逻辑
1. **去 SQL 化命名与收藏置顶**：
   - 数据库下级容器名称由 `Tables` 改为 **`Collections`**（`explorer.mongoCollectionsNode`）。
   - 新增 **`PINNED (N)`** 置顶分组：右键或悬停星标 `★` 可按 `(connId, db)` 收藏/取消收藏常用集合（持久化至本地 SQLite `store` / `localStorage`），展开库时优先展示在 `Collections` 上方，解决百级集合翻找困难。
2. **双击 / Enter 行为（参照 NoSQLBooster `hold Shift to bypass auto-exec`）**：
   - **默认双击集合 / 按 `Enter`**：打开查询 Tab 并自动执行 `db.<coll>.find({}).sort({ _id: -1 }).limit(50)`（受 `maxTimeMS` 与只读护栏保护）。
   - **按住 `Shift` 双击 / `Shift + Enter`**：仅打开 Tab 填入 MQL 模板并聚焦编辑器，**跳过自动执行**（适合已知大集合或准备修改过滤条件后再跑）。
3. **分组级集合右键菜单（Capability-Driven，无权限时置灰并附原因，不隐藏）**：
   - **查询与分析**：
     - `浏览文档 (Top 50)`（快捷键 `Enter`；副标题提示 `按住 Shift 跳过自动执行`）
     - `聚合管道工作室 (Pipeline Studio)`（快捷键 `Ctrl+Shift+A`，打开新 Tab 并切换至 `pipeline` 模式）
     - `多态 Schema 采样分析`（跳转 `InspectorView` → `schema_profile`）
     - `索引管理与统计 (N)`（跳转 `InspectorView` → `indexes`）
     - `集合校验规则 (Validator)`（跳转 `InspectorView` → `schema_profile` Validator 面板）
     - `集合存储统计 (collStats)`（跳转 `InspectorView` → `storage`）
   - **文档与实时排障**：
     - `插入新文档...`（打开 Insert Document 弹窗）
     - `实时监听变更流 (Watch Collection)`（依赖能力 `mongo.change_stream`；Standalone 下置灰并提示需 ReplicaSet）
     - `查看本集合进行中操作 ($currentOp)`（跳转 `MonitorView` 并自动预填过滤条件 `ns=<db>.<coll>`）
   - **导入导出与生命周期（写操作一律走 `ChangePlan`）**：
     - `导出集合 (EJSON / JSONL / CSV)...`（跳转 `TransferView` `export` 并预填 `db.<coll>.find({})`）
     - `导入到此集合...`（跳转 `TransferView` `import`）
     - 子菜单 `集合运维 ▸`：`重命名 (Rename)`、`复制集合 (Duplicate)`、`创建视图 (Create View)`、`校验集合 (Validate)`、`压缩存储 (Compact)`
     - `清空集合 (deleteMany {})`（`RiskDestructive`）
     - `删除集合 (drop)`（快捷键 `Del`，`RiskDestructive`）
   - **通用工具**：`收藏 / 取消收藏`、`插入集合名`、`复制集合名`（`Alt+Ctrl+C`）、`Schema Diff`、`刷新`（`Ctrl+R`）。

### 1.4 护栏与降级
- `clear`（`deleteMany({})`）与 `drop` 在 `PROD` 环境强制双输入确认（输入连接名 + 集合名）；只读连接（`profile.ReadOnly === true`）下所有运维写动作按钮置灰并提示 `Read-Only Connection`。
- `compact` 在服务端可能持有局部写锁（WiredTiger 下一般仅短锁，但仍标记 `LockMetadata` + 提示在从节点滚动执行）。

---

## 2. 模块 2（P0-2）· 文档完整 CRUD（Insert / Clone / Replace / `$unset` / Staged Delete）

### 2.1 目的与入口
- **目的**：消除“查强写弱”短板，覆盖插入、克隆、整篇替换、节点加减字段与多行暂存删除完整闭环。
- **入口**：`ResultsPanel.tsx` 结果工具栏 & 行右键菜单、`MongoBsonTree.tsx` 节点行悬停工具条。

### 2.2 采集与后端接口
- **扩展 `internal/mongoql/setgen.go`**：
  - `GenerateMongoMutation(req GenerateMongoMutationRequest) (GenerateSetResult, error)`，支持 `op`: `"set"` | `"addField"` | `"unset"` | `"replaceOne"` | `"insertOne"` | `"deleteMany"`。
  - 保留原有严格 `_id` BSON 类型还原（`ObjectId` vs `String` vs `Int64`）与 `guardOld` 乐观并发锁；当字段名含 `.` 或 `$` 开头时自动生成 MongoDB 5.0+ `$setField` / `$unsetField` 聚合更新管道。
  - 批量删除生成：`db.<coll>.deleteMany({ _id: { $in: [ObjectId("..."), ...] } })`。
- **新增 / 复用校验**：Insert / Replace 弹窗提交前可选调用 `PrecheckMongoValidator`（或本地 EJSON 语法校验 `bson.UnmarshalExtJSON`）实时提示是否符合当前集合 `$jsonSchema` Validator。

### 2.3 处理与交互逻辑
1. **结果工具栏 CRUD 按钮（`hasDocs && !conn.readOnly`）**：
   - **`+ 插入文档`**：打开 **Insert / Replace Document Modal**，提供 3 个一键预设：`从 Schema 骨架生成`（按 `SchemaProfile` 100% 出现字段+默认 BSON 占位）、`克隆当前选中文档`（剥离旧 `_id` 并替换为新 `ObjectId()`）、`格式化 EJSON`。
   - **`克隆为新文档`**：基于当前选中行生成可编辑副本（自动生成新 `_id`）。
   - **`编辑整篇文档`**：打开同一弹窗的 `replaceOne` 模式（`_id` 锁定只读，提交生成 `db.<coll>.replaceOne({ _id: ... }, { ... })`）。
   - **`暂存删除 (N)`**：多选结果行后点击或按 `Del`，采用与 `S18` 一致的**暗红底色 + `待删` 标签**视觉标记，与其他字段编辑一同汇总在底部 Pending Mutation Bar 中，勾选 `校验旧值防并发覆盖` 后点击 `确认并执行`（走 `ConfirmWrite` 护栏），执行成功自动刷新当前结果集。
2. **BSON 树节点悬停快捷动作（`MongoBsonTree.tsx`）**：
   - 标量行：`编辑值 ($set)`、`删除字段 ($unset)`、`复制路径`、`复制 EJSON`。
   - 容器行（`Object` / `Array`）：`+ 新增子字段`（Object 输入 `key + BSON Type + value`，Array 追加元素 `$push`）、`删除字段 ($unset)`。
   - 根文档 `_id` 节点始终禁止编辑或 `$unset`。

### 2.4 护栏与降级
- 若集合存在文档缺少 `_id`（如无 `_id` 视图或 `$project: { _id: 0 }` 结果），禁止行级修改/删除并明确提示 `结果集缺少 _id 字段，无法安全生成定位更新/删除语句`。
- 乐观并发锁命中 `matchedCount === 0` 时提示 `文档已被其他会话修改，请刷新后重试`。

---

## 3. 模块 3（P0-3）· 可视化索引创建向导（Create Index Modal → `ChangePlan`）

### 3.1 目的与入口
- **目的**：与现有“隐藏索引 → 删除索引”两步治理形成闭环，避免手写复杂索引参数出错。
- **入口**：`InspectorView.tsx` → `Indexes` Tab 工具栏 `+ 创建索引` 按钮；`ObjectExplorer` 集合下 `Indexes` 节点右键 `新建索引...`。

### 3.2 采集与后端接口
- 字段候选自动补全：读取已缓存的 `TableDetail.Columns` 与 `SchemaProfileReport.Fields`（含嵌套点路径与数组字段）。
- **新增计划生成接口**（`internal/dba/mongo_dba.go`）：
  - `PlanMongoCreateIndexWithLocale(drv, dbName, collName, spec MongoCreateIndexSpec, loc) (*ChangePlan, error)`
  - 返回 `ChangePlan`：`Risk: RiskHigh`、`Lock: LockNone`（附说明：MongoDB 4.2+ 默认使用优化的混合后台构建，但仍消耗 I/O 与内存）、`RollbackScript: db.<coll>.dropIndex(<name>)`。

### 3.3 处理与交互逻辑
1. **Ordered Keys 列表**：支持多行动态增删与排序，每行包含字段名（支持下拉/输入带 BSON 类型提示）+ 方向/类型选择器（`1 (升序)`、`-1 (降序)`、`text`、`hashed`、`2dsphere`）。
2. **索引选项区**：
   - `Index Name`：留空自动预览（如 `idx_status_lastSyncTime`），可自定义。
   - **`[✓] hidden`（默认推荐勾选）**：提示“建议先以隐藏状态构建索引，观察写入与空间占用后再取消隐藏”。
   - `[ ] unique`、`[ ] sparse`。
   - `TTL (expireAfterSeconds)`：输入秒数时旁侧实时换算可读时长（如 `2592000s = 30d`）；当键数 ≠ 1 或非单一日期字段时显示警告。
   - `partialFilterExpression`：EJSON 输入框，实时语法校验。
   - 折叠区 `Collation`（locale / strength）。
3. **底部 `ChangePlanBar` 联调**：实时渲染完整 `db.<coll>.createIndex(keys, opts)` MQL，确认执行后提示可跳转 `MonitorView` 观察 `$currentOp` 中 `createIndexes` 的实时构建进度条（`progress.done / progress.total`）。

### 3.4 护栏与降级
- `PROD` 环境下提示“大集合建索引可能引发复制延迟或 WiredTiger 缓存压力”，并强制走 `ConfirmModeFor(env, RiskHigh)` 确认。

---

## 4. 模块 4（P1-1）· 上下文感知 MQL 智能补全 & 双向同步轻量 Filter Bar

### 4.1 目的与入口
- **目的**：让编写 MQL 与使用 NoSQLBooster 一样丝滑，同时为高频微调条件提供免敲语法的快捷条。
- **入口**：`SqlEditor.tsx`（`dialect === 'mongodb'`）与 Mongo Query Tab 结果区上方。

### 4.2 处理与交互逻辑
1. **4 级上下文感知补全**（升级 `mongoCompletionSource`）：
   - **上下文 A（`db.` 后）**：列出当前库全部集合（附 `[TS]`/`[Capped]`/`[View]`/`[GridFS]` 类型标签与采样状态）及库级方法（`getCollection`, `runCommand`, `stats`, `getSiblingDB`）。
   - **上下文 B（`db.<coll>.` 后）**：完整集合方法（`find`, `findOne`, `aggregate`, `countDocuments`, `estimatedDocumentCount`, `distinct`, `insertOne`, `insertMany`, `updateOne`, `updateMany`, `replaceOne`, `deleteOne`, `deleteMany`, `getIndexes`, `createIndex`, `hideIndex`, `unhideIndex`, `dropIndex`, `stats`, `validate`）。
   - **上下文 C（游标链 `.find(...).` / `.aggregate(...).` 后）**：链式方法（`.sort()`, `.project()`, `.limit()`, `.skip()`, `.hint()`, `.maxTimeMS()`, `.explain("executionStats")`, `.count()`）。
   - **上下文 D（`{ ... }` 或 `[ ... ]` 内部）**：
     - 异步按需拉取当前集合 `g.columns` / `SchemaProfile` 字段路径（含嵌套点路径，展示最近采样 BSON 类型如 `Date · sampled`）；
     - 依据所在方法位置自动分流 `$` 操作符：查询条件内优先提示 `$eq/$ne/$gt/$gte/$lt/$lte/$in/$nin/$exists/$type/$regex/$elemMatch/$and/$or/$nor/$expr`；更新文档内优先提示 `$set/$unset/$inc/$push/$pull/$addToSet/$rename`；`aggregate([...])` 内优先提示全量 Stage（`$match/$project/$group/$unwind/$sort/$limit/$skip/$lookup/$addFields/$set/$facet/$bucket/$count/$sortByCount/$out/$merge`）。
2. **可折叠轻量 Filter Bar**（位于编辑器与结果面板之间，默认在单条 `find()` 时展开）：
   - 4 个紧凑输入槽：`Filter { ... }` | `Project { ... }` | `Sort { _id: -1 }` | `Limit [50 / 200 / 500 / 1000]` + `应用` + `重置`。
   - **双向同步**：修改 Filter Bar 并按 `Enter` 或点 `应用`，自动改写编辑器中的 `db.<coll>.find(filter, project).sort(sort).limit(limit)` 并触发执行；在编辑器修改同一 `find()` 语句时，失焦/防抖回填 Filter Bar。
   - **降级规则**：当编辑器内容为 `aggregate()`、写命令或多语句脚本时，Filter Bar 自动收起并显示单行提示条 `当前为聚合/多语句模式，Filter Bar 已暂停同步`。

---

## 5. 模块 5（P1-2）· 业务驱动代码生成（`Code` 模式）

### 5.1 目的与入口
- **目的**：把在 TableFold 调通并 Explain 验证过的 `find` / `aggregate` 一键转成业务可直接粘贴的驱动代码，严密保留 BSON 类型（尤其是 Spring Data / Java 生态高频使用的 `ObjectId`、`ISODate`、`Decimal128`、`NumberLong`）。
- **入口**：Mongo Query Tab 工具栏模式切换器由 2 项扩展为 3 项：**`MQL 脚本` | `Pipeline Studio` | `驱动代码 Code`**。

### 5.2 采集与后端接口
- **新增纯 Go AST 代码生成器**（`internal/mongoql/codegen.go`）：
  - 函数签名：`GenerateDriverCode(defaultDB, script, lang string, opts CodegenOptions) (*CodegenResult, error)`
  - 复用 `mongoql.ParseScriptWithLocale` 解析出的 `DocCommand` AST（含完整 `bson.D` / `bson.A` 与所有 EJSON 类型标记）。
  - 支持 5 种目标语言/框架：
    1. `java-spring`：**Java · Spring Data MongoDB**（`Criteria` / `Query` / `Aggregation.newAggregation(...)` + `mongoTemplate`）
    2. `java-driver`：**Java · MongoDB Sync Driver 5.x**（`Filters` / `Aggregates` / `Sorts` / `Document`）
    3. `go`：**Go · `go.mongodb.org/mongo-driver/v2`**（`bson.D` / `bson.A` / `options.Find()`）
    4. `nodejs`：**Node.js · Official Driver 6.x**（`ObjectId` / `Decimal128` / `await coll.find(...).toArray()`）
    5. `python`：**Python · PyMongo 4.x**（`ObjectId` / `datetime` / `Decimal128`）
  - 可选项：`includeImports: bool`、`style: "builder" | "raw"`。
- **Wails / HTTP API**：`MongoGenerateCode(db, script, lang, opts)` → `POST /api/mongo/codegen`。

### 5.3 输出与降级
- 左侧显示只读源 MQL（附 BSON 类型映射摘要芯片，如 `ISODate → Instant`、`NumberDecimal → Decimal128`），右侧高亮展示生成的目标代码，支持 `复制代码` 与 `导出文件（.java / .go / .ts / .py）`。
- 若脚本包含暂不支持转为 Builder 的复杂表达式（如 `$expr` 深度嵌套），自动回退为该语言安全的 `Raw Document / BsonDocument.parse(...)` 写法并附提示徽标 `已回退为 Raw BSON`。

---

## 6. 模块 6（P1-3）· 实时变更流监听（`Watch Collection` · Change Streams）

### 6.1 目的与入口
- **目的**：为线上排障提供只读实时事件流，无需写脚本即可观察指定集合的增删改事件与字段级变更 Diff。
- **入口**：`ObjectExplorer` 集合右键 `实时监听变更流 (Watch Collection)`；打开独立 Tab（新 `DocKind`: `'mongo-watch'`）。

### 6.2 采集与后端接口
- **Capability 探测**（`internal/driver/mongo.go`）：
  - 新增 `FeatMongoChangeStream FeatureKey = "mongo.change_stream"`。
  - Replica Set / Sharded（`mongos`）且 WireVersion ≥ 7（MongoDB 3.6+）→ `SupportFull`；Standalone → `SupportNone`（原因：`Change Streams 仅支持副本集或分片集群`；修复建议：`在测试环境初始化单节点副本集 rs.initiate()`）。
- **后端事件流引擎**（`internal/dba/mongo_watch.go`）：
  - `StartMongoWatch(req MongoWatchRequest) (watchID string, error)` / `StopMongoWatch(watchID string)`
  - 通过 Wails Event（`mongo:watch:event`）或 HTTP SSE（`GET /api/mongo/watch/stream?id=...`）推送增量事件。
  - 参数：`connId`, `db`, `collection`, `opTypes`（`insert` / `update` / `replace` / `delete`）, `matchFilterEjson`（可选 `$match` 管道）, `fullDocument`（`updateLookup` / `default`）。
  - 注意：`ReadOnly` 连接允许执行 `Watch`（属于只读游标流，不修改数据）。

### 6.3 处理与交互逻辑
- **顶部控制栏**：实时状态指示灯（`● 监听中 · rs0 · updateLookup`）、OperationType 快捷过滤胶囊（`insert`, `update`, `replace`, `delete`, `invalidate`）、`$match` 过滤器、内存环形缓冲计数 `128 / 500`、`暂停 / 继续`、`清空`、`导出 NDJSON`。
- **左侧事件流列表**：实时滚动显示时间（精确到毫秒）、操作类型彩色徽标、文档 `_id`、受影响字段摘要。
- **右侧 Diff 检查器（3 Tab：`Diff 变更字段` | `FullDocument` | `Raw EJSON`）**：
  - 高亮展示 `updateDescription.updatedFields`（绿色 `+`）与 `removedFields`（红色删除线 `-`）；
  - 显示 `clusterTime` 与 `resumeToken`；
  - 提供一键 **`打开 _id 查询`** 按钮，直接生成 `db.<coll>.find({ _id: ... })` 到新 Tab。

### 6.4 护栏与降级
- **内存上限**：前端与后端流会话均限制最大保留 **500 条**事件（Ring Buffer 淘汰最旧事件），防止高吞吐写入引发 OOM。
- **单会话超时与自动停流**：标签页关闭或切换连接时自动调用 `StopMongoWatch` 释放服务端游标；单次监听默认最长持续 30 分钟后自动暂停提示续期，避免长连接遗忘占用资源。

---

## 7. 模块 7（P1-4）· Monitor 自动轮询 + 迷你实时趋势条 + `ns` 集合直达过滤

### 7.1 目的与入口
- **目的**：让 `$currentOp` 会话室与 WiredTiger 资源水位具备准实时观测能力，并与集合右键菜单打通。
- **入口**：`MonitorView.tsx`（Active Sessions Tab）；或集合右键 `查看本集合进行中操作 ($currentOp)` 直达。

### 7.2 处理与交互逻辑
1. **自动轮询选择器**：`关闭 / 2s / 5s / 10s`（切换至非活跃页面或窗口最小化时自动暂停轮询，避免后台无效请求）。
2. **`ns` 预过滤芯片**：顶部搜索栏支持 `ns: <db>.<coll>` 可移除过滤芯片，从集合右键跳转时自动高亮命中该集合的慢查询、`COLLSCAN`、`waitingForLock` 与 `createIndexes` 构建进度条。
3. **3 个 60 秒内存滚动微趋势条（仅前端内存保留最近 30 个采样点，不落盘）**：
   - `ACTIVE OPS (60s)`：当前活跃操作数曲线；
   - `WIREDTIGER DIRTY %`：脏页占比曲线 + **20% 驱逐触发阈值虚线**；
   - `EXECUTION TICKETS (7.0+)`：读/写并发票据可用数（兼容 `queues.execution` 与旧版 `wiredTiger.concurrentTransactions`）。

---

## 8. 能力清单与新增 API 契约汇总

### 8.1 新增 `FeatureKey`（`internal/driver/capabilities.go`）

| Key | 判定条件 | 降级文案 |
| :--- | :--- | :--- |
| `mongo.change_stream` | ReplicaSet / `mongos` 且版本 ≥ 3.6 | `仅副本集/分片集群支持 Change Streams（当前为 Standalone）` |

### 8.2 新增 Wails / HTTP 接口（对应 `docs/dba/03-service-api.md`）

| 方法 | HTTP 路由 | 说明 |
| :--- | :--- | :--- |
| `PlanMongoCollectionAction` | `POST /api/mongo/collection/plan` | 生成集合运维 `ChangePlan`（`rename/duplicate/createView/validate/compact/clear/drop`） |
| `PlanMongoCreateIndex` | `POST /api/mongo/index/create-plan` | 生成可视化建索引 `ChangePlan`（含 `hidden`/`TTL`/`partialFilter`） |
| `MongoGenerateMutation` | `POST /api/mongo/generate-mutation` | 统一生成 `$set` / `$unset` / `$push` / `insertOne` / `replaceOne` / 批量 `deleteMany` |
| `MongoGenerateCode` | `POST /api/mongo/codegen` | 基于 `DocCommand` AST 生成 Java/Go/Node/Python 代码 |
| `StartMongoWatch` / `StopMongoWatch` | `POST /api/mongo/watch/{start,stop}` + `GET /api/mongo/watch/stream` | 启动/停止 Change Streams 监听并推送增量事件 |
| `ListPinnedCollections` / `TogglePinCollection` | `GET/POST /api/mongo/pins` | 读取与切换左树收藏置顶集合 |

---

## 9. 分期落地路线（Phase 10A / 10B）

- **Phase 10A（P0 高频核心闭环）**：
  1. `ObjectExplorer` MongoDB 专属分支（`Collections`、徽标透传、收藏置顶、`Shift` 跳过自动执行、完整集合右键菜单）；
  2. `PlanMongoCollectionAction` + `PlanMongoCreateIndex` 后端与弹窗联调；
  3. 文档完整 CRUD（`Insert/Replace` 弹窗、BSON 树 `$unset`/`+ 字段`、网格多行红底暂存删除 + 批量执行）。
- **Phase 10B（P1 提效与实时排障）**：
  1. `SqlEditor` MQL 4 级上下文补全（接入 `g.columns` 与分流 `$` 操作符）+ 双向同步 Filter Bar；
  2. `internal/mongoql/codegen.go` 与 Query Tab `驱动代码 Code` 第三模式；
  3. `Watch Collection`（`mongo_watch.go` + SSE/Wails 事件流 + Diff 检查器）与 `MonitorView` 自动轮询 + 60s 微趋势条。
