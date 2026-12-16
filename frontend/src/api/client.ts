import { Call } from '@wailsio/runtime';
import type {
  CapabilityManifest,
  CatalogNode,
  CatalogPath,
  CellEnvelope,
  ChangePlan,
  CustomSnippet,
  ExecOutcome,
  HistoryEntry,
  Job,
  KeysetCursor,
  LocalSQLFile,
  Message,
  PlanResult,
  RedisSearchKeysRequest,
  RedisSearchKeysResult,
  ResultColumn,
  Row,
  SaveLocalSQLFileRequest,
  SavedQuery,
  TxStatus,
} from '../types';
import { isCellTruncated, isMySQLFamily, pgSqlNamespace, unwrapCell, usesDoubleQuoteIdent } from '../lib/cell';

export type Dialect = 'mysql' | 'mariadb' | 'postgres' | 'sqlite' | 'mongodb' | 'redis';
export type EnvTag = 'PROD' | 'STAGING' | 'DEV' | 'LOCAL';

export interface SQLiteAttachment {
  alias: string;
  filePath: string;
  readOnly: boolean;
}

export interface SQLiteConfig {
  filePath: string;
  mode: 'immutable' | 'ro' | 'rw';
  copyTempWal?: boolean;
  attachments?: SQLiteAttachment[];
}

export interface SSHTunnelConfig {
  enabled: boolean;
  host: string;
  port: number;
  user: string;
  authMethod: 'key' | 'password';
  privateKeyPath?: string;
}

export interface MongoConfig {
  uri?: string;
  authSource?: string;
  authMechanism?: string;
  replicaSet?: string;
  readPreference?: 'primary' | 'primaryPreferred' | 'secondary' | 'secondaryPreferred' | 'nearest' | string;
  maxStalenessSeconds?: number;
  directConnection?: boolean;
  srvWarning?: boolean;
}

export interface RedisConfig {
  mode?: 'standalone' | 'sentinel' | 'cluster' | string;
  uri?: string;
  addrs?: string[];
  masterName?: string;
  sentinelUser?: string;
  db?: number;
  respProtocol?: number;
  keySeparators?: string;
  scanSampleBudget?: number;
  readFromReplica?: boolean;
  addrMap?: Record<string, string>;
}

export interface ConnectionProfile {
  id: string;
  name: string;
  dialect: Dialect;
  env: EnvTag;
  host: string;
  port: number;
  user: string;
  database: string;
  databases?: string[];
  sslMode: string;
  readOnly: boolean;
  credentialRef: string;
  serverVersion?: string;
  ssh: SSHTunnelConfig;
  sqlite?: SQLiteConfig;
  mongo?: MongoConfig;
  redis?: RedisConfig;
}

export interface ConnectionSecrets {
  password?: string;
  sshPassword?: string;
  sshPassphrase?: string;
  sentinelPassword?: string;
}

export interface TestConnectionResult {
  ok: boolean;
  serverVersion: string;
  databases: string[];
  effectiveDatabase?: string;
  latencyMs: number;
  error?: string;
  walWarning?: boolean;
  walBytes?: number;
  capabilities?: CapabilityManifest;
}

export interface WhereBinding {
  param: string;
  column?: string;
  op?: string;
  type?: 'number' | 'string' | 'date' | string;
  default?: string;
  placeholder?: string;
  optional?: boolean;
}

export interface TableRouteSpec {
  strategy: string;
  params: string[];
  branches?: string[];
  whereBindings?: WhereBinding[];
}

export interface GroupColumnSummary {
  name: string;
  type: string;
  pk?: boolean;
  nullable?: boolean;
}

export interface TableGroup {
  key: string;
  displayName: string;
  kind: 'rule' | 'auto' | 'single';
  ruleId?: string;
  groupPattern?: string;
  templateName: string;
  count: number;
  sampleTables?: string[];
  route?: TableRouteSpec;
  columns?: GroupColumnSummary[];
  noPK?: boolean;
  estimatedRows?: number;
  badges?: string[];
  collectionType?: string;
  hasValidator?: boolean;
  validationLevel?: string;
  indexCount?: number;
}

export interface ColumnMeta {
  name: string;
  type: string;
  affinity?: string;
  nullable: boolean;
  primaryKey: boolean;
  uniqueKey: boolean;
  generated?: boolean;
  defaultVal?: string;
  comment?: string;
}

export interface IndexMeta {
  name: string;
  columns: string[];
  unique: boolean;
  partialWhere?: string;
  origin?: string;
  sql?: string;
}

export interface ForeignKeyMeta {
  id: number;
  columns: string[];
  refTable: string;
  refColumns: string[];
  onUpdate?: string;
  onDelete?: string;
}

export interface TriggerMeta {
  name: string;
  table: string;
  sql: string;
}

export interface TableDetail {
  schema: string;
  table: string;
  kind?: string;
  estimatedRows: number;
  primaryKeys: string[];
  uniqueKeys: string[][];
  columns: ColumnMeta[];
  indexes: IndexMeta[];
  foreignKeys?: ForeignKeyMeta[];
  triggers?: TriggerMeta[];
  noPK: boolean;
  strict?: boolean;
  withoutRowId?: boolean;
  virtualModule?: string;
  shadowTables?: string[];
  ddl?: string;
}

export interface InspectorIndexStat {
  name: string;
  columns: string[];
  unique: boolean;
  primary?: boolean;
  indexType?: string;
  visible: boolean;
  valid: boolean;
  sizeBytes?: number;
  scanCount?: number;
  unused?: boolean;
  redundantOf?: string;
  partialWhere?: string;
  definition?: string;
  dropHintSql?: string;
  rebuildHintSql?: string;
}

export interface InspectorPartitionNode {
  name: string;
  parent?: string;
  strategy?: string;
  expression?: string;
  bound?: string;
  rows: number;
  dataBytes: number;
  indexBytes: number;
  isMaxValue?: boolean;
}

export interface CheckConstraintItem {
  name: string;
  expression: string;
}

export interface RLSPolicyItem {
  name: string;
  command: string;
  permissive: boolean;
  roles: string[];
  usingExpr?: string;
  checkExpr?: string;
}

export interface ObjectDetail extends TableDetail {
  engine: Dialect;
  engineMeta?: Record<string, string>;
  createSql?: string;
  schemaFingerprint?: string;
  inspectedAt?: string;
  fromCache?: boolean;
  partialCache?: boolean;
  partitionCount?: number;
  indexStats?: InspectorIndexStat[];
  indexCaveats?: string[];
  partitions?: InspectorPartitionNode[];
  checkConstraints?: CheckConstraintItem[];
  rlsPolicies?: RLSPolicyItem[];
  rlsEnabled?: boolean;
  rlsForced?: boolean;
  storageSummary?: Record<string, string>;
  partitionIndexHelperSql?: string;
}

export interface ObjectStalenessResult {
  schema: string;
  table: string;
  cachedFingerprint: string;
  remoteFingerprint: string;
  changed: boolean;
  notFound?: boolean;
  checkedAt: string;
  durationMs: number;
}

export interface CatalogProperty {
  key: string;
  label: string;
  value: string;
  mono?: boolean;
}

export interface CatalogChildSummary {
  name: string;
  kind: 'schema' | 'extension' | 'collation' | string;
  owner?: string;
  tableCount?: number;
  sizeBytes?: number;
  extra?: string;
}

export interface CatalogContainerDetail {
  engine: Dialect;
  kind: 'database' | 'schema' | string;
  catalog: string;
  namespace?: string;
  displayName: string;
  owner?: string;
  encoding?: string;
  collation?: string;
  ctype?: string;
  tablespace?: string;
  sizeBytes?: number;
  dataBytes?: number;
  indexBytes?: number;
  freeBytes?: number;
  tableCount: number;
  viewCount: number;
  matViewCount?: number;
  routineCount?: number;
  sequenceCount?: number;
  triggerCount?: number;
  indexCount?: number;
  objectCount?: number;
  schemaCount?: number;
  activeBackends?: number;
  connLimit?: number;
  properties: CatalogProperty[];
  children?: CatalogChildSummary[];
  extensions?: CatalogChildSummary[];
  createSql: string;
  warnings?: string[];
  inspectedAt: string;
  durationMs: number;
}

export interface CreateCatalogContainerRequest {
  connId: string;
  kind: 'database' | 'schema' | 'collection';
  catalog?: string;
  name: string;
  ifNotExists?: boolean;
  charset?: string;
  collation?: string;
  owner?: string;
  encoding?: string;
  lcCollate?: string;
  lcCtype?: string;
  template?: string;
  tablespace?: string;
  connLimit?: number;
  comment?: string;
  capped?: boolean;
  maxBytes?: number;
  maxDocuments?: number;
}

export interface SettingItem {
  name: string;
  value: string;
  sessionValue?: string;
  sessionDiff?: boolean;
  unit?: string;
  scope: string;
  source?: string;
  pendingRestart?: boolean;
  mutable: boolean;
  needsVacuum?: boolean;
  description?: string;
}

export interface OverviewBadge {
  label: string;
  tone: 'ok' | 'warn' | 'danger' | 'info' | 'muted' | string;
}

export interface OverviewKPI {
  key: string;
  label: string;
  value: string;
  badge?: string;
  badgeTone?: string;
  barPct: number;
  barTone: string;
}

export interface OverviewKV {
  key: string;
  label: string;
  value: string;
  fullText?: string;
  tone?: string;
  copyable?: boolean;
}

export interface OverviewSection {
  id: 'server' | 'memory' | 'traffic' | string;
  title: string;
  linkText?: string;
  linkDest?: 'settings' | 'capacity' | 'sessions' | 'replication' | string;
  items: OverviewKV[];
}

export interface StatusCounterItem {
  name: string;
  category: string;
  value: string;
  numValue?: number;
  unit?: 'bytes' | 'count' | 'usec' | 'pct' | string;
}

export interface CommandStatItem {
  command: string;
  calls: number;
  sharePct: number;
  avgUsec?: number;
  totalUsec?: number;
}

export interface DatabaseSummaryItem {
  name: string;
  objectCount: number;
  expires?: number;
  immortalPct?: number;
  avgTtlMs?: number;
  dataBytes?: number;
  indexBytes?: number;
  totalBytes?: number;
  sharePct: number;
  charset?: string;
  collation?: string;
  owner?: string;
  activeConns?: number;
  cacheHitPct?: number;
  extra?: string;
}

export interface ServerOverviewReport {
  connId: string;
  engine: string;
  flavor?: string;
  version: string;
  rawVersion?: string;
  topology?: string;
  roleBadge?: string;
  readOnly: boolean;
  tlsVersion?: string;
  protocolBadge?: string;
  hostDisplay: string;
  os?: string;
  arch?: string;
  pid?: string;
  uptimeSec: number;
  serverId?: string;
  collectedAt: string;
  collectedUnixMs: number;
  durationMs: number;
  databaseCount: number;
  variableCount: number;
  statusCount: number;
  processCount: number;
  commandCount: number;
  kpis: OverviewKPI[];
  sections: OverviewSection[];
  flags: OverviewBadge[];
  databases: DatabaseSummaryItem[];
  databasesLoaded: boolean;
  databasesAt?: string;
  commands: CommandStatItem[];
  statusCounters: StatusCounterItem[];
  rateCounters?: Record<string, number>;
  warnings?: string[];
}

export interface ServerDatabasesReport {
  connId: string;
  engine: string;
  databases: DatabaseSummaryItem[];
  collectedAt: string;
  durationMs: number;
  warnings?: string[];
}

// ---------- Phase 6: MySQL & PostgreSQL Deep DBA Types ----------

export interface LockTreeNode {
  session: SessionInfo & { blockedBy?: number[] };
  isRoot?: boolean;
  depth: number;
  blockedByPid?: number;
  lockKind?: string;
  lockMode?: string;
  lockObject?: string;
  waitSec?: number;
  blockedCount: number;
  maxWaitSec: number;
  foldedCount?: number;
  children?: LockTreeNode[];
}

export interface LockGraph {
  connId: string;
  engine: Dialect;
  totalWaiters: number;
  totalRoots: number;
  cycleDetected?: boolean;
  degraded?: boolean;
  warnings?: string[];
  fixSql?: string;
  roots: LockTreeNode[];
}

export interface TopSQLRow {
  key: string;
  schema?: string;
  digestId: string;
  digestText: string;
  sampleSql?: string;
  calls: number;
  totalMs: number;
  meanMs: number;
  maxMs: number;
  rowsSent: number;
  rowsExamined: number;
  sharedHitBlks?: number;
  physReadBlks?: number;
  hitRatioPct: number;
  tempWritten?: number;
  tmpDiskTables?: number;
  noIndexUsed?: number;
  mergedShards?: number;
  shardChildren?: TopSQLRow[];
}

export interface TopSQLSnapshot {
  connId: string;
  engine: Dialect;
  isDelta: boolean;
  hasBaseline: boolean;
  windowSec?: number;
  baselineAt?: number;
  collectedAt: number;
  evictedNotice?: string;
  degraded?: boolean;
  warnings?: string[];
  fixSql?: string;
  rows: TopSQLRow[];
}

export interface DeadlockLockDesc {
  lockType: string;
  spaceId?: string;
  pageNo?: string;
  nBits?: string;
  indexName?: string;
  schema?: string;
  table?: string;
  partition?: string;
  trxId?: string;
  lockMode: string;
  raw: string;
}

export interface DeadlockTx {
  index: number;
  trxId: string;
  activeSec: number;
  action?: string;
  threadId: number;
  osThread?: string;
  queryId?: number;
  host?: string;
  user?: string;
  tablesInUse?: number;
  tablesLocked?: number;
  lockStructs?: number;
  rowLocks?: number;
  undoEntries?: number;
  sql: string;
  holds: DeadlockLockDesc[];
  waits?: DeadlockLockDesc;
  isVictim: boolean;
}

export interface DeadlockReport {
  connId?: string;
  hasDeadlock: boolean;
  detectedAt?: string;
  victimTx?: number;
  transactions: DeadlockTx[];
  rawSection?: string;
  printAllDeadlocks?: string;
  degraded?: boolean;
  warnings?: string[];
  fixSql?: string;
}

export interface MySQLPartitionItem {
  name: string;
  ordinal: number;
  description: string;
  tableRows: number;
  dataBytes: number;
  indexBytes: number;
  isMaxValue: boolean;
}

export interface MySQLPartitionTable {
  schema: string;
  table: string;
  method: string;
  expression: string;
  totalRows: number;
  totalBytes: number;
  hasMaxValue: boolean;
  hasNonEmptyMaxValue: boolean;
  partitions: MySQLPartitionItem[];
}

export interface MySQLStorageReport {
  bufferPoolHitRatio: number;
  bufferPoolBytes: number;
  dirtyPageRatio: number;
  dirtyBytes: number;
  historyListLength?: number;
  historyLevel: 'ok' | 'warn' | 'danger' | 'unknown';
  redoCapacityBytes: number;
  checkpointAgeBytes?: number;
  checkpointPct?: number;
  checkpointLevel: 'ok' | 'warn' | 'danger' | 'unknown';
  binlogFormat?: string;
  degradedProcessPriv?: boolean;
  warnings?: string[];
  fixSql?: string;
  partitionTables: MySQLPartitionTable[];
}

export interface PGXminBlocker {
  kind: 'backend' | 'prepared' | 'slot' | 'standby';
  id: string;
  user?: string;
  appName?: string;
  state?: string;
  xminAge: number;
  durationSec?: number;
  detail?: string;
  actionHint: string;
  fixSql?: string;
}

export interface PGTableBloatRow {
  relation: string;
  xidAge: number;
  mxidAge: number;
  liveTuples: number;
  deadTuples: number;
  deadRatioPct: number;
  heapBytes: number;
  toastBytes: number;
  indexBytes: number;
  estBloatBytes: number;
  lastAutovacuum?: string;
  lastVacuum?: string;
  autovacCount: number;
  vacuumSql: string;
  freezeSql: string;
  repackCommand: string;
}

export interface PGProgressRow {
  kind: 'vacuum' | 'create_index';
  pid: number;
  relation: string;
  phase: string;
  doneBlocks: number;
  totalBlocks: number;
  progressPct: number;
  extra?: string;
}

export interface PGStorageReport {
  database: string;
  serverVersion: string;
  xidAge: number;
  mxidAge: number;
  autovacFreezeMaxAge: number;
  freezeMaxPct: number;
  hardLimitPct: number;
  xidLevel: 'ok' | 'warn' | 'danger';
  totalDeadTuples: number;
  totalEstBloatBytes: number;
  activeAutovacuum: number;
  autovacuumMaxWorkers: number;
  xminBlockers: PGXminBlocker[];
  tables: PGTableBloatRow[];
  progress: PGProgressRow[];
  estimateNote: string;
  degraded?: boolean;
  warnings?: string[];
  fixSql?: string;
}

export interface MongoShardStat {
  shardName: string;
  dataBytes: number;
  chunkCount: number;
  jumboCount: number;
  skewFactor: number;
}

export interface MongoShardedCollectionInfo {
  namespace: string;
  shardKey: string;
  unique: boolean;
  skewRatio: number;
  totalBytes: number;
  totalJumbo: number;
  shards: MongoShardStat[];
}

export interface MongoStorageReport {
  topology: string;
  cacheUsedBytes: number;
  cacheMaxBytes: number;
  cacheDirtyBytes: number;
  dirtyPct: number;
  evictionTriggerPct: number;
  readTicketsAvail: number;
  readTicketsTotal: number;
  writeTicketsAvail: number;
  writeTicketsTotal: number;
  ticketSource: string;
  balancerEnabled: boolean;
  balancerState?: string;
  activeWindow?: string;
  oplogWindowHours: number;
  oplogMaxBytes: number;
  oplogUsedBytes: number;
  shardedCollections?: MongoShardedCollectionInfo[];
  warnings?: string[];
}

export interface RedisDBKeyspace {
  db: string;
  keys: number;
  expires: number;
  avgTtlMs: number;
}

export interface RedisShardStat {
  nodeId: string;
  addr: string;
  slots: string;
  slotCount: number;
  keys: number;
  usedBytes: number;
}

export interface RedisStorageReport {
  mode: string;
  usedMemoryBytes: number;
  usedMemoryRssBytes: number;
  usedMemoryPeakBytes: number;
  usedMemoryDatasetBytes: number;
  maxMemoryBytes: number;
  maxMemoryPolicy: string;
  fragmentationRatio: number;
  allocatorFragRatio: number;
  evictedKeys: number;
  expiredKeys: number;
  keyspaceHits: number;
  keyspaceMisses: number;
  hitRatePct: number;
  keyspace: RedisDBKeyspace[];
  clusterShards?: RedisShardStat[];
}

export interface StorageReport {
  connId: string;
  schema: string;
  engine: Dialect;
  mysql?: MySQLStorageReport;
  postgres?: PGStorageReport;
  sqlite?: SQLiteFileReport;
  mongo?: MongoStorageReport;
  redis?: RedisStorageReport;
}

export interface OnlineDDLClauseResult {
  clause: string;
  algorithm: 'INSTANT' | 'INPLACE' | 'COPY';
  lock: 'NONE' | 'SHARED' | 'EXCLUSIVE';
  rebuildsTable?: boolean;
  reason: string;
}

export interface OnlineDDLPrecheck {
  schema: string;
  table: string;
  serverVersion: string;
  totalRowVersions: number;
  tableBytes: number;
  estimatedRows: number;
  overallAlgorithm: 'INSTANT' | 'INPLACE' | 'COPY';
  overallLock: 'NONE' | 'SHARED' | 'EXCLUSIVE';
  clauses: OnlineDDLClauseResult[];
  recommendedSql: string;
  prodBlocked: boolean;
  warnings?: string[];
  ghostCommand?: string;
  ghostUnavailableReason?: string;
  ptOscCommand?: string;
}

export interface SettingDiffItem {
  name: string;
  valueA: string;
  unitA?: string;
  valueB: string;
  unitB?: string;
  normalizedA?: string;
  normalizedB?: string;
  different: boolean;
  unitEquivalent?: boolean;
  missingInA?: boolean;
  missingInB?: boolean;
  ignored?: boolean;
  description?: string;
}

export interface SettingsDiffReport {
  connA: string;
  connB: string;
  engine: Dialect;
  totalCount: number;
  diffCount: number;
  ignoreList: string[];
  items: SettingDiffItem[];
}

export interface MySQLReplicaWorker {
  channelName: string;
  workerId: number;
  threadId?: number;
  serviceState: string;
  lastAppliedGtid?: string;
  lastErrorNumber?: number;
  lastErrorMsg?: string;
}

export interface MySQLReplInfo {
  isReplica: boolean;
  channelName?: string;
  sourceHost?: string;
  sourcePort?: number;
  sourceUser?: string;
  ioRunning?: string;
  sqlRunning?: string;
  secondsBehind?: number;
  lagStatus: string;
  sourceLogFile?: string;
  readSourceLogPos?: number;
  relayLogFile?: string;
  execSourceLogPos?: number;
  retrievedGtidSet?: string;
  executedGtidSet?: string;
  gtidGap?: string;
  lastErrno?: number;
  lastError?: string;
  workers?: MySQLReplicaWorker[];
  connectedReplicas?: { serverId: number; host: string; port: number; uuid?: string }[];
}

export interface PGReplicationSlot {
  slotName: string;
  plugin?: string;
  slotType: string;
  database?: string;
  active: boolean;
  walStatus?: string;
  safeWalSize?: number;
  retainedWalBytes: number;
  xminAge?: number;
  zombie: boolean;
}

export interface PGStandbyReplica {
  pid: number;
  user: string;
  applicationName: string;
  clientAddr: string;
  state: string;
  syncState: string;
  replayLagBytes: number;
  writeLag?: string;
  flushLag?: string;
  replayLag?: string;
}

export interface PGReplInfo {
  inRecovery: boolean;
  currentLsn?: string;
  slots: PGReplicationSlot[];
  standbys: PGStandbyReplica[];
}

export interface ControlScript {
  title: string;
  description: string;
  dangerNote?: string;
  sql: string;
}

export interface MongoReplMember {
  id: number;
  name: string;
  stateStr: string;
  health: number;
  optimeDate?: string;
  lagSec: number;
  lastHeartbeat?: string;
  syncSourceHost?: string;
}

export interface MongoReplInfo {
  setName: string;
  oplogWindowHours: number;
  oplogMaxBytes: number;
  oplogUsedBytes: number;
  members: MongoReplMember[];
}

export interface RedisReplicaPeer {
  id: string;
  ip: string;
  port: number;
  state: string;
  offset: number;
  lagSec: number;
}

export interface RedisClusterNodeItem {
  nodeId: string;
  addr: string;
  flags: string;
  role: string;
  masterId?: string;
  linkState: string;
  slots?: string;
  slotCount?: number;
  pingSentMs?: number;
  pongRecvMs?: number;
}

export interface RedisReplInfo {
  mode: string;
  role: string;
  masterHost?: string;
  masterPort?: number;
  masterLinkStatus?: string;
  masterReplOffset: number;
  connectedSlaves: number;
  replBacklogActive: boolean;
  replBacklogSize: number;
  replicas: RedisReplicaPeer[];
  clusterNodes?: RedisClusterNodeItem[];
}

export interface RedisPrefixStat {
  prefix: string;
  sampledKeys: number;
  memoryBytes: number;
  avgBytes: number;
  noTtlCount: number;
  expiringCount: number;
  types: Record<string, number>;
}

export interface RedisKeyProfileReport {
  profileId: string;
  connId: string;
  db: string;
  pattern: string;
  sampledKeys: number;
  totalBytes: number;
  prefixes: RedisPrefixStat[];
  durationMs: number;
}

export interface RedisBigKeyItem {
  key: string;
  type: string;
  encoding?: string;
  memoryBytes: number;
  length: number;
  pttlMs: number;
  slot: number;
}

export interface RedisBigKeyReport {
  scanId: string;
  connId: string;
  db: string;
  pattern: string;
  sampledKeys: number;
  topByBytes: RedisBigKeyItem[];
  topByLength: RedisBigKeyItem[];
  durationMs: number;
  profile?: RedisKeyProfileReport;
}

export interface RedisDBScanState {
  connId: string;
  db: string;
  profileReport?: RedisKeyProfileReport;
  bigKeyReport?: RedisBigKeyReport;
  profileJob?: Job;
  bigKeyJob?: Job;
}

export interface ReplicationReport {
  connId: string;
  engine: Dialect;
  role: string;
  degraded?: boolean;
  warnings?: string[];
  fixSql?: string;
  mysql?: MySQLReplInfo;
  postgres?: PGReplInfo;
  mongo?: MongoReplInfo;
  redis?: RedisReplInfo;
  controlTemplates?: ControlScript[];
}

export interface PrivilegeRiskItem {
  severity: 'high' | 'warn' | 'info';
  subject: string;
  title: string;
  detail: string;
  fixSql?: string;
}

export interface PrivilegeAccount {
  name: string;
  host?: string;
  authPlugin?: string;
  emptyPassword?: boolean;
  locked?: boolean;
  superOrAdmin: boolean;
  canWrite?: boolean;
  canLogin: boolean;
  bypassRls?: boolean;
  replication?: boolean;
  grantOption?: boolean;
  memberOf?: string[];
  summary: string;
  risks?: string[];
}

export interface PGHBARule {
  lineNumber: number;
  type: string;
  database: string[];
  userName: string[];
  address?: string;
  authMethod: string;
  error?: string;
}

export interface PrivilegeMatrix {
  connId: string;
  engine: Dialect;
  degraded?: boolean;
  warnings?: string[];
  fixSql?: string;
  accounts: PrivilegeAccount[];
  risks: PrivilegeRiskItem[];
  hbaRules?: PGHBARule[];
}

export interface HealthCheckItem {
  id: string;
  title: string;
  status: 'ok' | 'warn' | 'error';
  summary: string;
  messages?: string[];
}

export interface ForeignKeyViolation {
  table: string;
  rowId?: number;
  withoutRowId?: boolean;
  parent: string;
  fkId: number;
  jumpSql: string;
}

export interface HealthReport {
  connId: string;
  schema: string;
  engine: Dialect;
  checkedAt: string;
  durationMs: number;
  items: HealthCheckItem[];
  fkViolations?: ForeignKeyViolation[];
}

export interface SQLiteFileReport {
  connId: string;
  schema: string;
  filePath: string;
  openMode: string;
  effectiveMode: string;
  mainBytes: number;
  walBytes: number;
  shmBytes: number;
  pageSize: number;
  pageCount: number;
  freelistCount: number;
  logicalBytes: number;
  freeBytes: number;
  freeRatio: number;
  journalMode: string;
  autoVacuum: number;
  userVersion: number;
  applicationId: number;
  hasUnmergedWal: boolean;
  walWarning?: string;
}

export interface SQLiteCheckpointResult {
  mode: string;
  busy: number;
  log: number;
  checkpointed: number;
  durationMs: number;
}

export interface DbstatRow {
  name: string;
  objType: 'table' | 'index' | string;
  tableName?: string;
  totalPages: number;
  leafPages: number;
  interiorPages: number;
  overflowPages: number;
  totalBytes: number;
  payloadBytes: number;
  unusedBytes: number;
  fillRatio: number;
  overflowRatio: number;
  highOverflow: boolean;
}

export interface AffinityColumnReport {
  column: string;
  declaredType: string;
  affinity: string;
  counts: Record<string, number>;
  totalScanned: number;
  driftCount: number;
  locateDriftSql?: string;
}

export interface AffinityScanResult {
  schema: string;
  table: string;
  mode: 'sample' | 'full';
  columns: AffinityColumnReport[];
  durationMs: number;
}

export interface RebuildColumnSpec {
  name: string;
  sourceColumn?: string;
  type: string;
  notNull: boolean;
  defaultExpr?: string;
  primaryKey?: number;
  unique?: boolean;
  checkExpr?: string;
  castMode?: '' | 'cast' | 'null_on_fail';
}

export interface RebuildRequest {
  schema: string;
  table: string;
  columns: RebuildColumnSpec[];
  foreignKeys?: ForeignKeyMeta[];
  strict: boolean;
  withoutRowId: boolean;
}

export interface SyncCatalogResult {
  totalTables: number;
  totalGroups: number;
  durationMs: number;
}

export interface CatalogDriftResult {
  connId: string;
  schema: string;
  cachedCount: number;
  remoteCount: number;
  delta: number;
  changed: boolean;
  neverSynced: boolean;
  remoteFingerprint?: string;
  lastSyncedAt?: string;
  durationMs: number;
}

export interface CatalogDiffGroup {
  groupKey: string;
  displayName: string;
  kind: 'rule' | 'auto' | 'single';
  added?: string[];
  removed?: string[];
}

export interface CatalogDiffResult {
  connId: string;
  schema: string;
  cachedCount: number;
  remoteCount: number;
  addedTotal: number;
  removedTotal: number;
  remoteFingerprint?: string;
  lastSyncedAt?: string;
  groups: CatalogDiffGroup[];
  truncated?: boolean;
  durationMs: number;
}

export interface SearchHit {
  tableName: string;
  groupKey: string;
}

export interface SearchCatalogResult {
  hits: SearchHit[];
  total: number;
  durationMs: number;
}

export interface UpdateSQLRequest {
  dialect: Dialect;
  schema: string;
  table: string;
  targetColumn: string;
  newValue: unknown;
  hasNewValue: boolean;
  rowValues: Record<string, unknown>;
  primaryKeys: string[];
  uniqueKeys: string[][];
  rawNumericCols?: Record<string, boolean>;
}

export interface DeleteSQLRequest {
  dialect: Dialect;
  schema: string;
  table: string;
  rowValues: Record<string, unknown>;
  primaryKeys: string[];
  uniqueKeys: string[][];
  rawNumericCols?: Record<string, boolean>;
}

export interface UpdateSQLResult {
  sql: string;
  keySource: 'primary_key' | 'unique_key' | 'manual';
  needsManualWhere: boolean;
}

export interface AppInfo {
  name: string;
  version: string;
  license: string;
  mode: string;
  credBackend?: string;
  dataDir?: string;
  osLocale?: string;
  locale?: string;
}

export interface RoutePreviewResult {
  total: number;
  hits: number;
  tables: string[];
  missing: number;
  complete: boolean;
  note?: string;
}

export interface RuleMatchSummary {
  id: string;
  logicalTable: string;
  displayName?: string;
  groupPattern: string;
  strategy: string;
  params: string[];
  matchedCount: number;
  sampleTables?: string[];
}

export interface PackInspection {
  version: number;
  name: string;
  totalTables: number;
  matchedTables: number;
  unmatchedShardedGroups: number;
  unmatchedShardedTables: number;
  rules: RuleMatchSummary[];
}

export interface RuleDraft {
  logicalTable: string;
  template: string;
  kind: string;
  tableCount: number;
  sampleTables?: string[];
  inferredColumn: string;
  secondaryColumn?: string;
  candidateColumns?: string[];
  alreadyConfigured: boolean;
}

export interface ShardSizeEntry {
  table: string;
  estimatedRows: number;
  dataBytes: number;
  indexBytes: number;
  freeBytes: number;
}

export interface ShardSkew {
  maxTable: string;
  maxBytes: number;
  minTable: string;
  minBytes: number;
  medianBytes: number;
  skewRatio: number;
}

export interface CapacityGroupStat {
  groupKey: string;
  schema: string;
  tableCount: number;
  estimatedRows: number;
  dataBytes: number;
  indexBytes: number;
  freeBytes: number;
  skew?: ShardSkew;
  topShards?: ShardSizeEntry[];
}

export interface ReclaimableInfo {
  schema: string;
  table: string;
  fileBytes: number;
  freeBytes: number;
  maintenanceSql: string;
}

export interface CollationStat {
  name: string;
  tables: number;
  bytes: number;
}

export interface DiagnosticItem {
  id: string;
  severity: 'crit' | 'warn' | 'notice' | 'ok';
  title: string;
  summary: string;
  count: number;
  samples?: string[];
}

export interface CapacitySnapshot {
  connectionId: string;
  schema: string;
  collectedAt: string;
  durationSec: number;
  totalTables: number;
  totalGroups: number;
  dataBytes: number;
  indexBytes: number;
  diskFileBytes: number;
  freeBytes: number;
  logBytes: number;
  delta24hBytes?: number;
  delta7dBytes?: number;
  groups: CapacityGroupStat[];
  reclaimableTop: ReclaimableInfo[];
  collations: CollationStat[];
  diagnostics: DiagnosticItem[];
  warnings?: string[];
}

export interface CapacityPoint {
  collectedAt: string;
  dataBytes: number;
  indexBytes: number;
  freeBytes: number;
}

export interface SessionInfo {
  id: number;
  opId?: string;
  user: string;
  host: string;
  appName?: string;
  db: string;
  command: string;
  state: string;
  durationSec: number;
  txAgeSec?: number;
  sql: string;
  planSummary?: string;
  waitingForLock?: boolean;
  progressDone?: number;
  progressTotal?: number;
}

export interface LockWaitInfo {
  waiterPid: number;
  waiterUser: string;
  waiterSql: string;
  waitSec: number;
  blockerPid: number;
  blockerUser: string;
  blockerSql: string;
  lockObject: string;
  lockType: string;
}

export interface MongoLiveMetrics {
  activeOps: number;
  dirtyPct: number;
  cacheUsedPct: number;
  readTicketsAvail: number;
  readTicketsTotal: number;
  writeTicketsAvail: number;
  writeTicketsTotal: number;
  ticketSource?: string;
}

export interface MonitorSnapshot {
  sessions: SessionInfo[];
  locks: LockWaitInfo[];
  warnings?: string[];
  mongoMetrics?: MongoLiveMetrics;
}

export interface ExportRequest {
  connId: string;
  schema: string;
  sql: string;
  tableName?: string;
  format: 'csv' | 'jsonl' | 'ejson' | 'json' | 'sql' | 'redis';
  outputPath?: string;
  includeBom?: boolean;
  maxRows?: number;
  sqlBatchSize?: number;
}

export interface ExportStatus {
  jobId: string;
  state: 'running' | 'done' | 'cancelled' | 'error';
  rowsWritten: number;
  bytesWritten: number;
  outputPath: string;
  elapsedMs: number;
  error?: string;
}

const SERVICE = 'github.com/haloka/TableFold/internal/app.TableFoldService';

let currentClientLocale = 'en';
let clientTranslator: (key: string, params?: Record<string, string | number>) => string = (key) => {
  if (key === 'common.authTokenPrompt') {
    return 'TableFold server requires an access token (TABLEFOLD_AUTH_TOKEN / startup log token):';
  }
  if (key === 'common.exportFailedHttp') {
    return 'Export failed';
  }
  return key;
};

export function setClientLocale(locale: string): void {
  currentClientLocale = locale || 'en';
}

export function setClientTranslator(fn: (key: string, params?: Record<string, string | number>) => string): void {
  clientTranslator = fn;
}

function withLocaleHeaders(init?: RequestInit): RequestInit {
  const headers = new Headers(init?.headers);
  headers.set('X-TableFold-Locale', currentClientLocale);
  return { ...init, headers };
}

export async function syncBackendLocale(locale: string): Promise<void> {
  if (!isWailsRuntime()) return;
  try {
    await Call.ByName(`${SERVICE}.SetLocale`, locale);
  } catch {
    // Ignore in preview mode or when backend method is unavailable
  }
}

export function isWailsRuntime(): boolean {
  return typeof window !== 'undefined' && Boolean((window as unknown as Record<string, unknown>)._wails);
}

let authLoginPromise: Promise<boolean> | null = null;

async function ensureServerToken(): Promise<boolean> {
  if (authLoginPromise) return authLoginPromise;
  authLoginPromise = (async () => {
    const token = window.prompt(clientTranslator('common.authTokenPrompt'));
    if (!token) return false;
    const res = await fetch(
      '/api/auth/login',
      withLocaleHeaders({
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ token: token.trim() }),
      })
    );
    return res.ok;
  })().finally(() => {
    authLoginPromise = null;
  });
  return authLoginPromise;
}

async function rpc<T>(method: string, args: unknown[], httpPath: string, httpInit?: RequestInit): Promise<T> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.${method}`, ...args);
  }
  const init = withLocaleHeaders(httpInit);
  let res = await fetch(httpPath, init);
  if (res.status === 401) {
    const loggedIn = await ensureServerToken();
    if (loggedIn) {
      res = await fetch(httpPath, init);
    }
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(data.error || `HTTP ${res.status}`);
  }
  return data as T;
}

// ---------- App & Connections ----------

export async function fetchAppInfo(): Promise<AppInfo> {
  try {
    return await rpc<AppInfo>('AppInfo', [], '/api/info');
  } catch {
    return { name: 'TableFold', version: '0.1.0-dev', license: 'GPL-3.0-or-later', mode: 'preview' };
  }
}

export async function listConnections(): Promise<ConnectionProfile[]> {
  return (await rpc<ConnectionProfile[] | null>('ListConnections', [], '/api/connections')) ?? [];
}

export async function saveConnection(profile: ConnectionProfile, secrets: ConnectionSecrets): Promise<ConnectionProfile> {
  const payload = { profile, secrets };
  return rpc<ConnectionProfile>('SaveConnection', [payload], '/api/connections', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteConnection(id: string): Promise<void> {
  await rpc('DeleteConnection', [id], `/api/connections/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export async function testConnection(profile: ConnectionProfile, secrets: ConnectionSecrets): Promise<TestConnectionResult> {
  const payload = { profile, secrets };
  return rpc<TestConnectionResult>('TestConnection', [payload], '/api/connections/test', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function listDatabases(connId: string): Promise<string[]> {
  return (await rpc<string[] | null>('ListDatabases', [connId], `/api/connections/${encodeURIComponent(connId)}/dbs`)) ?? [];
}

// ---------- Catalog ----------

export async function syncCatalog(connId: string, schema: string): Promise<SyncCatalogResult> {
  return rpc<SyncCatalogResult>('SyncCatalog', [connId, schema], '/api/catalog/sync', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema }),
  });
}

export async function listGroups(connId: string, schema: string): Promise<TableGroup[]> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return (await rpc<TableGroup[] | null>('ListGroups', [connId, schema], `/api/catalog/groups?${qs}`)) ?? [];
}

export async function checkCatalogDrift(connId: string, schema: string): Promise<CatalogDriftResult> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return rpc<CatalogDriftResult>('CheckCatalogDrift', [connId, schema], `/api/catalog/drift?${qs}`);
}

export async function inspectCatalogDiff(connId: string, schema: string): Promise<CatalogDiffResult> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return rpc<CatalogDiffResult>('InspectCatalogDiff', [connId, schema], `/api/catalog/diff?${qs}`);
}

export async function listGroupShards(req: {
  connId: string;
  schema: string;
  groupKey: string;
  filter: string;
  offset: number;
  limit: number;
}): Promise<{ shards: string[]; total: number }> {
  return rpc('ListGroupShards', [req], '/api/catalog/shards', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function searchCatalog(req: { connId: string; schema: string; query: string; limit: number }): Promise<SearchCatalogResult> {
  return rpc<SearchCatalogResult>('SearchCatalog', [req], '/api/catalog/search', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function getGroupSchema(connId: string, schema: string, groupKey: string, refresh = false): Promise<TableDetail> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}&groupKey=${encodeURIComponent(groupKey)}&refresh=${refresh}`;
  return rpc<TableDetail>('GetGroupSchema', [connId, schema, groupKey, refresh], `/api/catalog/schema?${qs}`);
}

// ---------- Query, Keyset, Safe Edits, Tx ----------

export async function executeScriptBackend(req: {
  runId: string;
  tabId: string;
  connId: string;
  schema: string;
  sql: string;
  limit: number;
  txMode: 'auto' | 'manual';
  includePlan: boolean;
  concurrency?: number;
  confirmFanout?: boolean;
}): Promise<ExecOutcome> {
  return rpc<ExecOutcome>('ExecuteScript', [req], '/api/query/exec', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function loadMoreKeysetBackend(cursor: KeysetCursor): Promise<{ rows: Row[]; cursor?: KeysetCursor; hasMore: boolean; durationMs: number }> {
  return rpc('LoadMoreKeyset', [cursor], '/api/query/more', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(cursor),
  });
}

export async function exactCountBackend(connId: string, schema: string, baseSql: string): Promise<{ count: number; durationMs: number }> {
  const payload = { connId, schema, baseSql };
  return rpc('ExactCount', [payload], '/api/query/count', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function cancelQueryBackend(runId: string): Promise<void> {
  try {
    await rpc('CancelQuery', [runId], '/api/query/cancel', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ runId }),
    });
  } catch {
    // ignore
  }
}

export async function explainBackend(req: {
  connId: string;
  schema: string;
  stmtLabel: string;
  sql: string;
  mode: 'estimate' | 'analyze';
}): Promise<PlanResult> {
  return rpc<PlanResult>('ExplainStatement', [req], '/api/query/explain', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function applyEditsBackend(connId: string, schema: string, sqls: string[]): Promise<Message> {
  const payload = { connId, schema, sqls };
  return rpc<Message>('ApplyEdits', [payload], '/api/query/apply-edits', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function commitTxBackend(tabId: string): Promise<TxStatus> {
  if (isWailsRuntime()) {
    await Call.ByName(`${SERVICE}.CommitTx`, tabId);
    return await Call.ByName(`${SERVICE}.TxStatus`, tabId);
  }
  return rpc<TxStatus>('CommitTx', [tabId], '/api/tx/commit', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ tabId }),
  });
}

export async function rollbackTxBackend(tabId: string): Promise<TxStatus> {
  if (isWailsRuntime()) {
    await Call.ByName(`${SERVICE}.RollbackTx`, tabId);
    return await Call.ByName(`${SERVICE}.TxStatus`, tabId);
  }
  return rpc<TxStatus>('RollbackTx', [tabId], '/api/tx/rollback', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ tabId }),
  });
}

export async function listQueryHistoryBackend(limit = 200): Promise<HistoryEntry[]> {
  return (await rpc<HistoryEntry[] | null>('ListQueryHistory', [limit], `/api/history?limit=${limit}`)) ?? [];
}

export async function clearQueryHistoryBackend(): Promise<void> {
  await rpc('ClearQueryHistory', [], '/api/history', { method: 'DELETE' });
}

export async function generateSafeUpdateSQL(req: UpdateSQLRequest): Promise<UpdateSQLResult> {
  try {
    return await rpc<UpdateSQLResult>('GenerateSafeUpdateSQL', [req], '/api/sql/safe-update', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(req),
    });
  } catch {
    return localSafeUpdateFallback(req);
  }
}

export async function generateSafeDeleteSQL(req: DeleteSQLRequest): Promise<UpdateSQLResult> {
  try {
    return await rpc<UpdateSQLResult>('GenerateSafeDeleteSQL', [req], '/api/sql/safe-delete', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(req),
    });
  } catch {
    return localSafeDeleteFallback(req);
  }
}

// ---------- Sharding Rules ----------

export interface SavedRulePackInfo {
  connId: string;
  connName: string;
  env: EnvTag | string;
  schema: string;
  packName: string;
  ruleCount: number;
  updatedAt: string;
}

export async function getRulePackYAML(connId: string, schema: string): Promise<string> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.GetRulePackYAML`, connId, schema);
  }
  const params = new URLSearchParams({ connId, schema });
  const data = await rpc<{ yaml: string }>('GetRulePackYAML', [connId, schema], `/api/rules?${params.toString()}`);
  return data.yaml ?? '';
}

export async function saveRulePackYAML(connId: string, schema: string, yamlText: string): Promise<{ ok: boolean; message: string }> {
  try {
    const pack = await rpc<{ name?: string; rules?: unknown[] }>('SaveRulePackYAML', [connId, schema, yamlText], '/api/rules', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ connId, schema, yaml: yamlText }),
    });
    if (!yamlText.trim()) {
      return {
        ok: true,
        message: clientTranslator('common.rulePackCleared', { schema: schema || clientTranslator('common.currentSchemaFallback') }),
      };
    }
    return {
      ok: true,
      message: clientTranslator('common.rulePackSaved', {
        schema: schema || clientTranslator('common.currentSchemaFallback'),
        name: pack.name || 'rule-pack',
        count: pack.rules?.length ?? 0,
      }),
    };
  } catch (err) {
    return { ok: false, message: String(err instanceof Error ? err.message : err) };
  }
}

export async function listSavedRulePacks(): Promise<SavedRulePackInfo[]> {
  return (await rpc<SavedRulePackInfo[] | null>('ListSavedRulePacks', [], '/api/rules/list')) ?? [];
}

export async function validateRulePackYAML(yamlText: string): Promise<{ ok: boolean; message: string }> {
  try {
    const pack = await rpc<{ version?: number; name?: string; rules?: unknown[] }>('ValidateRulePackYAML', [yamlText], '/api/rules/validate', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ yaml: yamlText }),
    });
    const ver = pack.version ? `v${pack.version}` : 'YAML';
    return {
      ok: true,
      message: clientTranslator('common.rulePackValidated', {
        version: ver,
        name: pack.name || 'rule-pack',
        count: pack.rules?.length ?? 0,
      }),
    };
  } catch (err) {
    return { ok: false, message: String(err instanceof Error ? err.message : err) };
  }
}

export async function inspectRulePackBackend(req: {
  connId: string;
  schema: string;
  yaml: string;
}): Promise<PackInspection> {
  return rpc<PackInspection>('InspectRulePack', [req], '/api/rules/inspect', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function generateRuleDraftsBackend(req: {
  connId: string;
  schema: string;
  yaml?: string;
}): Promise<RuleDraft[]> {
  return (
    (await rpc<RuleDraft[] | null>('GenerateRuleDrafts', [req], '/api/rules/drafts', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(req),
    })) ?? []
  );
}

export async function previewRouteBackend(req: {
  connId: string;
  schema: string;
  logicalTable: string;
  params: Record<string, string>;
  overrideYaml?: string;
}): Promise<RoutePreviewResult> {
  return rpc<RoutePreviewResult>('PreviewRoute', [req], '/api/sharding/preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function expandUnionAllBackend(req: {
  connId: string;
  schema: string;
  logicalTable: string;
  sql: string;
  params: Record<string, string>;
}): Promise<string> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.ExpandUnionAll`, req);
  }
  const res = await rpc<{ sql: string }>('ExpandUnionAll', [req], '/api/sharding/union-all', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
  return res.sql;
}

// ---------- Export ----------

export async function startFileExport(req: ExportRequest): Promise<ExportStatus> {
  return rpc<ExportStatus>('StartFileExport', [req], '/api/export/start', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function getExportStatus(jobId: string): Promise<ExportStatus> {
  return rpc<ExportStatus>('ExportStatus', [jobId], `/api/export/${encodeURIComponent(jobId)}`);
}

export async function cancelExport(jobId: string): Promise<void> {
  await rpc('CancelExport', [jobId], `/api/export/${encodeURIComponent(jobId)}/cancel`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
  });
}

export async function streamDownloadExport(req: ExportRequest): Promise<void> {
  const send = () =>
    fetch(
      '/api/export/stream',
      withLocaleHeaders({
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(req),
      })
    );
  let res = await send();
  if (res.status === 401 && (await ensureServerToken())) {
    res = await send();
  }
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error || clientTranslator('common.exportFailedHttp', { status: res.status }));
  }
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = `${req.tableName || 'tablefold_export'}.${req.format}`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

// ---------- Capacity & Monitor ----------

export async function collectCapacity(connId: string, schema: string): Promise<CapacitySnapshot> {
  return rpc<CapacitySnapshot>('CollectCapacity', [connId, schema], '/api/stats/collect', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema }),
  });
}

export async function latestCapacity(connId: string, schema: string): Promise<CapacitySnapshot | null> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return rpc<CapacitySnapshot | null>('LatestCapacity', [connId, schema], `/api/stats/latest?${qs}`);
}

export async function capacityHistory(connId: string, schema: string, days = 7): Promise<CapacityPoint[]> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}&days=${days}`;
  return rpc<CapacityPoint[]>('CapacityHistory', [connId, schema, days], `/api/stats/history?${qs}`);
}

export async function collectMonitor(connId: string): Promise<MonitorSnapshot> {
  return rpc<MonitorSnapshot>('CollectMonitor', [connId], `/api/monitor?connId=${encodeURIComponent(connId)}`);
}

export async function killBackend(connId: string, backendId: number, terminate: boolean): Promise<void> {
  await rpc('KillBackend', [connId, backendId, terminate], '/api/monitor/kill', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, backendId, terminate }),
  });
}

// ---------- Local Safe-Update Fallback (lossless rawNumeric & CellEnvelope aware) ----------

const STRICT_NUM = /^-?\d+(\.\d+)?$/;

function fmtLiteral(val: unknown, isRawNum: boolean, dialect: Dialect = 'mysql'): string {
  const unwrapped = unwrapCell(val);
  if (unwrapped === null || unwrapped === undefined) return 'NULL';
  if (typeof unwrapped === 'boolean') return dialect === 'sqlite' ? (unwrapped ? '1' : '0') : String(unwrapped);
  if (typeof unwrapped === 'number') return String(unwrapped);
  const s = String(unwrapped);
  if (isRawNum && STRICT_NUM.test(s.trim())) return s.trim();
  const escaped = isMySQLFamily(dialect) ? s.replace(/\\/g, '\\\\').replace(/'/g, "''") : s.replace(/'/g, "''");
  return `'${escaped}'`;
}

function localSafeUpdateFallback(req: UpdateSQLRequest): UpdateSQLResult {
  const q = (id: string) => (usesDoubleQuoteIdent(req.dialect) ? `"${id.replace(/"/g, '""')}"` : `\`${id.replace(/`/g, '``')}\``);
  const effSchema = req.dialect === 'postgres' ? pgSqlNamespace(req.schema) : req.schema;
  const target = effSchema ? `${q(effSchema)}.${q(req.table)}` : q(req.table);
  const rawVal = req.hasNewValue ? req.newValue : req.rowValues[req.targetColumn];
  const lit = fmtLiteral(rawVal, Boolean(req.rawNumericCols?.[req.targetColumn]), req.dialect);

  const limitClause = isMySQLFamily(req.dialect) ? '\nLIMIT 1' : '';
  if (req.primaryKeys.length > 0 && req.primaryKeys.every((k) => req.rowValues[k] != null)) {
    const where = req.primaryKeys
      .map((k) => `${q(k)} = ${fmtLiteral(req.rowValues[k], Boolean(req.rawNumericCols?.[k]), req.dialect)}`)
      .join(' AND ');
    return {
      sql: `UPDATE ${target}\nSET ${q(req.targetColumn)} = ${lit}\nWHERE ${where}${limitClause};`,
      keySource: 'primary_key',
      needsManualWhere: false,
    };
  }
  const usableUK = req.uniqueKeys.find((cols) => cols.length > 0 && cols.every((c) => req.rowValues[c] != null));
  if (usableUK) {
    const where = usableUK
      .map((k) => `${q(k)} = ${fmtLiteral(req.rowValues[k], Boolean(req.rawNumericCols?.[k]), req.dialect)}`)
      .join(' AND ');
    return {
      sql: `UPDATE ${target}\nSET ${q(req.targetColumn)} = ${lit}\nWHERE ${where}${limitClause};`,
      keySource: 'unique_key',
      needsManualWhere: false,
    };
  }
  return {
    sql: `UPDATE ${target}\nSET ${q(req.targetColumn)} = ${lit}\nWHERE ${clientTranslator('common.manualWherePlaceholder')};\n${clientTranslator('common.manualWhereHint')}`,
    keySource: 'manual',
    needsManualWhere: true,
  };
}

function localSafeDeleteFallback(req: DeleteSQLRequest): UpdateSQLResult {
  const q = (id: string) => (usesDoubleQuoteIdent(req.dialect) ? `"${id.replace(/"/g, '""')}"` : `\`${id.replace(/`/g, '``')}\``);
  const effSchema = req.dialect === 'postgres' ? pgSqlNamespace(req.schema) : req.schema;
  const target = effSchema ? `${q(effSchema)}.${q(req.table)}` : q(req.table);
  const limitClause = isMySQLFamily(req.dialect) ? '\nLIMIT 1' : '';
  const isUsableKey = (k: string) => req.rowValues[k] != null && !isCellTruncated(req.rowValues[k]);

  if (req.primaryKeys.length > 0 && req.primaryKeys.every(isUsableKey)) {
    const where = req.primaryKeys
      .map((k) => `${q(k)} = ${fmtLiteral(req.rowValues[k], Boolean(req.rawNumericCols?.[k]), req.dialect)}`)
      .join(' AND ');
    return {
      sql: `DELETE FROM ${target}\nWHERE ${where}${limitClause};`,
      keySource: 'primary_key',
      needsManualWhere: false,
    };
  }
  const usableUK = req.uniqueKeys.find((cols) => cols.length > 0 && cols.every(isUsableKey));
  if (usableUK) {
    const where = usableUK
      .map((k) => `${q(k)} = ${fmtLiteral(req.rowValues[k], Boolean(req.rawNumericCols?.[k]), req.dialect)}`)
      .join(' AND ');
    return {
      sql: `DELETE FROM ${target}\nWHERE ${where}${limitClause};`,
      keySource: 'unique_key',
      needsManualWhere: false,
    };
  }
  return {
    sql: `DELETE FROM ${target}\nWHERE ${clientTranslator('common.manualWherePlaceholder')}${limitClause};\n${clientTranslator('common.manualWhereHint')}`,
    keySource: 'manual',
    needsManualWhere: true,
  };
}

// ---------- Multi-Engine DBA, SQLite Pro Suite, Jobs & Plans (Phase 5) ----------

export async function getCapabilities(connId: string): Promise<CapabilityManifest> {
  return rpc<CapabilityManifest>('GetCapabilities', [connId], `/api/connections/${encodeURIComponent(connId)}/capabilities`);
}

export async function listChildrenBackend(connId: string, path: CatalogPath): Promise<CatalogNode[]> {
  return (
    (await rpc<CatalogNode[] | null>('ListChildren', [connId, path], '/api/catalog/children', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ connId, path }),
    })) ?? []
  );
}

export async function inspectObjectBackend(connId: string, path: CatalogPath): Promise<ObjectDetail> {
  return rpc<ObjectDetail>('InspectObject', [connId, path], '/api/dba/inspect', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, path }),
  });
}

export async function getCachedObjectDetailBackend(connId: string, path: CatalogPath): Promise<ObjectDetail | null> {
  return rpc<ObjectDetail | null>('GetCachedObjectDetail', [connId, path], '/api/dba/inspect-cache', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, path }),
  });
}

export async function checkObjectStalenessBackend(
  connId: string,
  path: CatalogPath,
  cachedFingerprint: string
): Promise<ObjectStalenessResult> {
  return rpc<ObjectStalenessResult>('CheckObjectStaleness', [connId, path, cachedFingerprint], '/api/dba/inspect-check', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, path, cachedFingerprint }),
  });
}

export async function scriptObjectBackend(connId: string, path: CatalogPath): Promise<string> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.ScriptObject`, connId, path);
  }
  const res = await rpc<{ ddl: string }>('ScriptObject', [connId, path], '/api/dba/script', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, path }),
  });
  return res.ddl ?? '';
}

export async function inspectCatalogContainerBackend(connId: string, path: CatalogPath): Promise<CatalogContainerDetail> {
  return rpc<CatalogContainerDetail>('InspectCatalogContainer', [connId, path], '/api/dba/inspect-container', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, path }),
  });
}

export async function planCreateCatalogContainerBackend(req: CreateCatalogContainerRequest): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanCreateCatalogContainer', [req], '/api/dba/create-container/plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function listSettingsBackend(connId: string, filter = ''): Promise<SettingItem[]> {
  const qs = `connId=${encodeURIComponent(connId)}&filter=${encodeURIComponent(filter)}`;
  const res = await rpc<SettingItem[] | null>('ListSettings', [connId, filter], `/api/internals/settings?${qs}`);
  return res ?? [];
}

export async function getServerOverviewBackend(connId: string): Promise<ServerOverviewReport> {
  const qs = `connId=${encodeURIComponent(connId)}`;
  return rpc<ServerOverviewReport>('GetServerOverview', [connId], `/api/overview?${qs}`);
}

export async function getServerDatabasesBackend(connId: string): Promise<ServerDatabasesReport> {
  const qs = `connId=${encodeURIComponent(connId)}`;
  return rpc<ServerDatabasesReport>('GetServerDatabases', [connId], `/api/overview/databases?${qs}`);
}

export async function startHealthCheckBackend(connId: string, schema: string, checks: string[]): Promise<Job> {
  const payload = { connId, schema, checks };
  return rpc<Job>('StartHealthCheck', [payload], '/api/internals/health', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function sqliteFileStatusBackend(connId: string, schema: string): Promise<SQLiteFileReport> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return rpc<SQLiteFileReport>('SQLiteFileStatus', [connId, schema], `/api/sqlite/file?${qs}`);
}

export async function sqliteCheckpointBackend(connId: string, schema: string, mode: 'PASSIVE' | 'FULL' | 'RESTART' | 'TRUNCATE'): Promise<SQLiteCheckpointResult> {
  return rpc<SQLiteCheckpointResult>('SQLiteCheckpoint', [connId, schema, mode], '/api/sqlite/checkpoint', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema, mode }),
  });
}

export async function sqliteVacuumIntoBackend(connId: string, schema: string, destPath: string): Promise<Job> {
  return rpc<Job>('SQLiteVacuumInto', [connId, schema, destPath], '/api/sqlite/vacuum-into', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema, destPath }),
  });
}

export async function startDbstatBackend(connId: string, schema: string): Promise<Job> {
  return rpc<Job>('StartDbstat', [connId, schema], '/api/sqlite/dbstat', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema }),
  });
}

export async function sqliteSetPragmaBackend(connId: string, schema: string, name: string, value: string): Promise<ChangePlan> {
  return rpc<ChangePlan>('SQLiteSetPragma', [connId, schema, name, value], '/api/sqlite/pragma', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema, name, value }),
  });
}

export async function startAffinityScanBackend(connId: string, schema: string, table: string, mode: 'sample' | 'full'): Promise<Job> {
  return rpc<Job>('StartAffinityScan', [connId, schema, table, mode], '/api/sqlite/affinity-scan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema, table, mode }),
  });
}

export async function planSQLiteRebuildBackend(connId: string, request: RebuildRequest): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanSQLiteRebuild', [connId, request], '/api/sqlite/rebuild-plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, request }),
  });
}

export async function applyPlanBackend(planId: string, confirmText = ''): Promise<Job> {
  return rpc<Job>('ApplyPlan', [planId, confirmText], `/api/plans/${encodeURIComponent(planId)}/apply`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ confirmText }),
  });
}

export async function listJobsBackend(): Promise<Job[]> {
  return (await rpc<Job[] | null>('ListJobs', [], '/api/jobs')) ?? [];
}

export async function getJobStatusBackend(jobId: string): Promise<Job> {
  return rpc<Job>('JobStatus', [jobId], `/api/jobs/${encodeURIComponent(jobId)}`);
}

export async function cancelJobBackend(jobId: string): Promise<boolean> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.CancelJob`, jobId);
  }
  const res = await rpc<{ cancelled: boolean }>('CancelJob', [jobId], `/api/jobs/${encodeURIComponent(jobId)}/cancel`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
  });
  return Boolean(res.cancelled);
}

/** Poll or wait until a job completes, invoking onUpdate with intermediate snapshots. */
export async function waitForJob(initial: Job, onUpdate?: (j: Job) => void): Promise<Job> {
  let cur = initial;
  onUpdate?.(cur);
  while (cur.state === 'queued' || cur.state === 'running') {
    await new Promise((r) => setTimeout(r, 250));
    cur = await getJobStatusBackend(cur.id);
    onUpdate?.(cur);
  }
  return cur;
}

// ---------- Phase 6: MySQL & PostgreSQL Deep DBA War-Room Wrappers ----------

export async function lockGraphBackend(connId: string, schema = ''): Promise<LockGraph> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return rpc<LockGraph>('LockGraphScoped', [connId, schema], `/api/monitor/lock-graph?${qs}`);
}

export async function topStatementsBackend(req: {
  connId: string;
  orderBy: string;
  windowSec?: number;
  useDelta?: boolean;
  resetBase?: boolean;
  foldShards: boolean;
  limit?: number;
}): Promise<TopSQLSnapshot> {
  return rpc<TopSQLSnapshot>('TopStatements', [req], '/api/monitor/top-sql', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function latestDeadlockBackend(connId: string): Promise<DeadlockReport> {
  return rpc<DeadlockReport>('LatestDeadlock', [connId], `/api/monitor/deadlock?connId=${encodeURIComponent(connId)}`);
}

export async function storageReportBackend(connId: string, schema: string): Promise<StorageReport> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return rpc<StorageReport>('StorageReport', [connId, schema], `/api/stats/storage?${qs}`);
}

export async function vacuumProgressBackend(connId: string, schema = ''): Promise<PGProgressRow[]> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}`;
  return (await rpc<PGProgressRow[] | null>('VacuumProgressScoped', [connId, schema], `/api/stats/vacuum-progress?${qs}`)) ?? [];
}

export async function precheckOnlineDDLBackend(connId: string, schema: string, sql: string): Promise<OnlineDDLPrecheck> {
  return rpc<OnlineDDLPrecheck>('PrecheckOnlineDDL', [connId, schema, sql], '/api/mysql/ddl-precheck', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, schema, sql }),
  });
}

export async function planMySQLPartitionBackend(
  connId: string,
  request: { schema: string; table: string; action: 'add_future' | 'drop' | 'truncate'; partitions?: number; targetName?: string }
): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanMySQLPartition', [connId, request], '/api/mysql/partition-plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, request }),
  });
}

export async function compareSettingsBackend(
  connA: string,
  connB: string,
  onlyDiff: boolean,
  ignoreList?: string[]
): Promise<SettingsDiffReport> {
  return rpc<SettingsDiffReport>('CompareSettings', [connA, connB, onlyDiff, ignoreList ?? null], '/api/internals/settings/diff', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connA, connB, onlyDiff, ignoreList }),
  });
}

export async function replicationReportBackend(connId: string): Promise<ReplicationReport> {
  return rpc<ReplicationReport>('ReplicationReport', [connId], `/api/internals/replication?connId=${encodeURIComponent(connId)}`);
}

export async function planDropReplicationSlotBackend(connId: string, slotName: string): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanDropReplicationSlot', [connId, slotName], '/api/internals/replication/drop-slot-plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, slotName }),
  });
}

export async function privilegeMatrixBackend(connId: string): Promise<PrivilegeMatrix> {
  return rpc<PrivilegeMatrix>('PrivilegeMatrix', [connId], `/api/internals/privileges?connId=${encodeURIComponent(connId)}`);
}

// ---------- Phase 7: CellInspector v2, 60k Shard Drift Audit & Schema Diff ----------

export interface LoadCellRequest {
  connId: string;
  schema: string;
  table: string;
  column: string;
  rowKey: Record<string, unknown>;
}

export interface ShardAuditRequest {
  connId: string;
  schema: string;
  groupKey: string;
  baseline: 'majority' | 'representative' | string;
  representativeTable?: string;
  concurrency?: number;
  batchSize?: number;
}

export interface ShardDriftDiff {
  kind: 'missing_column' | 'extra_column' | 'column_mismatch' | 'missing_index' | 'extra_index' | 'index_mismatch' | string;
  name: string;
  baselineDef?: string;
  actualDef?: string;
  additiveFixable: boolean;
}

export interface ShardClusterSummary {
  clusterId: string;
  colFp: string;
  idxFp: string;
  tableCount: number;
  representative: string;
  sampleTables?: string[];
  anomalousTables?: string[];
  isBaseline: boolean;
  diffs?: ShardDriftDiff[];
  fixable: boolean;
}

export interface ShardAuditReport {
  auditId: string;
  connId: string;
  schema: string;
  groupKey: string;
  engine: Dialect;
  baselineMode: string;
  baselineTable: string;
  baselineColFp: string;
  baselineIdxFp: string;
  totalShards: number;
  consistentShards: number;
  anomalousShards: number;
  fixableShards: number;
  durationMs: number;
  clusters: ShardClusterSummary[];
  previousAnomalous?: number;
}

export interface SchemaDiffIgnore {
  autoIncrement: boolean;
  comments: boolean;
  collation: boolean;
  foldShards: boolean;
}

export interface SchemaDiffRequest {
  sourceConnId: string;
  sourceSchema: string;
  targetConnId: string;
  targetSchema: string;
  scopeGroup?: string;
  ignore: SchemaDiffIgnore;
}

export interface DiffPlanStep {
  phase: number;
  title: string;
  statement: string;
  lock: string;
  outsideTx?: boolean;
}

export interface SchemaDiffEntry {
  id: string;
  objectKind: 'table' | 'column' | 'index' | 'view' | 'trigger' | string;
  objectName: string;
  tableName?: string;
  action: 'add' | 'modify' | 'drop' | string;
  destructive: boolean;
  defaultSelected: boolean;
  summary: string;
  sourceDdl?: string;
  targetDdl?: string;
  forwardSteps?: DiffPlanStep[];
  rollbackSteps?: DiffPlanStep[];
}

export interface SchemaDiffReport {
  diffId: string;
  engine: Dialect;
  sourceConnId: string;
  sourceConnName: string;
  sourceSchema: string;
  targetConnId: string;
  targetConnName: string;
  targetSchema: string;
  targetEnv: EnvTag;
  addedCount: number;
  modifiedCount: number;
  droppedCount: number;
  destructiveCount: number;
  identicalCount: number;
  durationMs: number;
  entries: SchemaDiffEntry[];
}

export async function loadCellFullBackend(req: LoadCellRequest): Promise<CellEnvelope> {
  return rpc<CellEnvelope>('LoadCellFull', [req], '/api/query/cell', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function startShardAuditBackend(req: ShardAuditRequest): Promise<Job> {
  return rpc<Job>('StartShardAudit', [req], '/api/dba/shard-audit', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function shardAuditResultBackend(id: string): Promise<ShardAuditReport> {
  return rpc<ShardAuditReport>('ShardAuditResult', [id], `/api/dba/shard-audit/${encodeURIComponent(id)}`);
}

export async function switchShardAuditBaselineBackend(id: string, baseline: string): Promise<ShardAuditReport> {
  return rpc<ShardAuditReport>(
    'SwitchShardAuditBaseline',
    [id, baseline],
    `/api/dba/shard-audit/${encodeURIComponent(id)}/baseline`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ baseline }),
    }
  );
}

export async function shardAuditFixPlanBackend(id: string, tables: string[]): Promise<ChangePlan> {
  return rpc<ChangePlan>('ShardAuditFixPlan', [id, tables], `/api/dba/shard-audit/${encodeURIComponent(id)}/plan`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ tables }),
  });
}

export async function startSchemaDiffBackend(req: SchemaDiffRequest): Promise<Job> {
  return rpc<Job>('StartSchemaDiff', [req], '/api/dba/schema-diff', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function schemaDiffResultBackend(id: string): Promise<SchemaDiffReport> {
  return rpc<SchemaDiffReport>('SchemaDiffResult', [id], `/api/dba/schema-diff/${encodeURIComponent(id)}`);
}

export async function schemaDiffPlanBackend(
  id: string,
  itemIds: string[],
  direction: 'forward' | 'rollback'
): Promise<ChangePlan> {
  return rpc<ChangePlan>(
    'SchemaDiffPlan',
    [id, itemIds, direction],
    `/api/dba/schema-diff/${encodeURIComponent(id)}/plan`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ itemIds, direction }),
    }
  );
}

// ---------- Phase 8: MongoDB Pro API ----------

export interface MongoPipelineStage {
  id: string;
  op: string;
  body: string;
  enabled: boolean;
}

export interface MongoPipelineParseResult {
  collection: string;
  stages: MongoPipelineStage[];
}

export interface MongoPipelinePreviewResult {
  docsEjson: string[];
  columns: ResultColumn[];
  rows: Row[];
  inputFields: string[];
  outputFields: string[];
  skippedStages?: string[];
  durationMs: number;
  sampledInput: boolean;
}

export interface SchemaTypeShare {
  bsonType: string;
  count: number;
  pct: number;
}

export interface SchemaTopValue {
  value: string;
  count: number;
}

export interface SchemaFieldProfile {
  path: string;
  depth: number;
  count: number;
  presencePct: number;
  types: SchemaTypeShare[];
  polymorphic: boolean;
  minValue?: string;
  maxValue?: string;
  topValues?: SchemaTopValue[];
}

export interface SchemaProfileReport {
  profileId: string;
  connId: string;
  db: string;
  collection: string;
  sampleSize: number;
  estimatedTotal: number;
  randomCursorUsed: boolean;
  largeSampleWarning?: string;
  durationMs: number;
  fields: SchemaFieldProfile[];
  currentValidator?: string;
  validationLevel?: string;
  validationAction?: string;
  draftValidatorJson: string;
  candidateRequired: string[];
}

export interface ValidatorPrecheckResult {
  nonCompliantCount: number;
  sampleFindMql: string;
  durationMs: number;
}

export interface MongoGenerateSetResult {
  statement: string;
  usedSetField?: boolean;
  typeChangeNote?: string;
  notes?: string;
}

export async function mongoRunBackend(req: {
  runId: string;
  tabId: string;
  connId: string;
  db: string;
  script: string;
  limit: number;
  readPref?: string;
  maxTimeMs?: number;
}): Promise<ExecOutcome> {
  return rpc<ExecOutcome>('MongoRun', [req], '/api/mongo/run', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function mongoLoadMoreBackend(
  cursor: KeysetCursor
): Promise<{ rows: Row[]; cursor?: KeysetCursor; hasMore: boolean; durationMs: number; docsEjson?: string[] }> {
  return rpc<{ rows: Row[]; cursor?: KeysetCursor; hasMore: boolean; durationMs: number; docsEjson?: string[] }>(
    'MongoLoadMore',
    [cursor],
    '/api/mongo/more',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(cursor),
    }
  );
}

export async function mongoPipelinePreviewBackend(req: {
  connId: string;
  db: string;
  collection: string;
  stages: MongoPipelineStage[];
  upTo: number;
  inputSample: boolean;
  limit?: number;
}): Promise<MongoPipelinePreviewResult> {
  return rpc<MongoPipelinePreviewResult>('MongoPipelinePreview', [req], '/api/mongo/pipeline/preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function mongoParsePipelineBackend(db: string, code: string): Promise<MongoPipelineParseResult> {
  return rpc<MongoPipelineParseResult>('MongoParsePipeline', [db, code], '/api/mongo/pipeline/parse', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ db, code }),
  });
}

export async function mongoFormatPipelineBackend(collection: string, stages: MongoPipelineStage[]): Promise<string> {
  if (isWailsRuntime()) {
    return rpc<string>('MongoFormatPipeline', [collection, stages], '/api/mongo/pipeline/format');
  }
  const res = await rpc<{ code: string }>('MongoFormatPipeline', [collection, stages], '/api/mongo/pipeline/format', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ collection, stages }),
  });
  return res.code;
}

export async function startSchemaProfileBackend(connId: string, db: string, collection: string, size: number): Promise<Job> {
  return rpc<Job>('StartSchemaProfile', [connId, db, collection, size], '/api/mongo/schema-profile', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, collection, size }),
  });
}

export async function schemaProfileResultBackend(id: string): Promise<SchemaProfileReport> {
  return rpc<SchemaProfileReport>('SchemaProfileResult', [id], `/api/mongo/schema-profile/${encodeURIComponent(id)}`);
}

export async function mongoExplainBackend(connId: string, db: string, script: string, mode: 'estimate' | 'analyze'): Promise<PlanResult> {
  return rpc<PlanResult>('MongoExplain', [connId, db, script, mode], '/api/mongo/explain', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, script, mode }),
  });
}

export interface RedisGenerateMutationRequest {
  key: string;
  keyBase64?: string;
  redisType: string;
  action?: 'update' | 'add' | 'delete' | 'delete_key' | 'rename' | 'create' | 'ttl' | 'persist';
  field?: string;
  fieldBase64?: string;
  index?: number;
  oldValue?: string;
  oldBase64?: string;
  newValue: string;
  newBase64?: string;
  score?: number;
  jsonPath?: string;
  ttlSeconds?: number;
  pttlMs?: number;
  serverVersion?: string;
}

export interface RedisGenerateMutationResult {
  statement: string;
  notes?: string;
  risk: 'low' | 'high' | 'destructive';
}

export interface RedisViewKeyRequest {
  runId: string;
  tabId: string;
  connId: string;
  db: string;
  key: string;
  limit: number;
  auditReadOnly?: boolean;
}

export interface RedisViewKeyResult {
  nativeCommand: string;
  keyType: string;
  outcome: ExecOutcome;
}

export async function mongoGenerateSetBackend(req: {
  collection: string;
  docIdEjson: string;
  path?: string;
  pathSegments?: string[];
  oldValueEjson?: string;
  oldMissing?: boolean;
  newValueEjson: string;
  guardOld: boolean;
}): Promise<MongoGenerateSetResult> {
  return rpc<MongoGenerateSetResult>('MongoGenerateSet', [req], '/api/mongo/generate-set', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function redisLoadMoreBackend(
  cursor: KeysetCursor
): Promise<{ rows: Row[]; cursor?: KeysetCursor; hasMore: boolean; durationMs: number }> {
  return rpc<{ rows: Row[]; cursor?: KeysetCursor; hasMore: boolean; durationMs: number }>(
    'RedisLoadMore',
    [cursor],
    '/api/redis/more',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(cursor),
    }
  );
}

export async function redisExplainBackend(connId: string, db: string, script: string): Promise<PlanResult> {
  return rpc<PlanResult>('RedisExplain', [connId, db, script], '/api/redis/explain', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, script }),
  });
}

export async function redisGenerateMutationBackend(
  req: RedisGenerateMutationRequest
): Promise<RedisGenerateMutationResult> {
  return rpc<RedisGenerateMutationResult>('RedisGenerateMutation', [req], '/api/redis/generate-mutation', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function redisViewKeyBackend(req: RedisViewKeyRequest): Promise<RedisViewKeyResult> {
  return rpc<RedisViewKeyResult>('RedisViewKey', [req], '/api/redis/view-key', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function redisSearchKeysBackend(req: RedisSearchKeysRequest): Promise<RedisSearchKeysResult> {
  return rpc<RedisSearchKeysResult>('RedisSearchKeys', [req], '/api/redis/search-keys', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function redisKeyspaceBackend(connId: string): Promise<Record<string, number>> {
  return (await rpc<Record<string, number> | null>('RedisKeyspace', [connId], `/api/redis/keyspace?connId=${encodeURIComponent(connId)}`)) ?? {};
}

export async function startRedisKeyProfileBackend(
  connId: string,
  db: string,
  pattern: string,
  budget: number
): Promise<Job> {
  return rpc<Job>('StartRedisKeyProfile', [connId, db, pattern, budget], '/api/redis/key-profile', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, pattern, budget }),
  });
}

export async function redisKeyProfileResultBackend(id: string): Promise<RedisKeyProfileReport> {
  return rpc<RedisKeyProfileReport>('RedisKeyProfileResult', [id], `/api/redis/key-profile/${encodeURIComponent(id)}`);
}

export async function startRedisBigKeyScanBackend(
  connId: string,
  db: string,
  pattern: string,
  budget: number,
  topN: number
): Promise<Job> {
  return rpc<Job>('StartRedisBigKeyScan', [connId, db, pattern, budget, topN], '/api/redis/bigkeys', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, pattern, budget, topN }),
  });
}

export async function redisBigKeyScanResultBackend(id: string): Promise<RedisBigKeyReport> {
  return rpc<RedisBigKeyReport>('RedisBigKeyScanResult', [id], `/api/redis/bigkeys/${encodeURIComponent(id)}`);
}

export async function redisScanStateBackend(connId: string, db: string): Promise<RedisDBScanState> {
  return rpc<RedisDBScanState>(
    'RedisScanState',
    [connId, db],
    `/api/redis/scan-state?connId=${encodeURIComponent(connId)}&db=${encodeURIComponent(db)}`
  );
}

export async function planRedisSettingBackend(
  connId: string,
  name: string,
  value: string,
  persistRewrite = false
): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanRedisSetting', [connId, name, value, persistRewrite], '/api/redis/config/plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, name, value, persistRewrite }),
  });
}

export async function mongoValidatorPrecheckBackend(
  connId: string,
  db: string,
  collection: string,
  validatorJson: string
): Promise<ValidatorPrecheckResult> {
  return rpc<ValidatorPrecheckResult>(
    'MongoValidatorPrecheck',
    [connId, db, collection, validatorJson],
    '/api/mongo/validator/precheck',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ connId, db, collection, validatorJson }),
    }
  );
}

export async function mongoValidatorPlanBackend(
  connId: string,
  db: string,
  collection: string,
  validatorJson: string,
  level: string,
  action: string
): Promise<ChangePlan> {
  return rpc<ChangePlan>(
    'MongoValidatorPlan',
    [connId, db, collection, validatorJson, level, action],
    '/api/mongo/validator/plan',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ connId, db, collection, validatorJson, level, action }),
    }
  );
}

export async function mongoIndexActionPlanBackend(
  connId: string,
  db: string,
  collection: string,
  indexName: string,
  action: 'hide' | 'unhide' | 'drop'
): Promise<ChangePlan> {
  return rpc<ChangePlan>(
    'MongoIndexActionPlan',
    [connId, db, collection, indexName, action],
    '/api/mongo/index/plan',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ connId, db, collection, indexName, action }),
    }
  );
}

export async function killMongoOpBackend(connId: string, opId: string): Promise<void> {
  await rpc<{ ok: boolean }>('KillMongoOp', [connId, opId], '/api/monitor/kill-op', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, opId }),
  });
}

// ---------- MongoDB Workbench v2 (Phase 10A/10B) ----------

export interface MongoGenerateMutationRequest {
  op: 'set' | 'addField' | 'unset' | 'push' | 'insertOne' | 'replaceOne' | 'deleteMany';
  db?: string;
  collection: string;
  docIdEjson?: string;
  docIdsEjson?: string[];
  path?: string;
  pathSegments?: string[];
  oldValueEjson?: string;
  oldMissing?: boolean;
  newValueEjson?: string;
  documentEjson?: string;
  guardOld: boolean;
}

export async function mongoGenerateMutationBackend(req: MongoGenerateMutationRequest): Promise<MongoGenerateSetResult> {
  return rpc<MongoGenerateSetResult>('MongoGenerateMutation', [req], '/api/mongo/generate-mutation', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export interface MongoCodegenOptions {
  includeImports: boolean;
  style: 'builder' | 'raw';
}

export interface MongoCodegenResult {
  language: string;
  code: string;
  fallbackRaw: boolean;
  warnings?: string[];
  typeMappings?: string[];
}

export async function mongoGenerateCodeBackend(
  db: string,
  script: string,
  lang: 'java-spring' | 'java-driver' | 'go' | 'nodejs' | 'python',
  opts: MongoCodegenOptions
): Promise<MongoCodegenResult> {
  return rpc<MongoCodegenResult>('MongoGenerateCode', [db, script, lang, opts], '/api/mongo/codegen', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ db, script, lang, opts }),
  });
}

export interface MongoCreateIndexKey {
  field: string;
  direction: 1 | -1 | 'text' | 'hashed' | '2dsphere';
}

export interface MongoCreateIndexSpec {
  keys: MongoCreateIndexKey[];
  name?: string;
  unique?: boolean;
  sparse?: boolean;
  hidden?: boolean;
  expireAfterSeconds?: number;
  partialFilterEjson?: string;
  collationLocale?: string;
  collationStrength?: number;
}

export async function planMongoCreateIndexBackend(
  connId: string,
  db: string,
  collection: string,
  spec: MongoCreateIndexSpec
): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanMongoCreateIndex', [connId, db, collection, spec], '/api/mongo/index/create-plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, collection, spec }),
  });
}

export interface MongoCollectionActionParams {
  targetName?: string;
  dropTarget?: boolean;
  pipelineEjson?: string;
  fullValidate?: boolean;
}

export async function planMongoCollectionActionBackend(
  connId: string,
  db: string,
  collection: string,
  action: 'rename' | 'duplicate' | 'createView' | 'validate' | 'compact' | 'clear' | 'drop',
  params: MongoCollectionActionParams = {}
): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanMongoCollectionAction', [connId, db, collection, action, params], '/api/mongo/collection/plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, collection, action, params }),
  });
}

export interface MongoWatchRequest {
  connId: string;
  db: string;
  collection: string;
  opTypes?: string[];
  matchFilterEjson?: string;
  fullDocument?: 'updateLookup' | 'default';
}

export interface MongoWatchEvent {
  seq: number;
  timestampMs: number;
  opType: 'insert' | 'update' | 'replace' | 'delete' | 'invalidate' | string;
  docIdEjson?: string;
  docIdDisplay?: string;
  summary: string;
  updatedFields?: string[];
  removedFields?: string[];
  updatedEjson?: string;
  fullDocumentEjson?: string;
  rawEventEjson: string;
  clusterTime?: string;
  resumeToken?: string;
}

export interface MongoWatchPollResult {
  watchId: string;
  status: 'listening' | 'stopped' | 'paused_timeout' | 'error' | string;
  error?: string;
  events: MongoWatchEvent[];
  nextSeq: number;
}

export async function startMongoWatchBackend(req: MongoWatchRequest): Promise<string> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.StartMongoWatch`, req);
  }
  const res = await rpc<{ watchId: string }>('StartMongoWatch', [req], '/api/mongo/watch/start', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
  return res.watchId;
}

export async function stopMongoWatchBackend(watchId: string): Promise<void> {
  if (isWailsRuntime()) {
    await Call.ByName(`${SERVICE}.StopMongoWatch`, watchId);
    return;
  }
  await rpc<{ ok: boolean }>('StopMongoWatch', [watchId], '/api/mongo/watch/stop', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ watchId }),
  });
}

export async function pollMongoWatchBackend(watchId: string, afterSeq: number): Promise<MongoWatchPollResult> {
  return rpc<MongoWatchPollResult>('PollMongoWatch', [watchId, afterSeq], '/api/mongo/watch/poll', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ watchId, afterSeq }),
  });
}

export interface DocValidatorCheckResult {
  valid: boolean;
  hasValidator: boolean;
  validationLevel?: string;
  message: string;
}

export async function mongoCheckDocValidatorBackend(
  connId: string,
  db: string,
  collection: string,
  docEjson: string
): Promise<DocValidatorCheckResult> {
  return rpc<DocValidatorCheckResult>('MongoCheckDocValidator', [connId, db, collection, docEjson], '/api/mongo/doc/validate', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, collection, docEjson }),
  });
}

export async function listPinnedCollectionsBackend(connId: string, db: string): Promise<string[]> {
  const qs = new URLSearchParams({ connId, db });
  return rpc<string[]>('ListPinnedCollections', [connId, db], `/api/mongo/pins?${qs.toString()}`);
}

export async function togglePinCollectionBackend(connId: string, db: string, collection: string): Promise<boolean> {
  if (isWailsRuntime()) {
    return Boolean(await Call.ByName(`${SERVICE}.TogglePinCollection`, connId, db, collection));
  }
  const res = await rpc<{ pinned: boolean }>('TogglePinCollection', [connId, db, collection], '/api/mongo/pins', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ connId, db, collection }),
  });
  return Boolean(res.pinned);
}

// ---------- Phase 9: Table Designer, Transfer / Backup-Restore, Privilege Editor & Audit ----------

export interface DesignerColumnSpec {
  id: string;
  origName?: string;
  name: string;
  type: string;
  nullable: boolean;
  hasDefault?: boolean;
  defaultExpr?: string;
  autoIncrement?: boolean;
  primaryKey?: boolean;
  comment?: string;
  collation?: string;
}

export interface DesignerIndexSpec {
  id: string;
  origName?: string;
  name: string;
  columns: string[];
  unique?: boolean;
  method?: string;
  partialWhere?: string;
  comment?: string;
}

export interface TableDesignState {
  connId: string;
  engine: Dialect;
  schema: string;
  table: string;
  columns: DesignerColumnSpec[];
  indexes: DesignerIndexSpec[];
  tableComment?: string;
  engineName?: string;
  collation?: string;
}

export interface TableDesignRequest {
  connId: string;
  schema: string;
  mode: 'create' | 'alter';
  table: string;
  groupKey?: string;
  batchGroup?: boolean;
  columns: DesignerColumnSpec[];
  indexes: DesignerIndexSpec[];
  tableComment?: string;
  engineName?: string;
  collation?: string;
}

export type LockLevel = 'none' | 'metadata' | 'exclusive_table' | 'exclusive_db';
export type RiskLevel = 'read' | 'low' | 'high' | 'destructive';

export interface DesignerDiffItem {
  target: 'column' | 'index' | 'table' | string;
  action: 'create' | 'add' | 'modify' | 'rename' | 'drop' | string;
  name: string;
  statement: string;
  rollbackSql?: string;
  algorithm: string;
  lock: LockLevel;
  risk: RiskLevel;
  outsideTx?: boolean;
  prodBlocked?: boolean;
  reason?: string;
  ghostCommand?: string;
  ptOscCommand?: string;
}

export interface TableDesignPreview {
  schema: string;
  table: string;
  mode: string;
  targetTables: string[];
  items: DesignerDiffItem[];
  overallRisk: RiskLevel;
  prodBlocked?: boolean;
  warnings?: string[];
  combinedScript: string;
  rollbackScript?: string;
}

export type PrivilegeOperation =
  | 'create_user'
  | 'alter_password'
  | 'lock_user'
  | 'unlock_user'
  | 'grant'
  | 'revoke'
  | 'drop_user'
  | 'fix_risk';

export interface PrivilegeEditRequest {
  connId: string;
  operation: PrivilegeOperation;
  username: string;
  host?: string;
  password?: string;
  authPlugin?: string;
  database?: string;
  object?: string;
  privileges?: string[];
  withGrantOption?: boolean;
  rawFixSql?: string;
}

export interface ImportMapping {
  sourceField: string;
  targetCol: string;
  targetType?: string;
  nullable?: boolean;
  skip?: boolean;
}

export interface ImportColumnStat {
  sourceField: string;
  targetCol: string;
  targetType: string;
  passCount: number;
  failCount: number;
  sampleErrors?: string[];
}

export interface ImportRequest {
  connId: string;
  schema: string;
  table: string;
  format: 'csv' | 'jsonl' | 'ejson' | 'auto' | string;
  filePath?: string;
  content?: string;
  delimiter?: string;
  hasHeader?: boolean;
  mappings?: ImportMapping[];
  dirtyPolicy?: 'isolate' | 'abort';
  batchSize?: number;
}

export interface ImportPreviewResult {
  schema: string;
  table: string;
  format: string;
  sampledRows: number;
  validRows: number;
  dirtyRows: number;
  sourceFields: string[];
  targetColumns: ColumnMeta[];
  mappings: ImportMapping[];
  columnStats: ImportColumnStat[];
  samplePreview: Record<string, unknown>[];
  dirtyRowsExport?: string;
  warnings?: string[];
}

export interface ImportJobResult {
  schema: string;
  table: string;
  totalRows: number;
  insertedRows: number;
  dirtyRows: number;
  dirtyRowsExport?: string;
  durationMs: number;
}

export interface BackupCommandRequest {
  connId: string;
  schema: string;
  tables?: string[];
  outputPath?: string;
  format?: string;
  withOplog?: boolean;
  gzip?: boolean;
  parallel?: number;
  singleTx?: boolean;
  masterData?: boolean;
}

export interface BackupCommandResult {
  engine: Dialect;
  backupCommand: string;
  restoreCommand: string;
  notes?: string[];
  zeroSecretVerified: boolean;
}

export interface LogicalBackupRequest {
  connId: string;
  schema: string;
  tables?: string[];
  includeData?: boolean;
}

export interface LogicalBackupBundle {
  format: string;
  backupId: string;
  engine: Dialect;
  sourceSchema: string;
  createdAt: string;
  includeData: boolean;
  rowCount: number;
  tables: Array<{ name: string }>;
  views?: Array<{ name: string }>;
  triggers?: Array<{ name: string }>;
}

export interface LogicalRestoreRequest {
  connId: string;
  targetSchema: string;
  backupId?: string;
  bundleJson?: string;
  overwrite?: boolean;
  confirmText?: string;
}

export interface LogicalRestoreResult {
  targetSchema: string;
  restoredTables: number;
  restoredViews: number;
  restoredTriggers: number;
  restoredRows: number;
  durationMs: number;
}

export interface AuditFilter {
  connId?: string;
  env?: string;
  risk?: string;
  action?: string;
  result?: string;
  from?: string;
  to?: string;
  query?: string;
  limit?: number;
}

export interface AuditRecord {
  id: number;
  at: string;
  osUser: string;
  clientAddr?: string;
  connId: string;
  env: string;
  action: string;
  risk: string;
  statement: string;
  stmtHash: string;
  affected: number;
  result: string;
  error?: string;
  durationMs: number;
}

async function fetchTextWithAuth(httpPath: string): Promise<string> {
  const init = withLocaleHeaders();
  let res = await fetch(httpPath, init);
  if (res.status === 401 && (await ensureServerToken())) {
    res = await fetch(httpPath, init);
  }
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error || `HTTP ${res.status}`);
  }
  return await res.text();
}

export async function inspectTableDesignBackend(
  connId: string,
  schema: string,
  table: string
): Promise<TableDesignState> {
  const qs = `connId=${encodeURIComponent(connId)}&schema=${encodeURIComponent(schema)}&table=${encodeURIComponent(table)}`;
  const res = await rpc<TableDesignState>(
    'InspectTableForDesigner',
    [connId, schema, table],
    `/api/dba/table-design?${qs}`
  );
  return {
    ...res,
    columns: res.columns ?? [],
    indexes: (res.indexes ?? []).map((ix) => ({
      ...ix,
      columns: ix.columns ?? [],
    })),
  };
}

export async function previewTableDesignBackend(req: TableDesignRequest): Promise<TableDesignPreview> {
  const res = await rpc<TableDesignPreview>(
    'PreviewTableDesign',
    [req],
    '/api/dba/table-design/preview',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(req),
    }
  );
  return {
    ...res,
    items: res.items ?? [],
    targetTables: res.targetTables ?? [],
  };
}

export async function planTableDesignBackend(req: TableDesignRequest): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanTableDesign', [req], '/api/dba/table-design/plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function planPrivilegeChangeBackend(req: PrivilegeEditRequest): Promise<ChangePlan> {
  return rpc<ChangePlan>('PlanPrivilegeChange', [req], '/api/internals/privileges/plan', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function previewImportBackend(req: ImportRequest): Promise<ImportPreviewResult> {
  const res = await rpc<ImportPreviewResult>('PreviewImport', [req], '/api/transfer/import/preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
  return {
    ...res,
    sourceFields: res.sourceFields ?? [],
    targetColumns: res.targetColumns ?? [],
    mappings: res.mappings ?? [],
    columnStats: res.columnStats ?? [],
    samplePreview: res.samplePreview ?? [],
  };
}

export async function startImportBackend(req: ImportRequest): Promise<Job> {
  return rpc<Job>('StartImport', [req], '/api/transfer/import/start', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function buildBackupCommandBackend(req: BackupCommandRequest): Promise<BackupCommandResult> {
  return rpc<BackupCommandResult>('BuildBackupCommand', [req], '/api/transfer/backup-cmd', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function startLogicalBackupBackend(req: LogicalBackupRequest): Promise<Job> {
  return rpc<Job>('StartLogicalBackup', [req], '/api/transfer/backup/start', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

export async function getLogicalBackupJsonBackend(backupId: string): Promise<string> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.GetLogicalBackupJSON`, backupId);
  }
  return await fetchTextWithAuth(`/api/transfer/backup/${encodeURIComponent(backupId)}`);
}

export async function startLogicalRestoreBackend(req: LogicalRestoreRequest): Promise<Job> {
  return rpc<Job>('StartLogicalRestore', [req], '/api/transfer/restore/start', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  });
}

function buildAuditQueryString(f: AuditFilter, extra?: Record<string, string>): string {
  const params = new URLSearchParams();
  if (f.connId) params.set('connId', f.connId);
  if (f.env) params.set('env', f.env);
  if (f.risk) params.set('risk', f.risk);
  if (f.action) params.set('action', f.action);
  if (f.result) params.set('result', f.result);
  if (f.from) params.set('from', f.from);
  if (f.to) params.set('to', f.to);
  if (f.query) params.set('query', f.query);
  if (f.limit && f.limit > 0) params.set('limit', String(f.limit));
  if (extra) {
    for (const [k, v] of Object.entries(extra)) {
      params.set(k, v);
    }
  }
  return params.toString();
}

export async function listAuditBackend(filter: AuditFilter): Promise<AuditRecord[]> {
  const qs = buildAuditQueryString(filter);
  return (await rpc<AuditRecord[] | null>('ListAudit', [filter], `/api/audit${qs ? `?${qs}` : ''}`)) ?? [];
}

export async function exportAuditBackend(filter: AuditFilter, format: 'csv' | 'jsonl'): Promise<string> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.ExportAudit`, filter, format);
  }
  const qs = buildAuditQueryString(filter, { format });
  return await fetchTextWithAuth(`/api/audit/export?${qs}`);
}

export async function getAuditReadOnlyBackend(): Promise<boolean> {
  if (isWailsRuntime()) {
    return await Call.ByName(`${SERVICE}.GetAuditReadOnly`);
  }
  const res = await rpc<{ auditReadOnly: boolean }>('GetAuditReadOnly', [], '/api/audit/settings');
  return Boolean(res.auditReadOnly);
}

export async function setAuditReadOnlyBackend(enabled: boolean): Promise<boolean> {
  if (isWailsRuntime()) {
    await Call.ByName(`${SERVICE}.SetAuditReadOnly`, enabled);
    return enabled;
  }
  const res = await rpc<{ auditReadOnly: boolean }>('SetAuditReadOnly', [enabled], '/api/audit/settings', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ auditReadOnly: enabled }),
  });
  return Boolean(res.auditReadOnly);
}

// ---------- SQL Library (Saved Queries, Custom Snippets & Local Files) ----------

export async function listSavedQueriesBackend(): Promise<SavedQuery[]> {
  return (await rpc<SavedQuery[] | null>('ListSavedQueries', [], '/api/saved-queries')) ?? [];
}

export async function saveQueryBackend(req: Partial<SavedQuery> & { title: string; sql: string }): Promise<SavedQuery> {
  const payload = {
    id: req.id ?? '',
    title: req.title,
    description: req.description ?? '',
    dialect: req.dialect ?? 'mysql',
    connId: req.connId ?? '',
    db: req.db ?? '',
    sql: req.sql,
    pinned: Boolean(req.pinned),
    viewMode: req.viewMode ?? '',
    createdAt: req.createdAt ?? '',
    updatedAt: req.updatedAt ?? '',
  };
  return rpc<SavedQuery>('SaveQuery', [payload], '/api/saved-queries', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteSavedQueryBackend(id: string): Promise<void> {
  await rpc('DeleteSavedQuery', [id], `/api/saved-queries/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export async function listSnippetsBackend(): Promise<CustomSnippet[]> {
  return (await rpc<CustomSnippet[] | null>('ListSnippets', [], '/api/snippets')) ?? [];
}

export async function saveSnippetBackend(req: Partial<CustomSnippet> & { title: string; body: string }): Promise<CustomSnippet> {
  const payload = {
    id: req.id ?? '',
    title: req.title,
    description: req.description ?? '',
    dialect: req.dialect ?? '',
    tags: req.tags ?? '',
    body: req.body,
    createdAt: req.createdAt ?? '',
    updatedAt: req.updatedAt ?? '',
  };
  return rpc<CustomSnippet>('SaveSnippet', [payload], '/api/snippets', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteSnippetBackend(id: string): Promise<void> {
  await rpc('DeleteSnippet', [id], `/api/snippets/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export async function openLocalSqlFileBackend(title = ''): Promise<LocalSQLFile | null> {
  if (!isWailsRuntime()) return null;
  return (await Call.ByName(`${SERVICE}.OpenLocalSQLFile`, title)) ?? null;
}

export async function saveLocalSqlFileBackend(req: SaveLocalSQLFileRequest): Promise<LocalSQLFile | null> {
  if (!isWailsRuntime()) return null;
  return (await Call.ByName(`${SERVICE}.SaveLocalSQLFile`, req)) ?? null;
}
