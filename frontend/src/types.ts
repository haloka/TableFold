export type Row = Record<string, unknown>;

export interface CellEnvelope {
  v: unknown;
  k: string;
  raw?: string;
  m?: Record<string, unknown>;
}

export interface ResultColumn {
  name: string;
  type: string;
  kind?: string;
  numeric: boolean;
  /** True when the wire value is an exact decimal/64-bit integer string to avoid JS 2^53 precision loss. */
  rawNumeric?: boolean;
  /** SQLite declared column affinity (INTEGER | TEXT | REAL | NUMERIC | BLOB). */
  affinity?: 'INTEGER' | 'TEXT' | 'REAL' | 'NUMERIC' | 'BLOB' | string;
  pk?: boolean;
  /** The `_shard_table` column added by fan-out queries. */
  provenance?: boolean;
  /** Decimal places for display, from decimal(p,s). */
  scale?: number;
  /** Exact MongoDB field path segments for safely editing keys containing dots. */
  pathSegments?: string[];
}

export interface ResultCursor {
  groupKey: string;
  physical: string | null;
  seed: number;
  produced: number;
  lastId: number;
  lastTime: number;
  forced: Record<string, unknown>;
  shards: string[];
  pageSize: number;
  desc: boolean;
  /** Lower time bound (ms) from the routing date range; rows stop there. */
  minTime?: number;
  /** Rows the source is estimated to hold for this query. */
  available: number;
}

export interface KeysetCursor {
  connId: string;
  schema: string;
  table: string;
  baseSql: string;
  keyCol: string;
  keyRawNum: boolean;
  lastVal: unknown;
  desc: boolean;
  pageSize: number;
  shards?: string[];
  logicalKey?: string;
  mongoSkip?: number;
  mongoSortEjson?: string;
  redisCursor?: string;
}

export interface RedisKeyMeta {
  key: string;
  keyBase64?: string;
  type: 'string' | 'hash' | 'list' | 'set' | 'zset' | 'stream' | 'ReJSON-RL' | 'none' | string;
  pttlMs: number;
  encoding?: string;
  length?: number;
  memoryBytes?: number;
  slot: number;
}

export interface ResultSet {
  id: string;
  title: string;
  stmtIndex: number;
  stmtLine: number;
  columns: ResultColumn[];
  rows: Row[];
  hasMore: boolean;
  keysetColumn?: string;
  keysetDesc?: boolean;
  estimatedTotal?: number;
  sourceTable?: string;
  sourceDb?: string;
  mongoOp?: string;
  mongoHasProjection?: boolean;
  baseSql?: string;
  editable: boolean;
  primaryKeys: string[];
  uniqueKeys: string[][];
  shardsHit?: number;
  durationMs: number;
  cursor?: ResultCursor;
  backendCursor?: KeysetCursor;
  docsEjson?: string[];
  redisKey?: RedisKeyMeta;
}

export type MessageLevel = 'ok' | 'warn' | 'error' | 'info';

export interface Message {
  id: string;
  time: string;
  level: MessageLevel;
  text: string;
  code?: string;
  rejected?: boolean;
  /** 1-based editor line the message refers to. */
  line?: number;
  suggestion?: string;
  planLink?: boolean;
}

export interface PlanNode {
  op: string;
  detail: string;
  /** Self time in ms; null for an estimated (not executed) plan. */
  selfMs: number | null;
  rows: number | null;
  estRows: number;
  tag?: string;
  tagKind?: string;
  hot?: boolean;
  misestimate?: number;
  sharedHitBlocks?: number;
  sharedReadBlocks?: number;
  sharedDirtiedBlocks?: number;
  sharedWrittenBlocks?: number;
  tempReadBlocks?: number;
  tempWrittenBlocks?: number;
  heapFetches?: number;
  sortMethod?: string;
  sortSpaceKb?: number;
  sortSpaceType?: string;
  workersPlanned?: number;
  workersLaunched?: number;
  relation?: string;
  children?: PlanNode[];
}

export interface PlanDiagnostic {
  level: 'warn' | 'info';
  code?: string;
  title: string;
  detail: string;
  sql?: string;
  /** Tables the suggestion can be generated for, when it applies to several shards. */
  fanoutTables?: string[];
}

export interface PlanResult {
  stmtLabel: string;
  stmtText: string;
  mode: 'estimate' | 'analyze';
  shard: string;
  shardMs: number | null;
  totalMs: number | null;
  fanout: number;
  root: PlanNode;
  diagnostics: PlanDiagnostic[];
  rawText?: string;
}

export interface TxStatus {
  active: boolean;
  connId?: string;
  schema?: string;
  backendId?: number;
  startedAt?: number;
}

export interface ExecOutcome {
  resultSets: ResultSet[];
  messages: Message[];
  plan?: PlanResult;
  durationMs: number;
  rowsTotal: number;
  cancelled?: boolean;
  needsFanoutConfirm?: boolean;
  fanoutCount?: number;
  txStatus?: TxStatus;
}

export interface PendingEdit {
  rowIndex: number;
  column: string;
  oldValue: unknown;
  newValue: unknown;
}

export type PendingUndoAction =
  | { kind: 'edit'; rowIndex: number; column: string; prev: PendingEdit | null }
  | { kind: 'delete'; rowIndices: number[]; added: boolean };

export interface ApplyMutationItem {
  kind: 'update' | 'delete';
  rowIndex: number;
  edit?: PendingEdit;
  sql: string;
  keySource: string;
}

export interface HistoryEntry {
  id: string;
  at: number;
  docId: string;
  connId: string;
  db: string;
  sql: string;
  ok: boolean;
  durationMs: number;
  rows: number;
}

export type ResultsView = { kind: 'result'; index: number } | { kind: 'messages' } | { kind: 'plan' } | { kind: 'history' };

export interface QueryRunState {
  running: boolean;
  runId?: string;
  outcome: ExecOutcome | null;
  view: ResultsView;
  pending: Record<string, PendingEdit[]>;
  pendingDeletes?: Record<string, number[]>;
  pendingUndo?: Record<string, PendingUndoAction[]>;
  txStatus?: TxStatus;
  lastRunAt?: number;
}

export type DocKind =
  | 'overview'
  | 'query'
  | 'inspector'
  | 'capacity'
  | 'rules'
  | 'monitor'
  | 'internals'
  | 'schema-diff'
  | 'designer'
  | 'transfer'
  | 'audit'
  | 'mongo-watch';

export type OverviewSubTab = 'overview' | 'databases' | 'variables' | 'status' | 'processes' | 'commands';

export interface WatchTarget {
  db: string;
  collection: string;
  requestSeq?: number;
}

export interface MonitorTarget {
  ns?: string;
  requestSeq?: number;
}

export interface InspectTarget {
  catalog?: string;
  namespace?: string;
  kind?: string;
  name: string;
  tab?: string;
  requestSeq?: number;
}

export interface DesignerTarget {
  table?: string;
  groupKey?: string;
  mode?: 'create' | 'alter';
  requestSeq?: number;
}

export interface TransferTarget {
  tab?: 'export' | 'import' | 'backup';
  table?: string;
  requestSeq?: number;
}

export interface Doc {
  id: string;
  kind: DocKind;
  title: string;
  connId: string;
  db: string;
  sql: string;
  savedSql: string;
  savedQueryId?: string;
  filePath?: string;
  /** Per-tab execution guardrails so PROD tabs never inherit DEV settings. */
  limit?: number;
  txMode?: 'auto' | 'manual';
  includePlan?: boolean;
  resultsHidden?: boolean;
  editorCollapsed?: boolean;
  redisCmdBarOpen?: boolean;
  inspectTarget?: InspectTarget;
  schemaDiffScopeGroup?: string;
  designerTarget?: DesignerTarget;
  transferTarget?: TransferTarget;
  watchTarget?: WatchTarget;
  monitorTarget?: MonitorTarget;
  overviewSubTab?: OverviewSubTab;
  overviewSubTabSeq?: number;
}

export interface SavedQuery {
  id: string;
  title: string;
  description: string;
  dialect: string;
  connId: string;
  db: string;
  sql: string;
  pinned: boolean;
  viewMode?: '' | 'structured' | 'console';
  createdAt: string;
  updatedAt: string;
}

export interface CustomSnippet {
  id: string;
  title: string;
  description: string;
  dialect: string;
  tags: string;
  body: string;
  createdAt: string;
  updatedAt: string;
}

export interface LocalSQLFile {
  path: string;
  name: string;
  content: string;
}

export interface SaveLocalSQLFileRequest {
  path?: string;
  suggestedName?: string;
  content: string;
  forceSaveAs?: boolean;
}

export type SupportLevel = 'full' | 'partial' | 'external' | 'none';

export interface FeatureStatus {
  level: SupportLevel;
  reason?: string;
  fix?: string;
}

export interface ServerInfo {
  engine: string;
  version: string;
  rawVersion?: string;
  readOnly: boolean;
  topology?: string;
  extra?: Record<string, string>;
}

export interface CapabilityManifest {
  connId: string;
  server: ServerInfo;
  features: Record<string, FeatureStatus>;
}

export interface CatalogPath {
  catalog?: string;
  namespace?: string;
  kind?: string;
  name?: string;
}

export interface CatalogNode {
  path: CatalogPath;
  parentName?: string;
  displayName: string;
  badges?: string[];
  actions?: string[];
  hasChildren: boolean;
  childrenCount?: number;
  meta?: Record<string, string>;
}

export interface Job {
  id: string;
  kind: string;
  title: string;
  connId: string;
  state: 'queued' | 'running' | 'done' | 'failed' | 'cancelled';
  progress: number;
  done: number;
  total: number;
  logs: string[];
  result?: unknown;
  error?: string;
  startedAt: number;
  finishedAt?: number;
}

export interface PlanStep {
  index: number;
  title: string;
  statement: string;
  lock: 'none' | 'metadata' | 'exclusive_table' | 'exclusive_db';
  note?: string;
  outsideTx?: boolean;
}

export interface ChangePlan {
  id: string;
  connId: string;
  kind: string;
  schema?: string;
  engine: string;
  env: string;
  title: string;
  targetObject?: string;
  risk: 'read' | 'low' | 'high' | 'destructive';
  confirmMode: 'none' | 'click' | 'conn_name' | 'object_name' | 'conn_and_object';
  warnings?: string[];
  prechecks?: string[];
  estimatedBytes?: number;
  steps: PlanStep[];
  combinedScript: string;
  rollbackScript?: string;
  createdAt: number;
}

export interface SelectionStats {
  cells: number;
  numeric: number;
  sum: number;
  avg: number;
  max: number;
  min: number;
}

export interface RedisSearchKeyItem {
  key: string;
  keyBase64?: string;
  type: string;
  pttlMs: number;
  slot: number;
  exactMatch?: boolean;
}

export interface RedisSearchKeysRequest {
  runId?: string;
  connId: string;
  db: string;
  query: string;
  exactOnly?: boolean;
  caseInsensitive?: boolean;
  keyType?: string;
  limit?: number;
  cursor?: string;
}

export interface RedisSearchKeysResult {
  db: string;
  pattern: string;
  serverGlob?: string;
  items: RedisSearchKeyItem[];
  nextCursor?: string;
  hasMore: boolean;
  scannedEstimate: number;
  totalDbKeys: number;
  durationMs: number;
  truncatedBy: string;
}
