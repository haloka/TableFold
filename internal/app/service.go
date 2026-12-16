package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/creds"
	"github.com/haloka/TableFold/internal/dba"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/metadata"
	"github.com/haloka/TableFold/internal/mongoql"
	"github.com/haloka/TableFold/internal/monitor"
	"github.com/haloka/TableFold/internal/redisql"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/haloka/TableFold/internal/stats"
	"github.com/haloka/TableFold/internal/store"
)

// AppInfo exposes basic metadata to both Wails desktop and HTTP server clients.
type AppInfo struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	License     string `json:"license"`
	Mode        string `json:"mode"`
	CredBackend string `json:"credBackend"`
	DataDir     string `json:"dataDir"`
	OSLocale    string `json:"osLocale,omitempty"`
	Locale      string `json:"locale,omitempty"`
}

type SaveConnectionRequest struct {
	Profile driver.ConnectionProfile `json:"profile"`
	Secrets driver.Secrets           `json:"secrets"`
}

type TestConnectionResult struct {
	OK                bool                       `json:"ok"`
	ServerVersion     string                     `json:"serverVersion"`
	Databases         []string                   `json:"databases"`
	EffectiveDatabase string                     `json:"effectiveDatabase,omitempty"`
	LatencyMs         int64                      `json:"latencyMs"`
	Error             string                     `json:"error,omitempty"`
	WalWarning        bool                       `json:"walWarning,omitempty"`
	WalBytes          int64                      `json:"walBytes,omitempty"`
	Capabilities      *driver.CapabilityManifest `json:"capabilities,omitempty"`
}

type SyncCatalogResult struct {
	TotalTables int   `json:"totalTables"`
	TotalGroups int   `json:"totalGroups"`
	DurationMs  int64 `json:"durationMs"`
}

type CatalogDriftResult struct {
	ConnID            string `json:"connId"`
	Schema            string `json:"schema"`
	CachedCount       int64  `json:"cachedCount"`
	RemoteCount       int64  `json:"remoteCount"`
	Delta             int64  `json:"delta"`
	Changed           bool   `json:"changed"`
	NeverSynced       bool   `json:"neverSynced"`
	RemoteFingerprint string `json:"remoteFingerprint,omitempty"`
	LastSyncedAt      string `json:"lastSyncedAt,omitempty"`
	DurationMs        int64  `json:"durationMs"`
}

type CatalogDiffGroup struct {
	GroupKey    string   `json:"groupKey"`
	DisplayName string   `json:"displayName"`
	Kind        string   `json:"kind"` // "rule" | "auto" | "single"
	Added       []string `json:"added,omitempty"`
	Removed     []string `json:"removed,omitempty"`
}

type CatalogDiffResult struct {
	ConnID            string             `json:"connId"`
	Schema            string             `json:"schema"`
	CachedCount       int                `json:"cachedCount"`
	RemoteCount       int                `json:"remoteCount"`
	AddedTotal        int                `json:"addedTotal"`
	RemovedTotal      int                `json:"removedTotal"`
	RemoteFingerprint string             `json:"remoteFingerprint,omitempty"`
	LastSyncedAt      string             `json:"lastSyncedAt,omitempty"`
	Groups            []CatalogDiffGroup `json:"groups"`
	Truncated         bool               `json:"truncated,omitempty"`
	DurationMs        int64              `json:"durationMs"`
}

type ListShardsRequest struct {
	ConnID   string `json:"connId"`
	Schema   string `json:"schema"`
	GroupKey string `json:"groupKey"`
	Filter   string `json:"filter"`
	Offset   int    `json:"offset"`
	Limit    int    `json:"limit"`
}

type ListShardsResult struct {
	Shards []string `json:"shards"`
	Total  int      `json:"total"`
}

type SearchCatalogRequest struct {
	ConnID string `json:"connId"`
	Schema string `json:"schema"`
	Query  string `json:"query"`
	Limit  int    `json:"limit"`
}

type SearchCatalogResult struct {
	Hits       []store.SearchHit `json:"hits"`
	Total      int               `json:"total"`
	DurationMs int64             `json:"durationMs"`
}

type LoadMoreResult struct {
	Rows       []map[string]any       `json:"rows"`
	DocsEJSON  []string               `json:"docsEjson,omitempty"`
	Cursor     *executor.KeysetCursor `json:"cursor,omitempty"`
	HasMore    bool                   `json:"hasMore"`
	DurationMs int64                  `json:"durationMs"`
}

type ExactCountRequest struct {
	ConnID  string `json:"connId"`
	Schema  string `json:"schema"`
	BaseSQL string `json:"baseSql"`
}

type ExactCountResult struct {
	Count      int64 `json:"count"`
	DurationMs int64 `json:"durationMs"`
}

type ExplainRequest struct {
	ConnID    string `json:"connId"`
	Schema    string `json:"schema"`
	StmtLabel string `json:"stmtLabel"`
	SQL       string `json:"sql"`
	Mode      string `json:"mode"` // "estimate" | "analyze"
}

type ApplyEditsRequest struct {
	ConnID string   `json:"connId"`
	Schema string   `json:"schema"`
	SQLs   []string `json:"sqls"`
}

type RoutePreviewRequest struct {
	ConnID       string            `json:"connId"`
	Schema       string            `json:"schema"`
	LogicalTable string            `json:"logicalTable"`
	Params       map[string]string `json:"params"`
	OverrideYAML string            `json:"overrideYaml,omitempty"`
}

type ExpandUnionAllRequest struct {
	ConnID       string            `json:"connId"`
	Schema       string            `json:"schema"`
	LogicalTable string            `json:"logicalTable"`
	SQL          string            `json:"sql"`
	Params       map[string]string `json:"params"`
}

type InspectRulesRequest struct {
	ConnID string `json:"connId"`
	Schema string `json:"schema"`
	YAML   string `json:"yaml,omitempty"`
}

// TableFoldService is the unified application facade bound to Wails v3 and HTTP handlers.
type TableFoldService struct {
	mode              string
	version           string
	dataDir           string
	allowedSQLiteRoot string
	store             *store.Store
	creds             creds.Store
	drivers           *driver.Manager
	exec              *executor.Engine
	exports           *executor.ExportManager
	jobs              *jobs.Manager
	plans             *dba.PlanRegistry
	topSQL            *monitor.TopSQLTracker
	mongoWatch        *dba.MongoWatchManager
	mongoCollMetaMu   sync.RWMutex
	mongoCollMeta     map[string]map[string]driver.CatalogNode
	mongoCollFetching map[string]bool
	auditMu           sync.Mutex
	auditReadOnly     bool
	localeMu          sync.RWMutex
	defaultLocale     i18n.Locale
	osLocale          string
	backupsMu         sync.Mutex
	backups           map[string]string
	backupAliases     map[string]string
	backupOrder       []string
	reportMu          sync.Mutex
	shardAudits       map[string]*dba.ShardAuditReport
	schemaDiffs       map[string]*dba.SchemaDiffReport
	schemaProfiles    map[string]*dba.SchemaProfileReport
	redisKeyProfiles  map[string]*dba.RedisKeyProfileReport
	redisBigKeys      map[string]*dba.RedisBigKeyReport
	redisActiveJobs   map[string]string
	fileDialogMu      sync.Mutex
	openSQLDialog     func(title string) (string, error)
	saveSQLDialog     func(title, defaultName string) (string, error)
	approvedSQLPaths  map[string]bool
}

// DefaultDataDir resolves the per-user TableFold data directory (~/.tablefold or TABLEFOLD_DATA_DIR).
func DefaultDataDir() string {
	if custom := os.Getenv("TABLEFOLD_DATA_DIR"); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".tablefold"
	}
	return filepath.Join(home, ".tablefold")
}

// NewTableFoldService initializes SQLite, credential store, driver pool, executor, and export manager.
func NewTableFoldService(mode, version string) (*TableFoldService, error) {
	if mode == "" {
		mode = "desktop"
	}
	if version == "" {
		version = "0.1.0-dev"
	}
	dataDir := DefaultDataDir()
	st, err := store.Open(filepath.Join(dataDir, "tablefold.db"))
	if err != nil {
		return nil, fmt.Errorf("open local store: %w", err)
	}
	credStore, err := creds.NewDefaultStore(dataDir, mode == "desktop")
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("init credential store: %w", err)
	}
	mgr := driver.NewManager()
	allowedSQLiteRoot := ""
	if mode == "server" {
		allowedSQLiteRoot = strings.TrimSpace(os.Getenv("TABLEFOLD_SQLITE_ROOT"))
		if allowedSQLiteRoot == "" {
			allowedSQLiteRoot = filepath.Join(dataDir, "sqlite")
		}
		_ = os.MkdirAll(allowedSQLiteRoot, 0o700)
		mgr.SetAllowedSQLiteRoot(allowedSQLiteRoot)
	}
	osLocale := i18n.RawOSLocale()
	defaultLocale := i18n.LocaleEN
	if mode == "desktop" {
		defaultLocale = i18n.DetectOSLocale()
	} else {
		defaultLocale = i18n.ResolveLocale(os.Getenv("TABLEFOLD_LOCALE"))
	}
	return &TableFoldService{
		mode:              mode,
		version:           version,
		dataDir:           dataDir,
		allowedSQLiteRoot: allowedSQLiteRoot,
		store:             st,
		creds:             credStore,
		drivers:           mgr,
		exec:              executor.NewEngine(mgr),
		exports:           executor.NewExportManager(),
		jobs:              jobs.NewManager(),
		plans:             dba.NewPlanRegistry(),
		topSQL:            monitor.NewTopSQLTracker(),
		mongoWatch:        dba.NewMongoWatchManager(),
		mongoCollMeta:     map[string]map[string]driver.CatalogNode{},
		mongoCollFetching: map[string]bool{},
		defaultLocale:     defaultLocale,
		osLocale:          osLocale,
		backups:           map[string]string{},
		backupAliases:     map[string]string{},
		shardAudits:       map[string]*dba.ShardAuditReport{},
		schemaDiffs:       map[string]*dba.SchemaDiffReport{},
		schemaProfiles:    map[string]*dba.SchemaProfileReport{},
		redisKeyProfiles:  map[string]*dba.RedisKeyProfileReport{},
		redisBigKeys:      map[string]*dba.RedisBigKeyReport{},
		redisActiveJobs:   map[string]string{},
		approvedSQLPaths:  map[string]bool{},
	}, nil
}

// Close releases all open database connections and closes SQLite cleanly.
func (s *TableFoldService) Close() {
	if s.mongoWatch != nil {
		s.mongoWatch.CloseAll()
	}
	if s.drivers != nil {
		s.drivers.CloseAll()
	}
	if s.store != nil {
		_ = s.store.Close()
	}
}

func (s *TableFoldService) AppInfo() AppInfo {
	return AppInfo{
		Name:        "TableFold",
		Version:     s.version,
		License:     "GPL-3.0-or-later",
		Mode:        s.mode,
		CredBackend: s.creds.Backend(),
		DataDir:     s.dataDir,
		OSLocale:    s.osLocale,
		Locale:      string(s.DefaultLocale()),
	}
}

// DefaultLocale returns the service-level fallback locale (normalized, defaulting to "en").
func (s *TableFoldService) DefaultLocale() i18n.Locale {
	s.localeMu.RLock()
	loc := s.defaultLocale
	s.localeMu.RUnlock()
	if loc == "" {
		return i18n.LocaleEN
	}
	return loc
}

// GetLocale returns the current default locale string (used by Wails desktop bindings).
func (s *TableFoldService) GetLocale() string {
	return string(s.DefaultLocale())
}

// SetLocale updates the service-level default locale and returns the normalized effective value.
func (s *TableFoldService) SetLocale(locale string) string {
	norm := i18n.ResolveLocale(locale)
	s.localeMu.Lock()
	s.defaultLocale = norm
	s.localeMu.Unlock()
	return string(norm)
}

func (s *TableFoldService) localeCtx(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return i18n.WithLocale(ctx, i18n.FromContext(ctx, s.DefaultLocale()))
}

// ---------- Connection Management ----------

func (s *TableFoldService) ListConnections() ([]driver.ConnectionProfile, error) {
	return s.store.ListConnections(context.Background())
}

func (s *TableFoldService) SaveConnection(req SaveConnectionRequest) (driver.ConnectionProfile, error) {
	return s.SaveConnectionCtx(context.Background(), req)
}

func (s *TableFoldService) SaveConnectionCtx(ctx context.Context, req SaveConnectionRequest) (driver.ConnectionProfile, error) {
	ctx = s.localeCtx(ctx)
	loc := i18n.FromContext(ctx)
	p := req.Profile
	if strings.TrimSpace(p.Name) == "" {
		return driver.ConnectionProfile{}, errors.New(i18n.T(ctx, "app.conn_name_required"))
	}
	if p.Dialect == driver.DialectSQLite {
		cfg := p.NormalizedSQLiteConfig()
		resolvedPath, err := driver.ValidateSQLitePathWithLocale(cfg.FilePath, s.allowedSQLiteRoot, loc)
		if err != nil {
			return driver.ConnectionProfile{}, err
		}
		cfg.FilePath = resolvedPath
		p.Host = resolvedPath
		p.Port = 0
		if p.Database == "" {
			p.Database = "main"
		}
		if cfg.Mode != "rw" {
			p.ReadOnly = true
		}
		p.SQLite = &cfg
	} else if p.Dialect == driver.DialectMongoDB {
		cfg, err := p.NormalizedMongoConfigWithLocale(loc)
		if err != nil {
			return driver.ConnectionProfile{}, err
		}
		if strings.TrimSpace(p.Host) == "" && cfg.URI == "" {
			return driver.ConnectionProfile{}, errors.New(i18n.T(ctx, "app.mongo_host_or_uri_required"))
		}
		if p.Host == "" && cfg.URI != "" {
			p.Host = cfg.URI
		}
		if p.Port <= 0 && cfg.URI == "" {
			p.Port = 27017
		}
		p.Mongo = &cfg
	} else if p.Dialect == driver.DialectRedis {
		cfg, err := p.NormalizedRedisConfigWithLocale(loc)
		if err != nil {
			return driver.ConnectionProfile{}, err
		}
		if strings.TrimSpace(p.Host) == "" && cfg.URI == "" && len(cfg.Addrs) == 0 {
			return driver.ConnectionProfile{}, errors.New(i18n.T(ctx, "app.redis_host_or_uri_required"))
		}
		if p.Host == "" && cfg.URI != "" {
			p.Host = cfg.URI
		} else if p.Host == "" && len(cfg.Addrs) > 0 {
			p.Host = strings.Join(cfg.Addrs, ",")
		}
		if p.Port <= 0 && cfg.URI == "" {
			p.Port = 6379
		}
		if strings.TrimSpace(p.Database) == "" || cfg.Mode == "cluster" {
			p.Database = fmt.Sprintf("db%d", cfg.DB)
		} else {
			dbName, dbIdx := driver.ResolveRedisDBScope(p.Database, p)
			p.Database = dbName
			cfg.DB = dbIdx
		}
		p.Redis = &cfg
	} else {
		if strings.TrimSpace(p.Host) == "" {
			return driver.ConnectionProfile{}, errors.New(i18n.T(ctx, "app.host_required"))
		}
	}
	if p.ID == "" {
		p.ID = fmt.Sprintf("conn-%d", time.Now().UnixMilli())
	}
	if p.CredentialRef == "" {
		p.CredentialRef = p.ID
	}
	if p.Port <= 0 && p.Dialect != driver.DialectSQLite && p.Dialect != driver.DialectMongoDB && p.Dialect != driver.DialectRedis {
		if p.Dialect == driver.DialectPostgres {
			p.Port = 5432
		} else {
			p.Port = 3306
		}
	}

	// Merge secrets: only overwrite stored password if user entered a non-empty value.
	existingSec := s.loadSecrets(p.CredentialRef)
	merged := existingSec
	if req.Secrets.Password != "" {
		merged.Password = req.Secrets.Password
	}
	if req.Secrets.SSHPassword != "" {
		merged.SSHPassword = req.Secrets.SSHPassword
	}
	if req.Secrets.SSHPassphrase != "" {
		merged.SSHPassphrase = req.Secrets.SSHPassphrase
	}
	if req.Secrets.SentinelPassword != "" {
		merged.SentinelPassword = req.Secrets.SentinelPassword
	}
	if err := s.saveSecrets(p.CredentialRef, merged); err != nil {
		return driver.ConnectionProfile{}, fmt.Errorf("%s: %w", i18n.T(ctx, "app.save_creds_fail"), err)
	}

	if err := s.store.SaveConnection(context.Background(), p); err != nil {
		return driver.ConnectionProfile{}, err
	}
	// Reset existing driver pool so updated credentials/host take effect immediately.
	s.drivers.CloseConnection(p.ID)
	if len(p.Databases) > 0 {
		_ = s.store.SaveDatabases(context.Background(), p.ID, p.Databases)
	}
	return p, nil
}

func (s *TableFoldService) DeleteConnection(id string) error {
	ctx := context.Background()
	p, _ := s.store.GetConnection(ctx, id)
	s.drivers.CloseConnection(id)
	if p != nil && p.CredentialRef != "" {
		_ = s.creds.Delete(p.CredentialRef)
	}
	return s.store.DeleteConnection(ctx, id)
}

func (s *TableFoldService) TestConnection(req SaveConnectionRequest) TestConnectionResult {
	return s.TestConnectionCtx(context.Background(), req)
}

func (s *TableFoldService) TestConnectionCtx(ctx context.Context, req SaveConnectionRequest) TestConnectionResult {
	ctx = s.localeCtx(ctx)
	start := time.Now()
	sec := req.Secrets
	if req.Profile.CredentialRef != "" {
		stored := s.loadSecrets(req.Profile.CredentialRef)
		if sec.Password == "" {
			sec.Password = stored.Password
		}
		if sec.SSHPassword == "" {
			sec.SSHPassword = stored.SSHPassword
		}
		if sec.SSHPassphrase == "" {
			sec.SSHPassphrase = stored.SSHPassphrase
		}
		if sec.SentinelPassword == "" {
			sec.SentinelPassword = stored.SentinelPassword
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	verDet, err := driver.TestConnectionDetailed(cctx, req.Profile, sec, s.allowedSQLiteRoot)
	if err != nil {
		return TestConnectionResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	return TestConnectionResult{
		OK:                true,
		ServerVersion:     verDet.ServerVersion,
		Databases:         verDet.Databases,
		EffectiveDatabase: verDet.EffectiveDatabase,
		LatencyMs:         time.Since(start).Milliseconds(),
		WalWarning:        verDet.WalWarning,
		WalBytes:          verDet.WalBytes,
		Capabilities:      verDet.Capabilities,
	}
}

func (s *TableFoldService) ListDatabases(connID string) ([]string, error) {
	return s.ListDatabasesCtx(context.Background(), connID)
}

func (s *TableFoldService) ListDatabasesCtx(ctx context.Context, connID string) ([]string, error) {
	cctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(cctx, connID)
	if err != nil {
		return nil, err
	}
	dbs, err := drv.ListDatabases(cctx)
	if err != nil {
		return nil, err
	}
	_ = s.store.SaveDatabases(cctx, connID, dbs)
	if drv.Dialect() == driver.DialectPostgres {
		if p, perr := s.store.GetConnection(cctx, connID); perr == nil && p != nil && p.Database == "public" {
			effDB := driver.DefaultPostgresDatabase(drv.Profile())
			if effDB != "" && effDB != "public" {
				p.Database = effDB
				_ = s.store.SaveConnection(cctx, *p)
			}
		}
	}
	if ver, perr := drv.Ping(cctx); perr == nil && ver != "" {
		_ = s.store.UpdateConnectionVersion(cctx, connID, ver)
	}
	return dbs, nil
}

// ---------- Catalog (60k+ Tables) ----------

func (s *TableFoldService) SyncCatalog(connID, schema string) (SyncCatalogResult, error) {
	return s.SyncCatalogCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) SyncCatalogCtx(ctx context.Context, connID, schema string) (SyncCatalogResult, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 3*time.Minute)
	defer cancel()

	drv, storeScope, err := s.getDriverForScope(ctx, connID, schema)
	if err != nil {
		return SyncCatalogResult{}, err
	}
	tables, err := drv.ListTables(ctx, storeScope)
	if err != nil {
		return SyncCatalogResult{}, err
	}

	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.Name
	}
	rules := s.loadRules(ctx, connID, storeScope)
	var classified []metadata.TableClassification
	if rd, ok := drv.(*driver.RedisDriver); ok {
		classified = metadata.ClassifyRedisKeys(names, rules, rd.Config().KeySeparators)
	} else {
		classified = metadata.ClassifyTables(names, rules)
	}
	entries := make([]store.CatalogEntry, len(classified))
	groupSet := map[string]struct{}{}
	for i, c := range classified {
		entries[i] = store.CatalogEntry{
			TableName:   c.TableName,
			GroupKey:    c.GroupKey,
			GroupKind:   c.GroupKind,
			RuleID:      c.RuleID,
			DisplayName: c.DisplayName,
		}
		groupSet[c.GroupKey] = struct{}{}
	}
	if err := s.store.ReplaceCatalogTables(ctx, connID, storeScope, entries); err != nil {
		return SyncCatalogResult{}, err
	}
	fp, _ := drv.CatalogFingerprint(ctx, storeScope)
	_ = s.store.SaveCatalogMeta(ctx, connID, storeScope, int64(len(entries)), fp.Fingerprint)
	if md, ok := drv.(*driver.MongoDriver); ok {
		s.refreshMongoCollMeta(ctx, connID, storeScope, md)
	}
	return SyncCatalogResult{
		TotalTables: len(entries),
		TotalGroups: len(groupSet),
		DurationMs:  time.Since(start).Milliseconds(),
	}, nil
}

// CheckCatalogDrift runs a 1-row remote fingerprint query to detect table additions/drops/renames without full scan.
func (s *TableFoldService) CheckCatalogDrift(connID, schema string) (CatalogDriftResult, error) {
	return s.CheckCatalogDriftCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) CheckCatalogDriftCtx(ctx context.Context, connID, schema string) (CatalogDriftResult, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()

	drv, storeScope, err := s.getDriverForScope(ctx, connID, schema)
	if err != nil {
		return CatalogDriftResult{}, err
	}
	fp, err := drv.CatalogFingerprint(ctx, storeScope)
	if err != nil {
		return CatalogDriftResult{}, err
	}

	meta, err := s.store.GetCatalogMeta(ctx, connID, storeScope)
	if err != nil {
		return CatalogDriftResult{}, err
	}
	res := CatalogDriftResult{
		ConnID:            connID,
		Schema:            storeScope,
		RemoteCount:       fp.TableCount,
		RemoteFingerprint: fmt.Sprintf("%d:%s", fp.TableCount, fp.Fingerprint),
		DurationMs:        time.Since(start).Milliseconds(),
	}
	if meta == nil {
		cachedCnt, _ := s.store.CountCatalogTables(ctx, connID, storeScope)
		res.CachedCount = cachedCnt
		res.Delta = fp.TableCount - cachedCnt
		if cachedCnt == 0 {
			res.NeverSynced = true
			res.Changed = fp.TableCount > 0
			return res, nil
		}
		// Backfill fingerprint for legacy catalogs synced before catalog_meta existed.
		if fp.TableCount == cachedCnt {
			_ = s.store.SaveCatalogMeta(ctx, connID, storeScope, cachedCnt, fp.Fingerprint)
			res.Changed = false
		} else {
			res.Changed = true
		}
		return res, nil
	}

	res.CachedCount = meta.TableCount
	res.LastSyncedAt = meta.SyncedAt
	res.Delta = fp.TableCount - meta.TableCount
	res.Changed = fp.TableCount != meta.TableCount || (meta.Fingerprint != "" && fp.Fingerprint != "" && fp.Fingerprint != meta.Fingerprint)
	if drv.Dialect() == driver.DialectRedis {
		// TTL expirations fluctuate key counts continuously; suppress false drift banners once synced.
		res.Delta = 0
		res.Changed = false
	}
	return res, nil
}

// InspectCatalogDiff computes exact added & removed physical tables between remote DB and local SQLite cache,
// grouped by logical table rules so users can see whether changes are routine sharded tables or new schema objects.
func (s *TableFoldService) InspectCatalogDiff(connID, schema string) (CatalogDiffResult, error) {
	return s.InspectCatalogDiffCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) InspectCatalogDiffCtx(ctx context.Context, connID, schema string) (CatalogDiffResult, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 2*time.Minute)
	defer cancel()

	drv, storeScope, err := s.getDriverForScope(ctx, connID, schema)
	if err != nil {
		return CatalogDiffResult{}, err
	}
	remoteTables, err := drv.ListTables(ctx, storeScope)
	if err != nil {
		return CatalogDiffResult{}, err
	}
	cachedTables, err := s.store.ListAllTablesInSchema(ctx, connID, storeScope)
	if err != nil {
		return CatalogDiffResult{}, err
	}
	meta, _ := s.store.GetCatalogMeta(ctx, connID, storeScope)
	fp, _ := drv.CatalogFingerprint(ctx, storeScope)

	cachedSet := make(map[string]struct{}, len(cachedTables))
	for _, t := range cachedTables {
		cachedSet[t] = struct{}{}
	}
	remoteSet := make(map[string]struct{}, len(remoteTables))
	var added []string
	for _, t := range remoteTables {
		remoteSet[t.Name] = struct{}{}
		if _, ok := cachedSet[t.Name]; !ok {
			added = append(added, t.Name)
		}
	}
	var removed []string
	for _, t := range cachedTables {
		if _, ok := remoteSet[t]; !ok {
			removed = append(removed, t)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)

	rules := s.loadRules(ctx, connID, storeScope)
	combined := make([]string, 0, len(added)+len(removed))
	combined = append(combined, added...)
	combined = append(combined, removed...)
	classified := metadata.ClassifyTables(combined, rules)
	byTable := make(map[string]metadata.TableClassification, len(classified))
	for _, c := range classified {
		byTable[c.TableName] = c
	}

	groupMap := make(map[string]*CatalogDiffGroup)
	const maxItemsPerGroup = 200
	truncated := false

	addToGroup := func(tbl string, isAdded bool) {
		c := byTable[tbl]
		gk := c.GroupKey
		if gk == "" {
			gk = tbl
		}
		g, ok := groupMap[gk]
		if !ok {
			disp := c.DisplayName
			if disp == "" {
				disp = gk
			}
			kind := c.GroupKind
			if kind == "" {
				kind = "single"
			}
			g = &CatalogDiffGroup{GroupKey: gk, DisplayName: disp, Kind: kind}
			groupMap[gk] = g
		}
		if isAdded {
			if len(g.Added) < maxItemsPerGroup {
				g.Added = append(g.Added, tbl)
			} else {
				truncated = true
			}
		} else {
			if len(g.Removed) < maxItemsPerGroup {
				g.Removed = append(g.Removed, tbl)
			} else {
				truncated = true
			}
		}
	}
	for _, t := range added {
		addToGroup(t, true)
	}
	for _, t := range removed {
		addToGroup(t, false)
	}

	groups := make([]CatalogDiffGroup, 0, len(groupMap))
	for _, g := range groupMap {
		groups = append(groups, *g)
	}
	sort.Slice(groups, func(i, j int) bool {
		ci := len(groups[i].Added) + len(groups[i].Removed)
		cj := len(groups[j].Added) + len(groups[j].Removed)
		if ci != cj {
			return ci > cj
		}
		return groups[i].GroupKey < groups[j].GroupKey
	})

	lastSynced := ""
	if meta != nil {
		lastSynced = meta.SyncedAt
	}
	return CatalogDiffResult{
		ConnID:            connID,
		Schema:            storeScope,
		CachedCount:       len(cachedTables),
		RemoteCount:       len(remoteTables),
		AddedTotal:        len(added),
		RemovedTotal:      len(removed),
		RemoteFingerprint: fmt.Sprintf("%d:%s", fp.TableCount, fp.Fingerprint),
		LastSyncedAt:      lastSynced,
		Groups:            groups,
		Truncated:         truncated,
		DurationMs:        time.Since(start).Milliseconds(),
	}, nil
}

func (s *TableFoldService) ListGroups(connID, schema string) ([]metadata.TableGroup, error) {
	return s.ListGroupsCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) ListGroupsCtx(ctx context.Context, connID, schema string) ([]metadata.TableGroup, error) {
	ctx = s.localeCtx(ctx)
	loc := i18n.FromContext(ctx)
	scope := s.canonicalScope(ctx, connID, schema)
	groups, err := s.store.ListCatalogGroups(ctx, connID, scope)
	if err != nil {
		return nil, err
	}
	rules := s.loadRules(ctx, connID, scope)
	if len(rules) > 0 {
		byID := make(map[string]sharding.Rule, len(rules))
		byKey := make(map[string]sharding.Rule, len(rules))
		for _, r := range rules {
			byID[r.ID] = r
			byKey["@"+r.LogicalTable] = r
		}
		for i := range groups {
			r, ok := byID[groups[i].RuleID]
			if !ok {
				r, ok = byKey[groups[i].Key]
			}
			if ok {
				branches := r.OrderedBranches()
				params := r.Strategy.Params
				if params == nil {
					params = []string{}
				}
				bindings := r.EffectiveWhereBindingsWithLocale(loc)
				if bindings == nil {
					bindings = []sharding.WhereBinding{}
				}
				groups[i].GroupPattern = r.GroupPattern
				groups[i].Route = &metadata.RouteSpec{
					Strategy:      string(r.Strategy.Type),
					Params:        params,
					Branches:      branches,
					WhereBindings: bindings,
				}
			}
		}
	}
	if templates, err := s.store.ListSchemaTemplates(ctx, connID, scope); err == nil && len(templates) > 0 {
		for i := range groups {
			det := templates[groups[i].Key]
			if det == nil && groups[i].TemplateName != "" {
				det = templates[groups[i].TemplateName]
			}
			if det == nil || len(det.Columns) == 0 {
				continue
			}
			cols := make([]metadata.GroupColumn, len(det.Columns))
			for j, c := range det.Columns {
				cols[j] = metadata.GroupColumn{
					Name:       c.Name,
					Type:       c.Type,
					PrimaryKey: c.PrimaryKey,
					Nullable:   c.Nullable,
				}
			}
			groups[i].Columns = cols
			groups[i].NoPK = det.NoPK
			groups[i].EstimatedRows = det.EstimatedRow
			groups[i].IndexCount = len(det.Indexes)
		}
	}
	if p, perr := s.store.GetConnection(ctx, connID); perr == nil && p.Dialect == driver.DialectMongoDB {
		cacheKey := connID + ":" + scope
		s.mongoCollMetaMu.RLock()
		byName, hasCache := s.mongoCollMeta[cacheKey]
		s.mongoCollMetaMu.RUnlock()
		if !hasCache {
			s.scheduleMongoCollMetaRefresh(connID, scope)
		} else if len(byName) > 0 {
			for i := range groups {
				node, ok := byName[groups[i].TemplateName]
				if !ok {
					node, ok = byName[groups[i].Key]
				}
				if !ok {
					continue
				}
				if len(node.Badges) > 0 {
					groups[i].Badges = append([]string(nil), node.Badges...)
				}
				if ct := node.Meta["collectionType"]; ct != "" {
					groups[i].CollectionType = ct
				}
				if node.Meta["hasValidator"] == "true" {
					groups[i].HasValidator = true
				}
				if vl := node.Meta["validationLevel"]; vl != "" {
					groups[i].ValidationLevel = vl
				}
			}
		}
	}
	return groups, nil
}

func (s *TableFoldService) refreshMongoCollMeta(ctx context.Context, connID, scope string, md *driver.MongoDriver) {
	if md == nil {
		return
	}
	lcCtx, lcCancel := context.WithTimeout(ctx, 3*time.Second)
	children, err := md.ListChildren(lcCtx, driver.CatalogPath{Catalog: scope})
	lcCancel()
	byName := make(map[string]driver.CatalogNode, len(children))
	if err == nil {
		for _, ch := range children {
			byName[ch.Path.Name] = ch
			if ch.DisplayName != "" {
				byName[ch.DisplayName] = ch
			}
			if filesName := ch.Meta["files"]; filesName != "" {
				byName[filesName] = ch
			}
			if chunksName := ch.Meta["chunks"]; chunksName != "" {
				byName[chunksName] = ch
			}
		}
	}
	s.mongoCollMetaMu.Lock()
	s.mongoCollMeta[connID+":"+scope] = byName
	s.mongoCollMetaMu.Unlock()
}

func (s *TableFoldService) scheduleMongoCollMetaRefresh(connID, scope string) {
	cacheKey := connID + ":" + scope
	s.mongoCollMetaMu.Lock()
	if s.mongoCollFetching[cacheKey] {
		s.mongoCollMetaMu.Unlock()
		return
	}
	s.mongoCollFetching[cacheKey] = true
	s.mongoCollMetaMu.Unlock()

	go func() {
		defer func() {
			s.mongoCollMetaMu.Lock()
			delete(s.mongoCollFetching, cacheKey)
			s.mongoCollMetaMu.Unlock()
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		drv, err := s.getDriver(bgCtx, connID)
		if err != nil {
			s.mongoCollMetaMu.Lock()
			s.mongoCollMeta[cacheKey] = map[string]driver.CatalogNode{}
			s.mongoCollMetaMu.Unlock()
			return
		}
		if md, ok := drv.(*driver.MongoDriver); ok {
			s.refreshMongoCollMeta(bgCtx, connID, scope, md)
		}
	}()
}

func (s *TableFoldService) ListGroupShards(req ListShardsRequest) (ListShardsResult, error) {
	ctx := context.Background()
	scope := s.canonicalScope(ctx, req.ConnID, req.Schema)
	shards, total, err := s.store.ListGroupShards(ctx, req.ConnID, scope, req.GroupKey, req.Filter, req.Offset, req.Limit)
	if err != nil {
		return ListShardsResult{}, err
	}
	if drv, err := s.getDriver(ctx, req.ConnID); err == nil {
		if rd, ok := drv.(*driver.RedisDriver); ok && (len(shards) == 0 || req.Filter != "") {
			// Fall back to / enrich with live bounded SCAN MATCH when group keys aren't in sample cache.
			glob := ""
			for _, r := range s.loadRules(ctx, req.ConnID, scope) {
				if "@"+r.LogicalTable == req.GroupKey || r.LogicalTable == req.GroupKey {
					glob = r.ToRedisMatchGlob()
					break
				}
			}
			if glob == "" && strings.TrimSpace(req.Filter) != "" {
				glob = "*" + strings.TrimSpace(req.Filter) + "*"
			}
			if glob != "" {
				limit := req.Limit
				if limit <= 0 || limit > 500 {
					limit = 200
				}
				if scopedDrv, _, serr := s.getDriverForScope(ctx, req.ConnID, req.Schema); serr == nil {
					if srd, ok := scopedDrv.(*driver.RedisDriver); ok {
						rd = srd
					}
				}
				if liveKeys, lerr := rd.SampleKeys(ctx, glob, limit+req.Offset); lerr == nil && len(liveKeys) > 0 {
					seen := make(map[string]struct{}, len(shards)+len(liveKeys))
					merged := make([]string, 0, len(shards)+len(liveKeys))
					filterLow := strings.ToLower(strings.TrimSpace(req.Filter))
					for _, k := range shards {
						seen[k] = struct{}{}
						merged = append(merged, k)
					}
					for _, k := range liveKeys {
						if _, ok := seen[k]; ok {
							continue
						}
						if filterLow != "" && !strings.Contains(strings.ToLower(k), filterLow) {
							continue
						}
						seen[k] = struct{}{}
						merged = append(merged, k)
					}
					sort.Strings(merged)
					total = len(merged)
					if req.Offset < len(merged) {
						end := req.Offset + limit
						if end > len(merged) {
							end = len(merged)
						}
						shards = merged[req.Offset:end]
					} else {
						shards = []string{}
					}
				}
			}
		}
	}
	return ListShardsResult{Shards: shards, Total: total}, nil
}

func (s *TableFoldService) SearchCatalog(req SearchCatalogRequest) (SearchCatalogResult, error) {
	start := time.Now()
	ctx := context.Background()
	scope := s.canonicalScope(ctx, req.ConnID, req.Schema)
	hits, total, err := s.store.SearchCatalog(ctx, req.ConnID, scope, req.Query, req.Limit)
	if err != nil {
		return SearchCatalogResult{}, err
	}
	return SearchCatalogResult{
		Hits:       hits,
		Total:      total,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func (s *TableFoldService) GetGroupSchema(connID, schema, groupKey string, forceRefresh bool) (*driver.TableDetail, error) {
	return s.GetGroupSchemaCtx(context.Background(), connID, schema, groupKey, forceRefresh)
}

func (s *TableFoldService) GetGroupSchemaCtx(ctx context.Context, connID, schema, groupKey string, forceRefresh bool) (*driver.TableDetail, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()

	scope := s.canonicalScope(ctx, connID, schema)
	if !forceRefresh {
		if cached, err := s.store.GetSchemaTemplate(ctx, connID, scope, groupKey); err == nil && cached != nil {
			return cached, nil
		}
	}

	// Pick representative physical table for groupKey (or treat groupKey itself as a physical table name).
	repTable := strings.TrimPrefix(groupKey, "@")
	if shards, _, err := s.store.ListGroupShards(ctx, connID, scope, groupKey, "", 0, 1); err == nil && len(shards) > 0 {
		repTable = shards[0]
	}

	drv, storeScope, err := s.getDriverForScope(ctx, connID, scope)
	if err != nil {
		return nil, err
	}
	detail, err := drv.DescribeTable(ctx, storeScope, repTable)
	if err != nil {
		return nil, err
	}
	_ = s.store.SaveSchemaTemplate(ctx, connID, storeScope, groupKey, detail)
	return detail, nil
}

// ---------- Query Execution, Keyset Pagination, Safe Updates, Manual Tx ----------

func (s *TableFoldService) ExecuteScript(req executor.ExecRequest) (executor.ExecOutcome, error) {
	return s.ExecuteScriptCtx(context.Background(), req)
}

func (s *TableFoldService) ExecuteScriptCtx(ctx context.Context, req executor.ExecRequest) (executor.ExecOutcome, error) {
	ctx = s.localeCtx(ctx)
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return executor.ExecOutcome{}, err
	}
	if drv.Dialect() == driver.DialectMongoDB {
		return s.MongoRunCtx(ctx, mongoql.RunRequest{
			RunID:  req.RunID,
			TabID:  req.TabID,
			ConnID: req.ConnID,
			DB:     req.Schema,
			Script: req.SQL,
			Limit:  req.Limit,
		})
	}
	if drv.Dialect() == driver.DialectRedis {
		return s.RedisRunCtx(ctx, redisql.RunRequest{
			RunID:  req.RunID,
			TabID:  req.TabID,
			ConnID: req.ConnID,
			DB:     storeScope,
			Script: req.SQL,
			Limit:  req.Limit,
		})
	}
	req.Schema = storeScope

	// MySQL Online DDL COPY > 1GB Safety Interceptor on PROD connections.
	if (drv.Dialect() == driver.DialectMySQL || drv.Dialect() == driver.DialectMariaDB) && drv.Profile().Env == driver.EnvProd {
		if prechecks, perr := dba.PrecheckMySQLScriptDDL(ctx, drv, req.Schema, req.SQL); perr == nil {
			for _, pc := range prechecks {
				if pc.ProdBlocked {
					redacted := audit.RedactSecrets(strings.TrimSpace(req.SQL))
					audit.Record(ctx, s.store, audit.Entry{
						ConnID:    req.ConnID,
						Env:       string(drv.Profile().Env),
						Action:    "exec:online_ddl_block",
						Risk:      string(dba.RiskHigh),
						Statement: redacted,
						Result:    "rejected",
						Error:     i18n.T(ctx, "app.prod_copy_ddl_audit", pc.Schema, pc.Table),
					})
					cmdHint := pc.GhostCommand
					if cmdHint == "" {
						cmdHint = pc.PtOscCommand
					} else if pc.PtOscCommand != "" {
						cmdHint = pc.GhostCommand + "\n\n" + i18n.T(ctx, "app.prod_copy_ddl_ptosc_alt") + pc.PtOscCommand
					}
					msgText := i18n.T(ctx, "app.prod_copy_ddl_msg", pc.Schema, pc.Table, float64(pc.TableBytes)/float64(int64(1)<<30))
					return executor.ExecOutcome{
						ResultSets: []executor.ResultSet{},
						Messages: []executor.Message{{
							ID:         fmt.Sprintf("m-ddlblock-%d", time.Now().UnixNano()),
							Time:       time.Now().Format("15:04:05"),
							Level:      "error",
							Text:       msgText,
							Code:       "ERR_PROD_COPY_DDL",
							Rejected:   true,
							Suggestion: cmdHint,
						}},
					}, nil
				}
			}
		}
	}

	rules := s.loadRules(ctx, req.ConnID, req.Schema)
	lookup := s.lookupFor(req.ConnID, req.Schema)
	schemaFn := func(c context.Context, sch, tbl string) (*driver.TableDetail, error) {
		return s.resolveTableDetail(c, req.ConnID, sch, tbl, drv)
	}

	outcome := s.exec.ExecuteScript(ctx, req, drv, rules, lookup, schemaFn)
	hasErr := false
	for _, m := range outcome.Messages {
		if m.Level == "error" {
			hasErr = true
			break
		}
	}
	redactedSQL := audit.RedactSecrets(strings.TrimSpace(req.SQL))
	_ = s.store.AddQueryHistory(ctx, store.QueryHistoryRecord{
		ID:         fmt.Sprintf("h-%d", time.Now().UnixNano()),
		DocID:      req.TabID,
		ConnID:     req.ConnID,
		DB:         req.Schema,
		SQL:        redactedSQL,
		OK:         !hasErr && !outcome.Cancelled,
		DurationMs: outcome.DurationMs,
		Rows:       int64(outcome.RowsTotal),
		At:         time.Now().UnixMilli(),
	})
	// Record audit_log entry when script contains writes/DDL, was rejected/failed, or auditReadOnly is enabled.
	stmts := executor.SplitStatementsWithDialect(req.SQL, drv.Dialect())
	hasWrite := false
	isDestructive := false
	isRejected := !outcome.Cancelled && hasErr && func() bool {
		for _, m := range outcome.Messages {
			if m.Level == "error" && m.Rejected {
				return true
			}
		}
		return false
	}()
	for _, st := range stmts {
		m := executor.AnalyzeStatementWithDialect(st.Text, drv.Dialect())
		upper := strings.ToUpper(strings.TrimSpace(st.Text))
		if strings.HasPrefix(upper, "DROP ") || strings.HasPrefix(upper, "TRUNCATE ") || (isRejected && strings.Contains(upper, "DELETE ")) {
			isDestructive = true
		}
		if m.Kind == executor.KindWrite || m.Kind == executor.KindDDL || m.IsMutatingPragma {
			hasWrite = true
		}
	}
	if hasWrite || hasErr || isRejected || s.GetAuditReadOnly() {
		resState := "ok"
		if outcome.Cancelled {
			resState = "cancelled"
		} else if isRejected {
			resState = "rejected"
		} else if hasErr {
			resState = "error"
		}
		risk := string(dba.RiskRead)
		if isDestructive {
			risk = string(dba.RiskDestructive)
		} else if hasWrite || isRejected {
			risk = string(dba.RiskHigh)
		}
		errSummary := ""
		if hasErr {
			for _, m := range outcome.Messages {
				if m.Level == "error" {
					errSummary = m.Text
					break
				}
			}
		}
		audit.Record(ctx, s.store, audit.Entry{
			ConnID:     req.ConnID,
			Env:        string(drv.Profile().Env),
			Action:     "exec",
			Risk:       risk,
			Statement:  redactedSQL,
			Result:     resState,
			Error:      errSummary,
			DurationMs: outcome.DurationMs,
		})
	}
	return outcome, nil
}

func (s *TableFoldService) LoadMoreKeyset(cur executor.KeysetCursor) (LoadMoreResult, error) {
	return s.LoadMoreKeysetCtx(context.Background(), cur)
}

func (s *TableFoldService) LoadMoreKeysetCtx(ctx context.Context, cur executor.KeysetCursor) (LoadMoreResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 60*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, cur.ConnID, cur.Schema)
	if err != nil {
		return LoadMoreResult{}, err
	}
	if md, ok := drv.(*driver.MongoDriver); ok {
		mr, err := mongoql.LoadMore(ctx, md, cur)
		if err != nil {
			return LoadMoreResult{}, err
		}
		if mr.Rows == nil {
			mr.Rows = []map[string]any{}
		}
		return LoadMoreResult{
			Rows:       mr.Rows,
			DocsEJSON:  mr.DocsEJSON,
			Cursor:     mr.Cursor,
			HasMore:    mr.HasMore,
			DurationMs: mr.DurationMs,
		}, nil
	}
	if rd, ok := drv.(*driver.RedisDriver); ok {
		rr, err := redisql.LoadMore(ctx, rd, cur)
		if err != nil {
			return LoadMoreResult{}, err
		}
		if rr.Rows == nil {
			rr.Rows = []map[string]any{}
		}
		return LoadMoreResult{
			Rows:       rr.Rows,
			Cursor:     rr.Cursor,
			HasMore:    rr.HasMore,
			DurationMs: rr.DurationMs,
		}, nil
	}
	cur.Schema = storeScope
	rows, next, hasMore, ms, err := s.exec.LoadMoreKeyset(ctx, drv, cur)
	if err != nil {
		return LoadMoreResult{}, err
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	return LoadMoreResult{Rows: rows, Cursor: next, HasMore: hasMore, DurationMs: ms}, nil
}

func (s *TableFoldService) ExactCount(req ExactCountRequest) (ExactCountResult, error) {
	return s.ExactCountCtx(context.Background(), req)
}

func (s *TableFoldService) ExactCountCtx(ctx context.Context, req ExactCountRequest) (ExactCountResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 120*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return ExactCountResult{}, err
	}
	if md, ok := drv.(*driver.MongoDriver); ok {
		cnt, ms, cerr := mongoql.CountDocumentsForScript(ctx, md, req.Schema, req.BaseSQL)
		if cerr != nil {
			return ExactCountResult{}, cerr
		}
		return ExactCountResult{Count: cnt, DurationMs: ms}, nil
	}
	cnt, ms, err := s.exec.ExactCount(ctx, drv, storeScope, req.BaseSQL)
	if err != nil {
		return ExactCountResult{}, err
	}
	return ExactCountResult{Count: cnt, DurationMs: ms}, nil
}

func (s *TableFoldService) CancelQuery(runID string) []int64 {
	return s.exec.CancelRun(runID)
}

func (s *TableFoldService) ExplainStatement(req ExplainRequest) (*executor.PlanResult, error) {
	return s.ExplainStatementCtx(context.Background(), req)
}

func (s *TableFoldService) ExplainStatementCtx(ctx context.Context, req ExplainRequest) (*executor.PlanResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 60*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return nil, err
	}
	if drv.Dialect() == driver.DialectMongoDB {
		md, ok := drv.(*driver.MongoDriver)
		if !ok {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
		}
		return dba.ExplainMongoScript(ctx, md, req.Schema, req.SQL, req.Mode)
	}
	if drv.Dialect() == driver.DialectRedis {
		rd, ok := drv.(*driver.RedisDriver)
		if !ok {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
		}
		return redisql.ExplainScript(ctx, rd, req.SQL)
	}
	req.Schema = storeScope

	meta := executor.AnalyzeStatementWithDialect(req.SQL, drv.Dialect())
	execSQL := req.SQL
	repShard := ""
	fanout := 1
	var fanoutTables []string

	if meta.LogicalTable != "" {
		rules := s.loadRules(ctx, req.ConnID, req.Schema)
		matchedRule := false
		for _, r := range rules {
			if "@"+r.LogicalTable == meta.LogicalTable {
				matchedRule = true
				effectiveParams := sharding.MergeParams(meta.ShardHint, sharding.ExtractParamsFromWhere(req.SQL, r))
				routeRes, rerr := sharding.ResolveRoute(ctx, r, effectiveParams, s.lookupFor(req.ConnID, req.Schema))
				if rerr != nil {
					return nil, rerr
				}
				if len(routeRes.Tables) == 0 {
					return nil, fmt.Errorf("%s", i18n.T(ctx, "app.logical_table_no_shards", meta.LogicalTable))
				}
				repShard = routeRes.Tables[0]
				fanout = routeRes.HitCount
				fanoutTables = routeRes.Tables
				quotedRep := `"` + strings.ReplaceAll(repShard, `"`, `""`) + `"`
				if drv.Dialect() != driver.DialectPostgres {
					quotedRep = "`" + strings.ReplaceAll(repShard, "`", "``") + "`"
				}
				execSQL = strings.ReplaceAll(req.SQL, meta.LogicalTable, quotedRep)
				break
			}
		}
		if !matchedRule {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "app.logical_table_no_rule", meta.LogicalTable))
		}
	} else if len(meta.ReferencedTables) > 0 {
		repShard = meta.ReferencedTables[0]
	}
	if repShard == "" {
		repShard = "(query)"
	}

	return executor.ExplainStatement(ctx, drv, req.Schema, req.StmtLabel, execSQL, repShard, fanout, fanoutTables, req.Mode)
}

func (s *TableFoldService) FoldTableNames(tables []string, rules []sharding.Rule) []metadata.TableGroup {
	return metadata.FoldTableNames(tables, rules, 50)
}

func (s *TableFoldService) GenerateSafeUpdateSQL(req executor.UpdateSQLRequest) executor.UpdateSQLResult {
	return s.GenerateSafeUpdateSQLCtx(context.Background(), req)
}

func (s *TableFoldService) GenerateSafeUpdateSQLCtx(ctx context.Context, req executor.UpdateSQLRequest) executor.UpdateSQLResult {
	req.Locale = i18n.FromContext(s.localeCtx(ctx))
	return executor.GenerateSafeUpdateSQL(req)
}

func (s *TableFoldService) GenerateSafeDeleteSQL(req executor.DeleteSQLRequest) executor.UpdateSQLResult {
	return s.GenerateSafeDeleteSQLCtx(context.Background(), req)
}

func (s *TableFoldService) GenerateSafeDeleteSQLCtx(ctx context.Context, req executor.DeleteSQLRequest) executor.UpdateSQLResult {
	req.Locale = i18n.FromContext(s.localeCtx(ctx))
	return executor.GenerateSafeDeleteSQL(req)
}

func (s *TableFoldService) ApplyEdits(req ApplyEditsRequest) (executor.Message, error) {
	return s.ApplyEditsCtx(context.Background(), req)
}

func (s *TableFoldService) ApplyEditsCtx(ctx context.Context, req ApplyEditsRequest) (executor.Message, error) {
	ctx = s.localeCtx(ctx)
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(cctx, req.ConnID, req.Schema)
	if err != nil {
		return executor.Message{}, err
	}
	risk := dba.RiskLow
	if len(req.SQLs) > 1 {
		risk = dba.RiskHigh
	} else {
		for _, sqlStmt := range req.SQLs {
			if executor.AnalyzeStatementWithDialect(sqlStmt, drv.Dialect()).Head == "DELETE" {
				risk = dba.RiskHigh
				break
			}
		}
	}
	start := time.Now()
	msg, err := s.exec.ApplyEdits(cctx, drv, storeScope, req.SQLs)
	resTag := "ok"
	errText := ""
	affected := int64(len(req.SQLs))
	if err != nil {
		resTag = "error"
		affected = 0
		if errors.Is(err, executor.ErrReadOnly) || errors.Is(err, executor.ErrGuardRejected) || errors.Is(err, mongoql.ErrReadOnlyViolation) || errors.Is(err, mongoql.ErrProdEmptyFilter) {
			resTag = "rejected"
		}
		errText = err.Error()
	}
	audit.Record(cctx, s.store, audit.Entry{
		ConnID:     req.ConnID,
		Env:        string(drv.Profile().Env),
		Action:     "applyEdits",
		Risk:       string(risk),
		Statement:  strings.Join(req.SQLs, "\n"),
		Affected:   affected,
		Result:     resTag,
		Error:      errText,
		DurationMs: time.Since(start).Milliseconds(),
	})
	return msg, err
}

func (s *TableFoldService) CommitTx(tabID string) error {
	return s.CommitTxCtx(context.Background(), tabID)
}

func (s *TableFoldService) CommitTxCtx(ctx context.Context, tabID string) error {
	cctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	return s.drivers.CommitTab(cctx, tabID)
}

func (s *TableFoldService) RollbackTx(tabID string) error {
	return s.RollbackTxCtx(context.Background(), tabID)
}

func (s *TableFoldService) RollbackTxCtx(ctx context.Context, tabID string) error {
	cctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	return s.drivers.RollbackTab(cctx, tabID)
}

func (s *TableFoldService) TxStatus(tabID string) driver.TxStatus {
	return s.drivers.TabTxStatus(tabID)
}

func (s *TableFoldService) ListQueryHistory(limit int) ([]store.QueryHistoryRecord, error) {
	return s.store.ListQueryHistory(context.Background(), limit)
}

func (s *TableFoldService) ClearQueryHistory() error {
	return s.store.ClearQueryHistory(context.Background())
}

// ---------- Sharding Rules ----------

func (s *TableFoldService) normalizeRuleSchema(ctx context.Context, connID, schema string) string {
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil || p == nil {
		return strings.TrimSpace(schema)
	}
	if p.Dialect == driver.DialectPostgres {
		_, _, canonical := driver.ResolvePostgresScope(schema, *p)
		return canonical
	}
	sch := strings.TrimSpace(schema)
	if sch != "" {
		return sch
	}
	if strings.TrimSpace(p.Database) != "" {
		return strings.TrimSpace(p.Database)
	}
	if len(p.Databases) > 0 && strings.TrimSpace(p.Databases[0]) != "" {
		return strings.TrimSpace(p.Databases[0])
	}
	if p.Dialect == driver.DialectSQLite {
		return "main"
	}
	return ""
}

func (s *TableFoldService) refoldCachedSchema(ctx context.Context, connID, schema string, rules []sharding.Rule) {
	if schema == "" {
		return
	}
	names, err := s.store.ListAllTablesInSchema(ctx, connID, schema)
	if err != nil || len(names) == 0 {
		return
	}
	classified := metadata.ClassifyTables(names, rules)
	entries := make([]store.CatalogEntry, len(classified))
	for i, c := range classified {
		entries[i] = store.CatalogEntry{
			TableName:   c.TableName,
			GroupKey:    c.GroupKey,
			GroupKind:   c.GroupKind,
			RuleID:      c.RuleID,
			DisplayName: c.DisplayName,
		}
	}
	_ = s.store.ReplaceCatalogTables(ctx, connID, schema, entries)
}

func (s *TableFoldService) GetRulePackYAML(connID, schema string) (string, error) {
	ctx := context.Background()
	sch := s.normalizeRuleSchema(ctx, connID, schema)
	return s.store.GetRulePackYAML(ctx, connID, sch)
}

func (s *TableFoldService) SaveRulePackYAML(connID, schema, raw string) (sharding.RulePack, error) {
	return s.SaveRulePackYAMLCtx(context.Background(), connID, schema, raw)
}

func (s *TableFoldService) SaveRulePackYAMLCtx(ctx context.Context, connID, schema, raw string) (sharding.RulePack, error) {
	ctx = s.localeCtx(ctx)
	sch := s.normalizeRuleSchema(ctx, connID, schema)
	if strings.TrimSpace(raw) == "" {
		if err := s.store.DeleteRulePackYAML(ctx, connID, sch); err != nil {
			return sharding.RulePack{}, err
		}
		s.refoldCachedSchema(ctx, connID, sch, nil)
		return sharding.RulePack{Version: 2, Rules: []sharding.Rule{}}, nil
	}
	pack, err := sharding.ImportYAMLWithLocale([]byte(raw), i18n.FromContext(ctx))
	if err != nil {
		return sharding.RulePack{}, err
	}
	if err := s.store.SaveRulePackYAML(ctx, connID, sch, raw); err != nil {
		return sharding.RulePack{}, err
	}
	// Immediately re-fold ONLY the target schema's locally cached catalog with the new rules (no remote DB round-trip).
	s.refoldCachedSchema(ctx, connID, sch, pack.Rules)
	return pack, nil
}

func (s *TableFoldService) ListSavedRulePacks() ([]store.SavedRulePackInfo, error) {
	return s.store.ListSavedRulePacks(context.Background())
}

func (s *TableFoldService) ValidateRulePackYAML(raw string) (sharding.RulePack, error) {
	return s.ValidateRulePackYAMLCtx(context.Background(), raw)
}

func (s *TableFoldService) ValidateRulePackYAMLCtx(ctx context.Context, raw string) (sharding.RulePack, error) {
	return sharding.ImportYAMLWithLocale([]byte(raw), i18n.FromContext(s.localeCtx(ctx)))
}

func (s *TableFoldService) InspectRulePack(req InspectRulesRequest) (sharding.PackInspection, error) {
	return s.InspectRulePackCtx(context.Background(), req)
}

func (s *TableFoldService) InspectRulePackCtx(ctx context.Context, req InspectRulesRequest) (sharding.PackInspection, error) {
	ctx = s.localeCtx(ctx)
	pack, err := sharding.ImportYAMLWithLocale([]byte(req.YAML), i18n.FromContext(ctx))
	if err != nil {
		return sharding.PackInspection{}, err
	}
	var tables []string
	if req.ConnID != "" {
		sch := s.normalizeRuleSchema(ctx, req.ConnID, req.Schema)
		if sch != "" {
			tables, _ = s.store.ListAllTablesInSchema(ctx, req.ConnID, sch)
		}
	}
	return sharding.InspectPack(tables, pack), nil
}

func (s *TableFoldService) GenerateRuleDrafts(req InspectRulesRequest) ([]sharding.RuleDraft, error) {
	ctx := context.Background()
	sch := req.Schema
	if req.ConnID != "" {
		sch = s.normalizeRuleSchema(ctx, req.ConnID, req.Schema)
	}
	var tables []string
	if req.ConnID != "" && sch != "" {
		var err error
		tables, err = s.store.ListAllTablesInSchema(ctx, req.ConnID, sch)
		if err != nil {
			return nil, err
		}
	}
	var existing []sharding.Rule
	if strings.TrimSpace(req.YAML) != "" {
		if pack, err := sharding.ImportYAML([]byte(req.YAML)); err == nil {
			existing = pack.Rules
		}
	} else if req.ConnID != "" {
		existing = s.loadRules(ctx, req.ConnID, sch)
	}

	initial := sharding.InferRuleDrafts(tables, existing, nil)
	if len(initial) == 0 || req.ConnID == "" || sch == "" {
		if initial == nil {
			return []sharding.RuleDraft{}, nil
		}
		return initial, nil
	}

	knownCols := map[string][]string{}
	for _, d := range initial {
		keys := []string{d.LogicalTable + "_*", "@" + d.LogicalTable}
		if len(d.SampleTables) > 0 {
			keys = append(keys, d.SampleTables[0])
		}
		for _, gk := range keys {
			if det, err := s.store.GetSchemaTemplate(ctx, req.ConnID, sch, gk); err == nil && det != nil && len(det.Columns) > 0 {
				cols := make([]string, 0, len(det.Columns))
				for _, c := range det.Columns {
					cols = append(cols, c.Name)
				}
				knownCols[d.LogicalTable] = cols
				break
			}
		}
	}
	if len(knownCols) == 0 {
		return initial, nil
	}
	return sharding.InferRuleDrafts(tables, existing, knownCols), nil
}

func (s *TableFoldService) ExportRulePackYAML(pack sharding.RulePack) (string, error) {
	out, err := sharding.ExportYAML(pack)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (s *TableFoldService) PreviewRoute(req RoutePreviewRequest) (sharding.RouteResult, error) {
	return s.PreviewRouteCtx(context.Background(), req)
}

func (s *TableFoldService) PreviewRouteCtx(ctx context.Context, req RoutePreviewRequest) (sharding.RouteResult, error) {
	ctx = s.localeCtx(ctx)
	scope := s.canonicalScope(ctx, req.ConnID, req.Schema)
	var rules []sharding.Rule
	if strings.TrimSpace(req.OverrideYAML) != "" {
		pack, err := sharding.ImportYAML([]byte(req.OverrideYAML))
		if err != nil {
			return sharding.RouteResult{}, err
		}
		rules = pack.Rules
	} else {
		rules = s.loadRules(ctx, req.ConnID, scope)
	}

	target := strings.TrimPrefix(req.LogicalTable, "@")
	for _, r := range rules {
		if r.LogicalTable == target {
			return sharding.ResolveRoute(ctx, r, req.Params, s.lookupFor(req.ConnID, scope))
		}
	}
	return sharding.RouteResult{}, fmt.Errorf("%s", i18n.T(ctx, "app.route_rule_not_found", target))
}

func (s *TableFoldService) ExpandUnionAll(req ExpandUnionAllRequest) (string, error) {
	return s.ExpandUnionAllCtx(context.Background(), req)
}

func (s *TableFoldService) ExpandUnionAllCtx(ctx context.Context, req ExpandUnionAllRequest) (string, error) {
	ctx = s.localeCtx(ctx)
	scope := s.canonicalScope(ctx, req.ConnID, req.Schema)
	params := req.Params
	target := strings.TrimPrefix(req.LogicalTable, "@")
	for _, r := range s.loadRules(ctx, req.ConnID, scope) {
		if r.LogicalTable == target {
			params = sharding.MergeParams(req.Params, sharding.ExtractParamsFromWhere(req.SQL, r))
			break
		}
	}
	routeRes, err := s.PreviewRouteCtx(ctx, RoutePreviewRequest{
		ConnID:       req.ConnID,
		Schema:       scope,
		LogicalTable: req.LogicalTable,
		Params:       params,
	})
	if err != nil {
		return "", err
	}
	dialect := "mysql"
	if p, err := s.store.GetConnection(ctx, req.ConnID); err == nil && p != nil {
		dialect = string(p.Dialect)
	}
	logical := req.LogicalTable
	if !strings.HasPrefix(logical, "@") {
		logical = "@" + logical
	}
	return sharding.ExpandUnionAllWithLocale(req.SQL, logical, routeRes.Tables, dialect, i18n.FromContext(ctx)), nil
}

// ---------- Streaming Export ----------

func (s *TableFoldService) StartFileExport(req executor.ExportRequest) (executor.ExportStatus, error) {
	return s.StartFileExportCtx(context.Background(), req)
}

func (s *TableFoldService) StartFileExportCtx(ctx context.Context, req executor.ExportRequest) (executor.ExportStatus, error) {
	ctx = s.localeCtx(ctx)
	if s.mode == "server" {
		cleanBase := filepath.Base(filepath.Clean(req.OutputPath))
		if cleanBase == "" || cleanBase == "." || cleanBase == ".." || cleanBase == string(filepath.Separator) {
			return executor.ExportStatus{}, fmt.Errorf("%s", i18n.T(ctx, "app.export_invalid_filename"))
		}
		exportDir := filepath.Join(s.dataDir, "exports")
		if err := os.MkdirAll(exportDir, 0o700); err != nil {
			return executor.ExportStatus{}, fmt.Errorf("%s: %w", i18n.T(ctx, "app.export_mkdir_fail"), err)
		}
		req.OutputPath = filepath.Join(exportDir, cleanBase)
	}
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return executor.ExportStatus{}, err
	}
	if md, ok := drv.(*driver.MongoDriver); ok {
		return mongoql.StartMongoFileExportContext(ctx, s.exports, md, req)
	}
	if rd, ok := drv.(*driver.RedisDriver); ok {
		return redisql.StartRedisFileExportContext(ctx, s.exports, rd, req)
	}
	req.Schema = storeScope
	rules := s.loadRules(ctx, req.ConnID, req.Schema)
	return s.exports.StartFileExportWithShardsContext(ctx, drv, req, rules, s.lookupFor(req.ConnID, req.Schema), nil)
}

// StreamExportToWriter streams a safe read-only export (including @logical_table) directly to w for HTTP downloads.
func (s *TableFoldService) StreamExportToWriter(ctx context.Context, req executor.ExportRequest, w io.Writer, onStart func()) (int64, error) {
	ctx = s.localeCtx(ctx)
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return 0, err
	}
	if md, ok := drv.(*driver.MongoDriver); ok {
		if onStart != nil {
			onStart()
		}
		return mongoql.StreamExport(ctx, md, req, w)
	}
	if rd, ok := drv.(*driver.RedisDriver); ok {
		if onStart != nil {
			onStart()
		}
		st, serr := redisql.StreamExport(ctx, rd, req, w)
		return st.RowsWritten, serr
	}
	req.Schema = storeScope
	rules := s.loadRules(ctx, req.ConnID, req.Schema)
	return executor.StreamExportWithShards(ctx, drv, req, rules, s.lookupFor(req.ConnID, req.Schema), w, onStart, nil)
}

func (s *TableFoldService) ExportStatus(jobID string) (executor.ExportStatus, error) {
	return s.ExportStatusCtx(context.Background(), jobID)
}

func (s *TableFoldService) ExportStatusCtx(ctx context.Context, jobID string) (executor.ExportStatus, error) {
	ctx = s.localeCtx(ctx)
	st, ok := s.exports.Status(jobID)
	if !ok {
		return executor.ExportStatus{}, fmt.Errorf("%s", i18n.T(ctx, "app.export_job_not_found", jobID))
	}
	return st, nil
}

func (s *TableFoldService) CancelExport(jobID string) bool {
	return s.exports.Cancel(jobID)
}

// DriverForExport exposes a live driver handle for HTTP direct streaming download in cmd/server.
func (s *TableFoldService) DriverForExport(ctx context.Context, connID string) (driver.DBDriver, error) {
	return s.getDriver(ctx, connID)
}

// ---------- Capacity Stats (Option A) ----------

func (s *TableFoldService) CollectCapacity(connID, schema string) (*stats.CapacitySnapshot, error) {
	return s.CollectCapacityCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) CollectCapacityCtx(ctx context.Context, connID, schema string) (*stats.CapacitySnapshot, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 3*time.Minute)
	defer cancel()

	drv, storeScope, err := s.getDriverForScope(ctx, connID, schema)
	if err != nil {
		return nil, err
	}
	rules := s.loadRules(ctx, connID, storeScope)
	snap, err := stats.Collect(ctx, drv, storeScope, rules)
	if err != nil {
		return nil, err
	}

	nowUsed := snap.DataBytes + snap.IndexBytes
	if prev24, err := s.store.FindSnapshotBefore(ctx, connID, storeScope, snap.CollectedAt.Add(-24*time.Hour)); err == nil && prev24 != nil {
		d := nowUsed - (prev24.DataBytes + prev24.IndexBytes)
		snap.Delta24hBytes = &d
	}
	if prev7d, err := s.store.FindSnapshotBefore(ctx, connID, storeScope, snap.CollectedAt.Add(-7*24*time.Hour)); err == nil && prev7d != nil {
		d := nowUsed - (prev7d.DataBytes + prev7d.IndexBytes)
		snap.Delta7dBytes = &d
	}

	_ = s.store.SaveCapacitySnapshot(ctx, snap)
	return snap, nil
}

func (s *TableFoldService) LatestCapacity(connID, schema string) (*stats.CapacitySnapshot, error) {
	ctx := context.Background()
	scope := s.canonicalScope(ctx, connID, schema)
	return s.store.LatestCapacitySnapshot(ctx, connID, scope)
}

func (s *TableFoldService) CapacityHistory(connID, schema string, days int) ([]store.CapacityPoint, error) {
	ctx := context.Background()
	scope := s.canonicalScope(ctx, connID, schema)
	return s.store.ListCapacityHistory(ctx, connID, scope, days)
}

// ---------- Session & Lock Monitor ----------

func (s *TableFoldService) CollectMonitor(connID string) (*monitor.Snapshot, error) {
	return s.CollectMonitorCtx(context.Background(), connID)
}

func (s *TableFoldService) CollectMonitorCtx(ctx context.Context, connID string) (*monitor.Snapshot, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return monitor.Collect(ctx, drv)
}

func (s *TableFoldService) KillBackend(connID string, backendID int64, terminateConnection bool) error {
	return s.KillBackendCtx(context.Background(), connID, backendID, terminateConnection)
}

func (s *TableFoldService) KillBackendCtx(ctx context.Context, connID string, backendID int64, terminateConnection bool) error {
	cctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(cctx, connID)
	if err != nil {
		return err
	}
	start := time.Now()
	if terminateConnection {
		err = drv.KillConnection(cctx, backendID)
	} else {
		err = drv.CancelQuery(cctx, backendID)
	}
	resTag := "ok"
	errMsg := ""
	if err != nil {
		resTag = "error"
		errMsg = err.Error()
	}
	action := "kill:cancel"
	if terminateConnection {
		action = "kill:terminate"
	}
	audit.Record(cctx, s.store, audit.Entry{
		ConnID:     connID,
		Env:        string(drv.Profile().Env),
		Action:     action,
		Risk:       string(dba.RiskHigh),
		Statement:  fmt.Sprintf("KILL_BACKEND(%d, terminate=%t)", backendID, terminateConnection),
		Result:     resTag,
		Error:      errMsg,
		DurationMs: time.Since(start).Milliseconds(),
	})
	return err
}

// ---------- Multi-Engine DBA & SQLite Pro Suite (Phase 5) ----------

func (s *TableFoldService) GetCapabilities(connID string) (driver.CapabilityManifest, error) {
	return s.GetCapabilitiesCtx(context.Background(), connID)
}

func (s *TableFoldService) GetCapabilitiesCtx(ctx context.Context, connID string) (driver.CapabilityManifest, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return driver.CapabilityManifest{}, err
	}
	return drv.Capabilities(ctx)
}

func (s *TableFoldService) ListChildren(connID string, path driver.CatalogPath) ([]driver.CatalogNode, error) {
	return s.ListChildrenCtx(context.Background(), connID, path)
}

func (s *TableFoldService) ListChildrenCtx(ctx context.Context, connID string, path driver.CatalogPath) ([]driver.CatalogNode, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	if strings.TrimSpace(path.Catalog) == "" && strings.TrimSpace(path.Namespace) == "" {
		drv, err := s.getDriver(ctx, connID)
		if err != nil {
			return nil, err
		}
		return drv.ListChildren(ctx, path)
	}
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	rawScope := catalogPathScope(*p, path)
	drv, _, err := s.getDriverForScope(ctx, connID, rawScope)
	if err != nil {
		return nil, err
	}
	return drv.ListChildren(ctx, path)
}

func catalogPathScope(p driver.ConnectionProfile, path driver.CatalogPath) string {
	if p.Dialect == driver.DialectPostgres {
		cat := strings.TrimSpace(path.Catalog)
		nsp := strings.TrimSpace(path.Namespace)
		if cat != "" && strings.Contains(cat, "/") {
			return cat
		}
		if cat != "" && nsp != "" {
			return cat + "/" + driver.PostgresNamespace(nsp)
		}
		if cat != "" {
			return cat + "/public"
		}
		if nsp != "" {
			_, _, canonical := driver.ResolvePostgresScope(nsp, p)
			return canonical
		}
		return ""
	}
	return normalizeObjectSchema(p.Dialect, path)
}

func normalizeObjectSchema(dialect driver.Dialect, path driver.CatalogPath) string {
	schema := path.Namespace
	if schema == "" {
		schema = path.Catalog
	}
	if dialect == driver.DialectSQLite && schema == "" {
		return "main"
	}
	if dialect == driver.DialectPostgres {
		return driver.PostgresNamespace(schema)
	}
	return schema
}

func (s *TableFoldService) GetCachedObjectDetail(connID string, path driver.CatalogPath) (*dba.ObjectDetail, error) {
	return s.GetCachedObjectDetailCtx(context.Background(), connID, path)
}

func (s *TableFoldService) GetCachedObjectDetailCtx(ctx context.Context, connID string, path driver.CatalogPath) (*dba.ObjectDetail, error) {
	if strings.TrimSpace(path.Name) == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 5*time.Second)
	defer cancel()
	wantLoc := string(i18n.FromContext(ctx))

	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, nil
	}
	schema := catalogPathScope(*p, path)

	if entry, cerr := s.store.GetObjectInspectorCache(ctx, connID, schema, path.Name); cerr == nil && entry != nil {
		var det dba.ObjectDetail
		if json.Unmarshal([]byte(entry.DetailJSON), &det) == nil && det.Locale == wantLoc {
			det.FromCache = true
			det.PartialCache = false
			if det.SchemaFingerprint == "" {
				det.SchemaFingerprint = entry.Fingerprint
			}
			if det.InspectedAt == "" {
				det.InspectedAt = entry.UpdatedAt
			}
			return &det, nil
		}
	}

	if td, updatedAt, terr := s.store.FindSchemaTemplateByTable(ctx, connID, schema, path.Name); terr == nil && td != nil {
		return &dba.ObjectDetail{
			TableDetail:  *td,
			Engine:       p.Dialect,
			FromCache:    true,
			PartialCache: true,
			InspectedAt:  updatedAt,
		}, nil
	}
	return nil, nil
}

func (s *TableFoldService) CheckObjectStaleness(connID string, path driver.CatalogPath, cachedFingerprint string) (*dba.ObjectStalenessResult, error) {
	return s.CheckObjectStalenessCtx(context.Background(), connID, path, cachedFingerprint)
}

func (s *TableFoldService) CheckObjectStalenessCtx(ctx context.Context, connID string, path driver.CatalogPath, cachedFingerprint string) (*dba.ObjectStalenessResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	drv, _, err := s.getDriverForScope(ctx, connID, catalogPathScope(*p, path))
	if err != nil {
		return nil, err
	}
	return dba.CheckObjectStaleness(ctx, drv, path, cachedFingerprint)
}

func (s *TableFoldService) InspectObject(connID string, path driver.CatalogPath) (*dba.ObjectDetail, error) {
	return s.InspectObjectCtx(context.Background(), connID, path)
}

func (s *TableFoldService) InspectObjectCtx(ctx context.Context, connID string, path driver.CatalogPath) (*dba.ObjectDetail, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	rawScope := catalogPathScope(*p, path)
	drv, storeScope, err := s.getDriverForScope(ctx, connID, rawScope)
	if err != nil {
		return nil, err
	}
	det, err := dba.InspectObject(ctx, drv, path)
	if err != nil {
		return nil, err
	}
	det.FromCache = false
	det.PartialCache = false
	det.Locale = string(i18n.FromContext(ctx))
	if raw, merr := json.Marshal(det); merr == nil {
		cacheSchema := storeScope
		if cacheSchema == "" {
			cacheSchema = det.Schema
		}
		objName := path.Name
		if objName == "" {
			objName = det.Table
		}
		_ = s.store.SaveObjectInspectorCache(ctx, connID, cacheSchema, objName, det.SchemaFingerprint, string(raw))
	}
	return det, nil
}

func (s *TableFoldService) ScriptObject(connID string, path driver.CatalogPath) (string, error) {
	return s.ScriptObjectCtx(context.Background(), connID, path)
}

func (s *TableFoldService) ScriptObjectCtx(ctx context.Context, connID string, path driver.CatalogPath) (string, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	drv, _, err := s.getDriverForScope(ctx, connID, catalogPathScope(*p, path))
	if err != nil {
		return "", err
	}
	return dba.ScriptObject(ctx, drv, path)
}

func (s *TableFoldService) InspectCatalogContainer(connID string, path driver.CatalogPath) (*dba.CatalogContainerDetail, error) {
	return s.InspectCatalogContainerCtx(context.Background(), connID, path)
}

func (s *TableFoldService) InspectCatalogContainerCtx(ctx context.Context, connID string, path driver.CatalogPath) (*dba.CatalogContainerDetail, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	rawScope := catalogPathScope(*p, path)
	drv, _, err := s.getDriverForScope(ctx, connID, rawScope)
	if err != nil {
		return nil, err
	}
	return dba.InspectCatalogContainer(ctx, drv, path)
}

func (s *TableFoldService) PlanCreateCatalogContainer(req dba.CreateCatalogContainerRequest) (*dba.ChangePlan, error) {
	return s.PlanCreateCatalogContainerCtx(context.Background(), req)
}

func (s *TableFoldService) PlanCreateCatalogContainerCtx(ctx context.Context, req dba.CreateCatalogContainerRequest) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	p, err := s.store.GetConnection(ctx, req.ConnID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", req.ConnID))
	}
	var drv driver.DBDriver
	if p.Dialect == driver.DialectPostgres && strings.EqualFold(strings.TrimSpace(req.Kind), "schema") && strings.TrimSpace(req.Catalog) != "" {
		drv, _, err = s.getDriverForScope(ctx, req.ConnID, strings.TrimSpace(req.Catalog)+"/public")
	} else {
		drv, err = s.getDriver(ctx, req.ConnID)
	}
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanCreateCatalogContainer(ctx, drv, req)
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) ListSettings(connID, filter string) ([]dba.Setting, error) {
	return s.ListSettingsCtx(context.Background(), connID, filter)
}

func (s *TableFoldService) ListSettingsCtx(ctx context.Context, connID, filter string) ([]dba.Setting, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.ListSettings(ctx, drv, filter)
}

func (s *TableFoldService) GetServerOverview(connID string) (*dba.ServerOverviewReport, error) {
	return s.GetServerOverviewCtx(context.Background(), connID)
}

func (s *TableFoldService) GetServerOverviewCtx(ctx context.Context, connID string) (*dba.ServerOverviewReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.CollectServerOverview(ctx, drv)
}

func (s *TableFoldService) GetServerDatabases(connID string) (*dba.ServerDatabasesReport, error) {
	return s.GetServerDatabasesCtx(context.Background(), connID)
}

func (s *TableFoldService) GetServerDatabasesCtx(ctx context.Context, connID string) (*dba.ServerDatabasesReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.CollectServerDatabases(ctx, drv)
}

func (s *TableFoldService) StartHealthCheck(req dba.HealthCheckRequest) (jobs.Job, error) {
	return s.StartHealthCheckCtx(context.Background(), req)
}

func (s *TableFoldService) StartHealthCheckCtx(ctx context.Context, req dba.HealthCheckRequest) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return jobs.Job{}, err
	}
	schema := storeScope
	if schema == "" {
		schema = "main"
		if drv.Dialect() == driver.DialectPostgres {
			schema = "public"
		}
	}
	job := s.jobs.StartCtx(ctx, req.ConnID, "health_check", i18n.T(ctx, "app.job_health_check", schema), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.RunHealthCheck(jctx, drv, schema, req.Checks, rep)
	})
	return job, nil
}

func (s *TableFoldService) SQLiteFileStatus(connID, schema string) (*dba.SQLiteFileReport, error) {
	return s.SQLiteFileStatusCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) SQLiteFileStatusCtx(ctx context.Context, connID, schema string) (*dba.SQLiteFileReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.SQLiteFileStatus(ctx, drv, schema)
}

func (s *TableFoldService) SQLiteCheckpoint(connID, schema, mode string) (*dba.SQLiteCheckpointResult, error) {
	return s.SQLiteCheckpointCtx(context.Background(), connID, schema, mode)
}

func (s *TableFoldService) SQLiteCheckpointCtx(ctx context.Context, connID, schema, mode string) (*dba.SQLiteCheckpointResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 30*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.SQLiteCheckpoint(ctx, s.store, drv, schema, mode, s.mode)
}

func (s *TableFoldService) SQLiteVacuumInto(connID, schema, destPath string) (jobs.Job, error) {
	return s.SQLiteVacuumIntoCtx(context.Background(), connID, schema, destPath)
}

func (s *TableFoldService) SQLiteVacuumIntoCtx(ctx context.Context, connID, schema, destPath string) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return jobs.Job{}, err
	}
	if _, err := driver.ValidateSQLitePathWithLocale(destPath, s.allowedSQLiteRoot, i18n.FromContext(ctx)); err != nil {
		return jobs.Job{}, err
	}
	job := s.jobs.StartCtx(ctx, connID, "vacuum_into", i18n.T(ctx, "app.job_sqlite_vacuum"), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.SQLiteVacuumInto(jctx, s.store, drv, schema, destPath, s.allowedSQLiteRoot, s.mode, rep)
	})
	return job, nil
}

func (s *TableFoldService) StartDbstat(connID, schema string) (jobs.Job, error) {
	return s.StartDbstatCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) StartDbstatCtx(ctx context.Context, connID, schema string) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return jobs.Job{}, err
	}
	if schema == "" {
		schema = "main"
	}
	job := s.jobs.StartCtx(ctx, connID, "dbstat", i18n.T(ctx, "app.job_sqlite_dbstat", schema), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.RunSQLiteDbstat(jctx, drv, schema, rep)
	})
	return job, nil
}

func (s *TableFoldService) SQLiteSetPragma(connID, schema, name, value string) (*dba.ChangePlan, error) {
	return s.SQLiteSetPragmaCtx(context.Background(), connID, schema, name, value)
}

func (s *TableFoldService) SQLiteSetPragmaCtx(ctx context.Context, connID, schema, name, value string) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanSQLitePragmaWithLocale(drv, schema, name, value, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) StartAffinityScan(connID, schema, table, mode string) (jobs.Job, error) {
	return s.StartAffinityScanCtx(context.Background(), connID, schema, table, mode)
}

func (s *TableFoldService) StartAffinityScanCtx(ctx context.Context, connID, schema, table, mode string) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return jobs.Job{}, err
	}
	job := s.jobs.StartCtx(ctx, connID, "affinity_scan", i18n.T(ctx, "app.job_affinity_scan", table), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.RunAffinityScan(jctx, drv, schema, table, mode, rep)
	})
	return job, nil
}

func (s *TableFoldService) PlanSQLiteRebuild(connID string, req dba.RebuildRequest) (*dba.ChangePlan, error) {
	return s.PlanSQLiteRebuildCtx(context.Background(), connID, req)
}

func (s *TableFoldService) PlanSQLiteRebuildCtx(ctx context.Context, connID string, req dba.RebuildRequest) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanSQLiteRebuild(ctx, drv, req)
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) ApplyPlan(planID, confirmText string) (jobs.Job, error) {
	return s.ApplyPlanCtx(context.Background(), planID, confirmText)
}

func (s *TableFoldService) ApplyPlanCtx(ctx context.Context, planID, confirmText string) (jobs.Job, error) {
	ctx = s.localeCtx(ctx)
	plan, ok := s.plans.Get(planID)
	if !ok {
		return jobs.Job{}, fmt.Errorf("%s", i18n.T(ctx, "app.plan_not_found", planID))
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	drv, _, err := s.getDriverForScope(cctx, plan.ConnID, plan.Schema)
	if err != nil {
		return jobs.Job{}, err
	}
	clientAddr := audit.ClientAddrFromContext(ctx, s.mode)
	profile := drv.Profile()
	if profile.ReadOnly && plan.Risk != dba.RiskRead {
		audit.Record(ctx, s.store, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "applyPlan:" + plan.Kind,
			Risk:       string(plan.Risk),
			Statement:  plan.CombinedScript,
			Result:     "rejected",
			Error:      i18n.T(ctx, "app.apply_plan_ro_audit"),
		})
		return jobs.Job{}, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "app.apply_plan_ro_err"))
	}
	if err := dba.ValidateConfirmationWithLocale(plan, profile, confirmText, i18n.FromContext(ctx)); err != nil {
		audit.Record(ctx, s.store, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "applyPlan:" + plan.Kind,
			Risk:       string(plan.Risk),
			Statement:  plan.CombinedScript,
			Result:     "rejected",
			Error:      err.Error(),
		})
		return jobs.Job{}, err
	}
	job := s.jobs.StartCtx(ctx, plan.ConnID, "apply_plan", plan.Title, func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.ApplyPlan(jctx, s.store, drv, plan, confirmText, clientAddr, rep)
	})
	return job, nil
}

func (s *TableFoldService) ListJobs() []jobs.Job {
	return s.jobs.List()
}

func (s *TableFoldService) JobStatus(jobID string) (jobs.Job, error) {
	return s.JobStatusCtx(context.Background(), jobID)
}

func (s *TableFoldService) JobStatusCtx(ctx context.Context, jobID string) (jobs.Job, error) {
	ctx = s.localeCtx(ctx)
	j, ok := s.jobs.Get(jobID)
	if !ok {
		return jobs.Job{}, fmt.Errorf("%s", i18n.T(ctx, "app.job_not_found", jobID))
	}
	return j, nil
}

func (s *TableFoldService) CancelJob(jobID string) bool {
	return s.jobs.Cancel(jobID)
}

func (s *TableFoldService) ListAudit(filter store.AuditFilter) ([]store.AuditRecord, error) {
	return s.store.ListAuditLogs(context.Background(), filter)
}

func (s *TableFoldService) ExportAudit(filter store.AuditFilter, format string) (string, error) {
	return s.ExportAuditCtx(context.Background(), filter, format)
}

func (s *TableFoldService) ExportAuditCtx(ctx context.Context, filter store.AuditFilter, format string) (string, error) {
	ctx = s.localeCtx(ctx)
	if filter.Limit <= 0 {
		filter.Limit = 2000
	}
	list, err := s.store.ListAuditLogs(ctx, filter)
	if err != nil {
		return "", err
	}
	return audit.ExportRecordsWithLocale(list, format, i18n.FromContext(ctx))
}

func (s *TableFoldService) GetAuditReadOnly() bool {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	return s.auditReadOnly
}

func (s *TableFoldService) SetAuditReadOnly(enabled bool) bool {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	s.auditReadOnly = enabled
	return s.auditReadOnly
}

// ---------- MySQL & PostgreSQL Deep DBA War-Room (Phase 6) ----------

func (s *TableFoldService) LockGraph(connID string) (*monitor.LockGraph, error) {
	return s.LockGraphScoped(connID, "")
}

func (s *TableFoldService) LockGraphScoped(connID, schema string) (*monitor.LockGraph, error) {
	return s.LockGraphScopedCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) LockGraphScopedCtx(ctx context.Context, connID, schema string) (*monitor.LockGraph, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	var (
		drv driver.DBDriver
		err error
	)
	if strings.TrimSpace(schema) != "" {
		drv, _, err = s.getDriverForScope(ctx, connID, schema)
	} else {
		drv, err = s.getDriver(ctx, connID)
	}
	if err != nil {
		return nil, err
	}
	return monitor.CollectLockGraph(ctx, drv)
}

func (s *TableFoldService) TopStatements(req monitor.TopSQLRequest) (*monitor.TopSQLSnapshot, error) {
	return s.TopStatementsCtx(context.Background(), req)
}

func (s *TableFoldService) TopStatementsCtx(ctx context.Context, req monitor.TopSQLRequest) (*monitor.TopSQLSnapshot, error) {
	timeout := 25 * time.Second
	if req.WindowSec > 0 {
		timeout = time.Duration(req.WindowSec+20) * time.Second
	}
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), timeout)
	defer cancel()
	drv, err := s.getDriver(ctx, req.ConnID)
	if err != nil {
		return nil, err
	}
	rulesBySchema, fallback := s.loadConnectionRulesBySchema(ctx, req.ConnID)
	useFallbackForUnlisted := drv.Dialect() == driver.DialectPostgres
	return s.topSQL.CollectTopStatementsBySchema(ctx, drv, rulesBySchema, fallback, useFallbackForUnlisted, req)
}

func (s *TableFoldService) LatestDeadlock(connID string) (*dba.DeadlockReport, error) {
	return s.LatestDeadlockCtx(context.Background(), connID)
}

func (s *TableFoldService) LatestDeadlockCtx(ctx context.Context, connID string) (*dba.DeadlockReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.CollectMySQLDeadlock(ctx, drv)
}

func (s *TableFoldService) StorageReport(connID, schema string) (*dba.StorageReport, error) {
	return s.StorageReportCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) StorageReportCtx(ctx context.Context, connID, schema string) (*dba.StorageReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 30*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, connID, schema)
	if err != nil {
		return nil, err
	}
	return dba.CollectStorageReport(ctx, drv, storeScope)
}

func (s *TableFoldService) VacuumProgress(connID string) ([]dba.PGProgressRow, error) {
	return s.VacuumProgressScoped(connID, "")
}

func (s *TableFoldService) VacuumProgressScoped(connID, schema string) ([]dba.PGProgressRow, error) {
	return s.VacuumProgressScopedCtx(context.Background(), connID, schema)
}

func (s *TableFoldService) VacuumProgressScopedCtx(ctx context.Context, connID, schema string) ([]dba.PGProgressRow, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	var (
		drv driver.DBDriver
		err error
	)
	if strings.TrimSpace(schema) != "" {
		drv, _, err = s.getDriverForScope(ctx, connID, schema)
	} else {
		drv, err = s.getDriver(ctx, connID)
	}
	if err != nil {
		return nil, err
	}
	return dba.CollectPGVacuumProgress(ctx, drv)
}

func (s *TableFoldService) PrecheckOnlineDDL(connID, schema, sqlText string) (*dba.OnlineDDLPrecheck, error) {
	return s.PrecheckOnlineDDLCtx(context.Background(), connID, schema, sqlText)
}

func (s *TableFoldService) PrecheckOnlineDDLCtx(ctx context.Context, connID, schema, sqlText string) (*dba.OnlineDDLPrecheck, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.PrecheckMySQLOnlineDDL(ctx, drv, schema, sqlText)
}

func (s *TableFoldService) PlanMySQLPartition(connID string, req dba.MySQLPartitionPlanRequest) (*dba.ChangePlan, error) {
	return s.PlanMySQLPartitionCtx(context.Background(), connID, req)
}

func (s *TableFoldService) PlanMySQLPartitionCtx(ctx context.Context, connID string, req dba.MySQLPartitionPlanRequest) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanMySQLPartitionChange(ctx, drv, req)
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) CompareSettings(connA, connB string, onlyDiff bool, ignoreList []string) (*dba.SettingsDiffReport, error) {
	return s.CompareSettingsCtx(context.Background(), connA, connB, onlyDiff, ignoreList)
}

func (s *TableFoldService) CompareSettingsCtx(ctx context.Context, connA, connB string, onlyDiff bool, ignoreList []string) (*dba.SettingsDiffReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drvA, err := s.getDriver(ctx, connA)
	if err != nil {
		return nil, err
	}
	drvB, err := s.getDriver(ctx, connB)
	if err != nil {
		return nil, err
	}
	return dba.CompareSettings(ctx, drvA, drvB, onlyDiff, ignoreList)
}

func (s *TableFoldService) ReplicationReport(connID string) (*dba.ReplicationReport, error) {
	return s.ReplicationReportCtx(context.Background(), connID)
}

func (s *TableFoldService) ReplicationReportCtx(ctx context.Context, connID string) (*dba.ReplicationReport, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.CollectReplicationReport(ctx, drv)
}

func (s *TableFoldService) PlanDropReplicationSlot(connID, slotName string) (*dba.ChangePlan, error) {
	return s.PlanDropReplicationSlotCtx(context.Background(), connID, slotName)
}

func (s *TableFoldService) PlanDropReplicationSlotCtx(ctx context.Context, connID, slotName string) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanDropPGReplicationSlotWithLocale(drv, slotName, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) PrivilegeMatrix(connID string) (*dba.PrivilegeMatrix, error) {
	return s.PrivilegeMatrixCtx(context.Background(), connID)
}

func (s *TableFoldService) PrivilegeMatrixCtx(ctx context.Context, connID string) (*dba.PrivilegeMatrix, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	return dba.CollectPrivilegeMatrix(ctx, drv)
}

// ---------- Object Inspector v2, 60k Shard Audit, Schema Diff & CellInspector v2 (Phase 7) ----------

func (s *TableFoldService) LoadCellFull(req dba.LoadCellRequest) (driver.CellEnvelope, error) {
	return s.LoadCellFullCtx(context.Background(), req)
}

func (s *TableFoldService) LoadCellFullCtx(ctx context.Context, req dba.LoadCellRequest) (driver.CellEnvelope, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return driver.CellEnvelope{}, err
	}
	if drv.Dialect() != driver.DialectMongoDB {
		req.Schema = storeScope
	}
	return dba.LoadCellFull(ctx, drv, req)
}

func (s *TableFoldService) StartShardAudit(req dba.ShardAuditRequest) (jobs.Job, error) {
	return s.StartShardAuditCtx(context.Background(), req)
}

func (s *TableFoldService) StartShardAuditCtx(ctx context.Context, req dba.ShardAuditRequest) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return jobs.Job{}, err
	}
	schema := storeScope
	if schema == "" {
		if drv.Dialect() == driver.DialectSQLite {
			schema = "main"
		} else if drv.Dialect() == driver.DialectPostgres {
			schema = "public"
		} else {
			schema = drv.Profile().Database
		}
	}
	req.Schema = schema
	shards, err := s.store.ListTablesInGroup(ctx, req.ConnID, schema, req.GroupKey)
	if err != nil {
		return jobs.Job{}, err
	}
	if len(shards) == 0 && req.RepresentativeTable != "" {
		shards = []string{req.RepresentativeTable}
	}
	if len(shards) == 0 {
		return jobs.Job{}, fmt.Errorf("%s", i18n.T(ctx, "app.shard_audit_no_cached_tables", req.GroupKey, schema))
	}

	var prevAnom *int
	if prev, perr := s.store.LatestShardAuditRun(ctx, req.ConnID, schema, req.GroupKey); perr == nil && prev != nil {
		v := prev.AnomalousShards
		prevAnom = &v
	}

	job := s.jobs.StartCtx(ctx, req.ConnID, "shard_audit", i18n.T(ctx, "app.job_shard_audit", req.GroupKey, len(shards)), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		report, rerr := dba.RunShardAudit(jctx, drv, req, shards, prevAnom, rep)
		if rerr != nil {
			return nil, rerr
		}
		_ = s.store.SaveShardAuditRun(context.Background(), store.ShardAuditRunRecord{
			ID:               report.AuditID,
			ConnID:           req.ConnID,
			Schema:           report.Schema,
			GroupKey:         req.GroupKey,
			BaselineMode:     report.BaselineMode,
			TotalShards:      report.TotalShards,
			ConsistentShards: report.ConsistentShards,
			AnomalousShards:  report.AnomalousShards,
			DurationMs:       report.DurationMs,
			PayloadJSON:      report.ToJSON(),
		})
		s.reportMu.Lock()
		s.shardAudits[report.AuditID] = report
		if jid := rep.JobID(); jid != "" {
			s.shardAudits[jid] = report
		}
		s.reportMu.Unlock()
		return report, nil
	})
	return job, nil
}

func (s *TableFoldService) ShardAuditResult(id string) (*dba.ShardAuditReport, error) {
	return s.ShardAuditResultCtx(context.Background(), id)
}

func (s *TableFoldService) ShardAuditResultCtx(ctx context.Context, id string) (*dba.ShardAuditReport, error) {
	ctx = s.localeCtx(ctx)
	s.reportMu.Lock()
	rep := s.shardAudits[id]
	s.reportMu.Unlock()
	if rep != nil {
		return rep, nil
	}
	if rec, err := s.store.GetShardAuditRun(ctx, id); err == nil && rec != nil {
		var parsed dba.ShardAuditReport
		if json.Unmarshal([]byte(rec.PayloadJSON), &parsed) == nil {
			return &parsed, nil
		}
	}
	return nil, fmt.Errorf("%s", i18n.T(ctx, "app.shard_audit_report_not_found", id))
}

func (s *TableFoldService) SwitchShardAuditBaseline(id, baseline string) (*dba.ShardAuditReport, error) {
	return s.SwitchShardAuditBaselineCtx(context.Background(), id, baseline)
}

func (s *TableFoldService) SwitchShardAuditBaselineCtx(ctx context.Context, id, baseline string) (*dba.ShardAuditReport, error) {
	ctx = s.localeCtx(ctx)
	rep, err := s.ShardAuditResultCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := rep.SwitchBaselineWithLocale(baseline, rep.BaselineTable, i18n.FromContext(ctx)); err != nil {
		return nil, err
	}
	return rep, nil
}

func (s *TableFoldService) ShardAuditFixPlan(id string, tables []string) (*dba.ChangePlan, error) {
	return s.ShardAuditFixPlanCtx(context.Background(), id, tables)
}

func (s *TableFoldService) ShardAuditFixPlanCtx(ctx context.Context, id string, tables []string) (*dba.ChangePlan, error) {
	ctx = s.localeCtx(ctx)
	rep, err := s.ShardAuditResultCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(cctx, rep.ConnID, rep.Schema)
	if err != nil {
		return nil, err
	}
	plan, err := dba.BuildShardAuditFixPlan(cctx, drv, rep, tables)
	if err != nil {
		return nil, err
	}
	if storeScope != "" {
		plan.Schema = storeScope
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) StartSchemaDiff(req dba.SchemaDiffRequest) (jobs.Job, error) {
	return s.StartSchemaDiffCtx(context.Background(), req)
}

func (s *TableFoldService) StartSchemaDiffCtx(ctx context.Context, req dba.SchemaDiffRequest) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	srcDrv, srcScope, err := s.getDriverForScope(ctx, req.SourceConnID, req.SourceSchema)
	if err != nil {
		return jobs.Job{}, err
	}
	dstDrv, dstScope, err := s.getDriverForScope(ctx, req.TargetConnID, req.TargetSchema)
	if err != nil {
		return jobs.Job{}, err
	}
	req.SourceSchema = srcScope
	req.TargetSchema = dstScope
	srcRules := s.loadRules(ctx, req.SourceConnID, srcScope)
	dstRules := s.loadRules(ctx, req.TargetConnID, dstScope)

	title := i18n.T(ctx, "app.job_schema_diff", srcDrv.Profile().Name, dstDrv.Profile().Name)
	job := s.jobs.StartCtx(ctx, req.TargetConnID, "schema_diff", title, func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		report, rerr := dba.RunSchemaDiff(jctx, srcDrv, dstDrv, srcRules, dstRules, req, rep)
		if rerr != nil {
			return nil, rerr
		}
		s.reportMu.Lock()
		s.schemaDiffs[report.DiffID] = report
		if jid := rep.JobID(); jid != "" {
			s.schemaDiffs[jid] = report
		}
		s.reportMu.Unlock()
		return report, nil
	})
	return job, nil
}

func (s *TableFoldService) SchemaDiffResult(id string) (*dba.SchemaDiffReport, error) {
	return s.SchemaDiffResultCtx(context.Background(), id)
}

func (s *TableFoldService) SchemaDiffResultCtx(ctx context.Context, id string) (*dba.SchemaDiffReport, error) {
	ctx = s.localeCtx(ctx)
	s.reportMu.Lock()
	rep := s.schemaDiffs[id]
	s.reportMu.Unlock()
	if rep == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.schema_diff_report_not_found", id))
	}
	return rep, nil
}

func (s *TableFoldService) SchemaDiffPlan(id string, itemIDs []string, direction string) (*dba.ChangePlan, error) {
	return s.SchemaDiffPlanCtx(context.Background(), id, itemIDs, direction)
}

func (s *TableFoldService) SchemaDiffPlanCtx(ctx context.Context, id string, itemIDs []string, direction string) (*dba.ChangePlan, error) {
	ctx = s.localeCtx(ctx)
	rep, err := s.SchemaDiffResultCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	targetScope := rep.TargetScope
	if strings.TrimSpace(targetScope) == "" {
		targetScope = rep.TargetSchema
	}
	dstDrv, _, err := s.getDriverForScope(cctx, rep.TargetConnID, targetScope)
	if err != nil {
		return nil, err
	}
	plan, err := dba.BuildSchemaDiffPlanWithLocale(dstDrv, rep, itemIDs, direction, i18n.FromContext(cctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

// SubscribeJobEvents exposes job lifecycle events for headless HTTP SSE streaming.
func (s *TableFoldService) SubscribeJobEvents() (<-chan jobs.JobEvent, func()) {
	return s.jobs.Subscribe()
}

// ---------- MongoDB Pro (Phase 8) ----------

func (s *TableFoldService) MongoRun(req mongoql.RunRequest) (executor.ExecOutcome, error) {
	return s.MongoRunCtx(context.Background(), req)
}

func (s *TableFoldService) MongoRunCtx(ctx context.Context, req mongoql.RunRequest) (executor.ExecOutcome, error) {
	ctx = s.localeCtx(ctx)
	drv, err := s.getDriver(ctx, req.ConnID)
	if err != nil {
		return executor.ExecOutcome{}, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return executor.ExecOutcome{}, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_mongo", drv.Profile().Name))
	}
	clientAddr := audit.ClientAddrFromContext(ctx, s.mode)
	req.AuditReadOnly = req.AuditReadOnly || s.GetAuditReadOnly()
	outcome := mongoql.RunScript(ctx, md, s.exec.Registry(), s.store, clientAddr, req)
	hasErr := false
	for _, m := range outcome.Messages {
		if m.Level == "error" {
			hasErr = true
			break
		}
	}
	_ = s.store.AddQueryHistory(ctx, store.QueryHistoryRecord{
		ID:         fmt.Sprintf("h-%d", time.Now().UnixNano()),
		DocID:      req.TabID,
		ConnID:     req.ConnID,
		DB:         req.DB,
		SQL:        audit.RedactSecrets(strings.TrimSpace(req.Script)),
		OK:         !hasErr && !outcome.Cancelled,
		DurationMs: outcome.DurationMs,
		Rows:       int64(outcome.RowsTotal),
		At:         time.Now().UnixMilli(),
	})
	return outcome, nil
}

func (s *TableFoldService) MongoLoadMore(cur executor.KeysetCursor) (mongoql.LoadMoreResult, error) {
	return s.MongoLoadMoreCtx(context.Background(), cur)
}

func (s *TableFoldService) MongoLoadMoreCtx(ctx context.Context, cur executor.KeysetCursor) (mongoql.LoadMoreResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 60*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, cur.ConnID)
	if err != nil {
		return mongoql.LoadMoreResult{}, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return mongoql.LoadMoreResult{}, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	return mongoql.LoadMore(ctx, md, cur)
}

func (s *TableFoldService) MongoPipelinePreview(req mongoql.PipelinePreviewRequest) (mongoql.PipelinePreviewResult, error) {
	return s.MongoPipelinePreviewCtx(context.Background(), req)
}

func (s *TableFoldService) MongoPipelinePreviewCtx(ctx context.Context, req mongoql.PipelinePreviewRequest) (mongoql.PipelinePreviewResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, req.ConnID)
	if err != nil {
		return mongoql.PipelinePreviewResult{}, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return mongoql.PipelinePreviewResult{}, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	return mongoql.PreviewPipeline(ctx, md, req)
}

func (s *TableFoldService) MongoParsePipeline(db, code string) (mongoql.PipelineParseResult, error) {
	return s.MongoParsePipelineCtx(context.Background(), db, code)
}

func (s *TableFoldService) MongoParsePipelineCtx(ctx context.Context, db, code string) (mongoql.PipelineParseResult, error) {
	return mongoql.ParsePipelineWithLocale(db, code, i18n.FromContext(s.localeCtx(ctx)))
}

func (s *TableFoldService) MongoFormatPipeline(collection string, stages []mongoql.PipelineStage) string {
	return mongoql.FormatPipeline(collection, stages)
}

func (s *TableFoldService) StartSchemaProfile(connID, db, collection string, size int) (jobs.Job, error) {
	return s.StartSchemaProfileCtx(context.Background(), connID, db, collection, size)
}

func (s *TableFoldService) StartSchemaProfileCtx(ctx context.Context, connID, db, collection string, size int) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return jobs.Job{}, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return jobs.Job{}, fmt.Errorf("%s", i18n.T(ctx, "app.schema_profile_mongo_only"))
	}
	job := s.jobs.StartCtx(ctx, connID, "mongo_schema_profile", i18n.T(ctx, "app.job_schema_profile", collection), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		report, rerr := dba.RunMongoSchemaProfile(jctx, md, db, collection, size, rep)
		if rerr != nil {
			return nil, rerr
		}
		s.reportMu.Lock()
		s.schemaProfiles[report.ProfileID] = report
		if jid := rep.JobID(); jid != "" {
			s.schemaProfiles[jid] = report
		}
		s.reportMu.Unlock()
		return report, nil
	})
	return job, nil
}

func (s *TableFoldService) SchemaProfileResult(id string) (*dba.SchemaProfileReport, error) {
	return s.SchemaProfileResultCtx(context.Background(), id)
}

func (s *TableFoldService) SchemaProfileResultCtx(ctx context.Context, id string) (*dba.SchemaProfileReport, error) {
	ctx = s.localeCtx(ctx)
	s.reportMu.Lock()
	rep := s.schemaProfiles[id]
	s.reportMu.Unlock()
	if rep == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.schema_profile_not_found", id))
	}
	return rep, nil
}

func (s *TableFoldService) MongoExplain(connID, db, script, mode string) (*executor.PlanResult, error) {
	return s.MongoExplainCtx(context.Background(), connID, db, script, mode)
}

func (s *TableFoldService) MongoExplainCtx(ctx context.Context, connID, db, script, mode string) (*executor.PlanResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 30*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	return dba.ExplainMongoScript(ctx, md, db, script, mode)
}

func (s *TableFoldService) MongoGenerateSet(req mongoql.GenerateSetRequest) (mongoql.GenerateSetResult, error) {
	return s.MongoGenerateSetCtx(context.Background(), req)
}

func (s *TableFoldService) MongoGenerateSetCtx(ctx context.Context, req mongoql.GenerateSetRequest) (mongoql.GenerateSetResult, error) {
	req.Locale = i18n.FromContext(s.localeCtx(ctx))
	return mongoql.GenerateSet(req)
}

func (s *TableFoldService) MongoGenerateMutation(req mongoql.GenerateMongoMutationRequest) (mongoql.GenerateSetResult, error) {
	return s.MongoGenerateMutationCtx(context.Background(), req)
}

func (s *TableFoldService) MongoGenerateMutationCtx(ctx context.Context, req mongoql.GenerateMongoMutationRequest) (mongoql.GenerateSetResult, error) {
	req.Locale = i18n.FromContext(s.localeCtx(ctx))
	return mongoql.GenerateMongoMutation(req)
}

func (s *TableFoldService) MongoGenerateCode(db, script, lang string, opts mongoql.CodegenOptions) (*mongoql.CodegenResult, error) {
	return s.MongoGenerateCodeCtx(context.Background(), db, script, lang, opts)
}

func (s *TableFoldService) MongoGenerateCodeCtx(ctx context.Context, db, script, lang string, opts mongoql.CodegenOptions) (*mongoql.CodegenResult, error) {
	loc := i18n.FromContext(s.localeCtx(ctx))
	return mongoql.GenerateDriverCode(db, script, lang, opts, loc)
}

// ---------- Redis / Valkey (Phase 10a) ----------

func (s *TableFoldService) RedisRun(req redisql.RunRequest) (executor.ExecOutcome, error) {
	return s.RedisRunCtx(context.Background(), req)
}

func (s *TableFoldService) RedisRunCtx(ctx context.Context, req redisql.RunRequest) (executor.ExecOutcome, error) {
	ctx = s.localeCtx(ctx)
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.DB)
	if err != nil {
		return executor.ExecOutcome{}, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return executor.ExecOutcome{}, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_redis", drv.Profile().Name))
	}
	clientAddr := audit.ClientAddrFromContext(ctx, s.mode)
	req.AuditReadOnly = req.AuditReadOnly || s.GetAuditReadOnly()
	req.DB = storeScope
	outcome := redisql.RunScript(ctx, rd, s.exec.Registry(), s.store, clientAddr, req)
	hasErr := false
	for _, m := range outcome.Messages {
		if m.Level == "error" {
			hasErr = true
			break
		}
	}
	_ = s.store.AddQueryHistory(ctx, store.QueryHistoryRecord{
		ID:         fmt.Sprintf("h-%d", time.Now().UnixNano()),
		DocID:      req.TabID,
		ConnID:     req.ConnID,
		DB:         storeScope,
		SQL:        audit.RedactSecrets(strings.TrimSpace(req.Script)),
		OK:         !hasErr && !outcome.Cancelled,
		DurationMs: outcome.DurationMs,
		Rows:       int64(outcome.RowsTotal),
		At:         time.Now().UnixMilli(),
	})
	return outcome, nil
}

func (s *TableFoldService) RedisViewKey(req redisql.ViewKeyRequest) (redisql.ViewKeyResult, error) {
	return s.RedisViewKeyCtx(context.Background(), req)
}

func (s *TableFoldService) RedisViewKeyCtx(ctx context.Context, req redisql.ViewKeyRequest) (redisql.ViewKeyResult, error) {
	ctx = s.localeCtx(ctx)
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.DB)
	if err != nil {
		return redisql.ViewKeyResult{}, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return redisql.ViewKeyResult{}, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_redis", drv.Profile().Name))
	}
	clientAddr := audit.ClientAddrFromContext(ctx, s.mode)
	req.AuditReadOnly = req.AuditReadOnly || s.GetAuditReadOnly()
	req.DB = storeScope
	res := redisql.ViewKey(ctx, rd, s.exec.Registry(), s.store, clientAddr, req)
	hasErr := false
	for _, m := range res.Outcome.Messages {
		if m.Level == "error" {
			hasErr = true
			break
		}
	}
	_ = s.store.AddQueryHistory(ctx, store.QueryHistoryRecord{
		ID:         fmt.Sprintf("h-%d", time.Now().UnixNano()),
		DocID:      req.TabID,
		ConnID:     req.ConnID,
		DB:         storeScope,
		SQL:        audit.RedactSecrets(strings.TrimSpace(res.NativeCommand)),
		OK:         !hasErr && !res.Outcome.Cancelled,
		DurationMs: res.Outcome.DurationMs,
		Rows:       int64(res.Outcome.RowsTotal),
		At:         time.Now().UnixMilli(),
	})
	return res, nil
}

func (s *TableFoldService) RedisLoadMore(cur executor.KeysetCursor) (redisql.LoadMoreResult, error) {
	return s.RedisLoadMoreCtx(context.Background(), cur)
}

func (s *TableFoldService) RedisLoadMoreCtx(ctx context.Context, cur executor.KeysetCursor) (redisql.LoadMoreResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 60*time.Second)
	defer cancel()
	drv, _, err := s.getDriverForScope(ctx, cur.ConnID, cur.Schema)
	if err != nil {
		return redisql.LoadMoreResult{}, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return redisql.LoadMoreResult{}, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	return redisql.LoadMore(ctx, rd, cur)
}

func (s *TableFoldService) RedisExplain(connID, db, script string) (*executor.PlanResult, error) {
	return s.RedisExplainCtx(context.Background(), connID, db, script)
}

func (s *TableFoldService) RedisExplainCtx(ctx context.Context, connID, db, script string) (*executor.PlanResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 30*time.Second)
	defer cancel()
	drv, _, err := s.getDriverForScope(ctx, connID, db)
	if err != nil {
		return nil, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	return redisql.ExplainScript(ctx, rd, script)
}

func (s *TableFoldService) RedisGenerateMutation(req redisql.GenerateMutationRequest) (redisql.GenerateMutationResult, error) {
	return s.RedisGenerateMutationCtx(context.Background(), req)
}

func (s *TableFoldService) RedisGenerateMutationCtx(ctx context.Context, req redisql.GenerateMutationRequest) (redisql.GenerateMutationResult, error) {
	req.Locale = i18n.FromContext(s.localeCtx(ctx))
	return redisql.GenerateMutation(req)
}

func (s *TableFoldService) RedisKeyspace(connID string) (map[string]int64, error) {
	return s.RedisKeyspaceCtx(context.Background(), connID)
}

func (s *TableFoldService) RedisKeyspaceCtx(ctx context.Context, connID string) (map[string]int64, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 5*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_redis", drv.Profile().Name))
	}
	return rd.KeyspaceCounts(ctx)
}

func (s *TableFoldService) RedisSearchKeys(req redisql.SearchKeysRequest) (redisql.SearchKeysResult, error) {
	return s.RedisSearchKeysCtx(context.Background(), req)
}

func (s *TableFoldService) RedisSearchKeysCtx(ctx context.Context, req redisql.SearchKeysRequest) (redisql.SearchKeysResult, error) {
	ctx = s.localeCtx(ctx)
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.DB)
	if err != nil {
		return redisql.SearchKeysResult{}, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return redisql.SearchKeysResult{}, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_redis", drv.Profile().Name))
	}
	return redisql.SearchKeys(ctx, rd, s.exec.Registry(), storeScope, req)
}

// RedisDBScanState returns the cached Redis prefix/BigKey reports and any active background jobs for a logical DB.
type RedisDBScanState struct {
	ConnID        string                     `json:"connId"`
	DB            string                     `json:"db"`
	ProfileReport *dba.RedisKeyProfileReport `json:"profileReport,omitempty"`
	BigKeyReport  *dba.RedisBigKeyReport     `json:"bigKeyReport,omitempty"`
	ProfileJob    *jobs.Job                  `json:"profileJob,omitempty"`
	BigKeyJob     *jobs.Job                  `json:"bigKeyJob,omitempty"`
}

func redisScopeKey(connID, storeScope string) string {
	return "scope:" + connID + ":" + storeScope
}

func redisActiveKey(kind, connID, storeScope string) string {
	return kind + ":" + connID + ":" + storeScope
}

func (s *TableFoldService) StartRedisKeyProfile(connID, db, pattern string, budget int) (jobs.Job, error) {
	return s.StartRedisKeyProfileCtx(context.Background(), connID, db, pattern, budget)
}

func (s *TableFoldService) StartRedisKeyProfileCtx(ctx context.Context, connID, db, pattern string, budget int) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, connID, db)
	if err != nil {
		return jobs.Job{}, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return jobs.Job{}, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	activeKey := redisActiveKey("prof", connID, storeScope)
	s.reportMu.Lock()
	if s.redisActiveJobs == nil {
		s.redisActiveJobs = map[string]string{}
	}
	if jid := s.redisActiveJobs[activeKey]; jid != "" {
		if existing, ok := s.jobs.Get(jid); ok && (existing.State == jobs.StateRunning || existing.State == jobs.StateQueued) {
			s.reportMu.Unlock()
			return existing, nil
		}
	}
	job := s.jobs.StartCtx(ctx, connID, "redis_key_profile", i18n.T(ctx, "app.job_redis_key_profile", storeScope), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		defer func() {
			s.reportMu.Lock()
			if s.redisActiveJobs[activeKey] == rep.JobID() {
				delete(s.redisActiveJobs, activeKey)
			}
			s.reportMu.Unlock()
		}()
		scanCtx, cancelScan := context.WithTimeout(jctx, 3*time.Minute)
		defer cancelScan()
		report, rerr := dba.RunRedisKeyProfile(scanCtx, rd, storeScope, pattern, budget, rep)
		if rerr != nil {
			return nil, rerr
		}
		s.reportMu.Lock()
		if s.redisKeyProfiles == nil {
			s.redisKeyProfiles = map[string]*dba.RedisKeyProfileReport{}
		}
		s.redisKeyProfiles[report.ProfileID] = report
		if jid := rep.JobID(); jid != "" {
			s.redisKeyProfiles[jid] = report
		}
		s.redisKeyProfiles[redisScopeKey(connID, storeScope)] = report
		s.reportMu.Unlock()
		return report, nil
	})
	s.redisActiveJobs[activeKey] = job.ID
	s.reportMu.Unlock()
	return job, nil
}

func (s *TableFoldService) RedisKeyProfileResult(id string) (*dba.RedisKeyProfileReport, error) {
	return s.RedisKeyProfileResultCtx(context.Background(), id)
}

func (s *TableFoldService) RedisKeyProfileResultCtx(ctx context.Context, id string) (*dba.RedisKeyProfileReport, error) {
	ctx = s.localeCtx(ctx)
	s.reportMu.Lock()
	rep := s.redisKeyProfiles[id]
	s.reportMu.Unlock()
	if rep == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.redis_key_profile_not_found", id))
	}
	return rep, nil
}

func (s *TableFoldService) StartRedisBigKeyScan(connID, db, pattern string, budget, topN int) (jobs.Job, error) {
	return s.StartRedisBigKeyScanCtx(context.Background(), connID, db, pattern, budget, topN)
}

func (s *TableFoldService) StartRedisBigKeyScanCtx(ctx context.Context, connID, db, pattern string, budget, topN int) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 15*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, connID, db)
	if err != nil {
		return jobs.Job{}, err
	}
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return jobs.Job{}, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	activeKey := redisActiveKey("big", connID, storeScope)
	s.reportMu.Lock()
	if s.redisActiveJobs == nil {
		s.redisActiveJobs = map[string]string{}
	}
	if jid := s.redisActiveJobs[activeKey]; jid != "" {
		if existing, ok := s.jobs.Get(jid); ok && (existing.State == jobs.StateRunning || existing.State == jobs.StateQueued) {
			s.reportMu.Unlock()
			return existing, nil
		}
	}
	job := s.jobs.StartCtx(ctx, connID, "redis_bigkey_scan", i18n.T(ctx, "app.job_redis_bigkey", storeScope), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		defer func() {
			s.reportMu.Lock()
			if s.redisActiveJobs[activeKey] == rep.JobID() {
				delete(s.redisActiveJobs, activeKey)
			}
			s.reportMu.Unlock()
		}()
		scanCtx, cancelScan := context.WithTimeout(jctx, 3*time.Minute)
		defer cancelScan()
		report, rerr := dba.RunRedisBigKeyScan(scanCtx, rd, storeScope, pattern, budget, topN, rep)
		if rerr != nil {
			return nil, rerr
		}
		s.reportMu.Lock()
		if s.redisBigKeys == nil {
			s.redisBigKeys = map[string]*dba.RedisBigKeyReport{}
		}
		s.redisBigKeys[report.ScanID] = report
		if jid := rep.JobID(); jid != "" {
			s.redisBigKeys[jid] = report
		}
		s.redisBigKeys[redisScopeKey(connID, storeScope)] = report
		if report.Profile != nil {
			if s.redisKeyProfiles == nil {
				s.redisKeyProfiles = map[string]*dba.RedisKeyProfileReport{}
			}
			s.redisKeyProfiles[report.Profile.ProfileID] = report.Profile
			s.redisKeyProfiles[redisScopeKey(connID, storeScope)] = report.Profile
		}
		s.reportMu.Unlock()
		return report, nil
	})
	s.redisActiveJobs[activeKey] = job.ID
	s.reportMu.Unlock()
	return job, nil
}

func (s *TableFoldService) RedisBigKeyScanResult(id string) (*dba.RedisBigKeyReport, error) {
	return s.RedisBigKeyScanResultCtx(context.Background(), id)
}

func (s *TableFoldService) RedisBigKeyScanResultCtx(ctx context.Context, id string) (*dba.RedisBigKeyReport, error) {
	ctx = s.localeCtx(ctx)
	s.reportMu.Lock()
	rep := s.redisBigKeys[id]
	s.reportMu.Unlock()
	if rep == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.redis_bigkey_not_found", id))
	}
	return rep, nil
}

func (s *TableFoldService) RedisScanState(connID, db string) (*RedisDBScanState, error) {
	return s.RedisScanStateCtx(context.Background(), connID, db)
}

func (s *TableFoldService) RedisScanStateCtx(ctx context.Context, connID, db string) (*RedisDBScanState, error) {
	ctx = s.localeCtx(ctx)
	storeScope := strings.TrimSpace(s.canonicalScope(ctx, connID, db))
	if storeScope == "" {
		storeScope = "db0"
	}
	scopeKey := redisScopeKey(connID, storeScope)
	profActiveKey := redisActiveKey("prof", connID, storeScope)
	bigActiveKey := redisActiveKey("big", connID, storeScope)

	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	out := &RedisDBScanState{
		ConnID:        connID,
		DB:            storeScope,
		ProfileReport: s.redisKeyProfiles[scopeKey],
		BigKeyReport:  s.redisBigKeys[scopeKey],
	}
	if jid := s.redisActiveJobs[profActiveKey]; jid != "" {
		if j, ok := s.jobs.Get(jid); ok && (j.State == jobs.StateRunning || j.State == jobs.StateQueued) {
			jCopy := j
			out.ProfileJob = &jCopy
		} else {
			delete(s.redisActiveJobs, profActiveKey)
		}
	}
	if jid := s.redisActiveJobs[bigActiveKey]; jid != "" {
		if j, ok := s.jobs.Get(jid); ok && (j.State == jobs.StateRunning || j.State == jobs.StateQueued) {
			jCopy := j
			out.BigKeyJob = &jCopy
		} else {
			delete(s.redisActiveJobs, bigActiveKey)
		}
	}
	return out, nil
}

func (s *TableFoldService) PlanRedisSetting(connID, name, value string, persistRewrite bool) (*dba.ChangePlan, error) {
	return s.PlanRedisSettingCtx(context.Background(), connID, name, value, persistRewrite)
}

func (s *TableFoldService) PlanRedisSettingCtx(ctx context.Context, connID, name, value string, persistRewrite bool) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanRedisSettingChangeWithLocale(drv, name, value, persistRewrite, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) MongoValidatorPrecheck(connID, db, collection, validatorJSON string) (dba.ValidatorPrecheckResult, error) {
	return s.MongoValidatorPrecheckCtx(context.Background(), connID, db, collection, validatorJSON)
}

func (s *TableFoldService) MongoValidatorPrecheckCtx(ctx context.Context, connID, db, collection, validatorJSON string) (dba.ValidatorPrecheckResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return dba.ValidatorPrecheckResult{}, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return dba.ValidatorPrecheckResult{}, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	return dba.PrecheckMongoValidator(ctx, md, db, collection, validatorJSON)
}

func (s *TableFoldService) MongoValidatorPlan(connID, db, collection, validatorJSON, level, action string) (*dba.ChangePlan, error) {
	return s.MongoValidatorPlanCtx(context.Background(), connID, db, collection, validatorJSON, level, action)
}

func (s *TableFoldService) MongoValidatorPlanCtx(ctx context.Context, connID, db, collection, validatorJSON, level, action string) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanMongoValidatorWithLocale(drv, db, collection, validatorJSON, level, action, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) MongoIndexActionPlan(connID, db, collection, indexName, action string) (*dba.ChangePlan, error) {
	return s.MongoIndexActionPlanCtx(context.Background(), connID, db, collection, indexName, action)
}

func (s *TableFoldService) MongoIndexActionPlanCtx(ctx context.Context, connID, db, collection, indexName, action string) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanMongoIndexActionWithLocale(drv, db, collection, indexName, action, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) PlanMongoCreateIndex(connID, db, collection string, spec dba.MongoCreateIndexSpec) (*dba.ChangePlan, error) {
	return s.PlanMongoCreateIndexCtx(context.Background(), connID, db, collection, spec)
}

func (s *TableFoldService) PlanMongoCreateIndexCtx(ctx context.Context, connID, db, collection string, spec dba.MongoCreateIndexSpec) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanMongoCreateIndexWithLocale(drv, db, collection, spec, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) PlanMongoCollectionAction(connID, db, collection, action string, params dba.MongoCollectionActionParams) (*dba.ChangePlan, error) {
	return s.PlanMongoCollectionActionCtx(context.Background(), connID, db, collection, action, params)
}

func (s *TableFoldService) PlanMongoCollectionActionCtx(ctx context.Context, connID, db, collection, action string, params dba.MongoCollectionActionParams) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanMongoCollectionActionWithLocale(drv, db, collection, action, params, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) StartMongoWatch(req dba.MongoWatchRequest) (string, error) {
	return s.StartMongoWatchCtx(context.Background(), req)
}

func (s *TableFoldService) StartMongoWatchCtx(ctx context.Context, req dba.MongoWatchRequest) (string, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, req.ConnID)
	if err != nil {
		return "", err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return "", fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	return s.mongoWatch.Start(ctx, md, req)
}

func (s *TableFoldService) StopMongoWatch(watchID string) {
	if s.mongoWatch != nil {
		s.mongoWatch.Stop(watchID)
	}
}

func (s *TableFoldService) PollMongoWatch(watchID string, afterSeq int64) (dba.MongoWatchPollResult, error) {
	if s.mongoWatch == nil {
		return dba.MongoWatchPollResult{WatchID: watchID, Status: "stopped", Events: []dba.MongoWatchEvent{}}, nil
	}
	return s.mongoWatch.Poll(watchID, afterSeq)
}

func (s *TableFoldService) SubscribeMongoWatch(watchID string) (<-chan dba.MongoWatchBroadcast, func(), error) {
	if s.mongoWatch == nil {
		return nil, nil, fmt.Errorf("watch manager unavailable")
	}
	return s.mongoWatch.Subscribe(watchID)
}

func (s *TableFoldService) ListPinnedCollections(connID, dbName string) ([]string, error) {
	return s.ListPinnedCollectionsCtx(context.Background(), connID, dbName)
}

func (s *TableFoldService) ListPinnedCollectionsCtx(ctx context.Context, connID, dbName string) ([]string, error) {
	ctx = s.localeCtx(ctx)
	return s.store.ListPinnedCollections(ctx, connID, dbName)
}

func (s *TableFoldService) TogglePinCollection(connID, dbName, collection string) (bool, error) {
	return s.TogglePinCollectionCtx(context.Background(), connID, dbName, collection)
}

func (s *TableFoldService) TogglePinCollectionCtx(ctx context.Context, connID, dbName, collection string) (bool, error) {
	ctx = s.localeCtx(ctx)
	return s.store.TogglePinCollection(ctx, connID, dbName, collection)
}

func (s *TableFoldService) MongoCheckDocValidator(connID, db, collection, docEJSON string) (dba.DocValidatorCheckResult, error) {
	return s.MongoCheckDocValidatorCtx(context.Background(), connID, db, collection, docEJSON)
}

func (s *TableFoldService) MongoCheckDocValidatorCtx(ctx context.Context, connID, db, collection, docEJSON string) (dba.DocValidatorCheckResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(ctx, connID)
	if err != nil {
		return dba.DocValidatorCheckResult{}, err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return dba.DocValidatorCheckResult{}, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	return dba.CheckMongoDocValidator(ctx, md, db, collection, docEJSON)
}

func (s *TableFoldService) KillMongoOp(connID, opID string) error {
	return s.KillMongoOpCtx(context.Background(), connID, opID)
}

func (s *TableFoldService) KillMongoOpCtx(ctx context.Context, connID, opID string) error {
	cctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, err := s.getDriver(cctx, connID)
	if err != nil {
		return err
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return fmt.Errorf("%s", i18n.T(cctx, "dba.mongo_not_driver"))
	}
	start := time.Now()
	err = md.KillOp(cctx, opID)
	resTag := "ok"
	errMsg := ""
	if err != nil {
		resTag = "error"
		errMsg = err.Error()
	}
	audit.Record(cctx, s.store, audit.Entry{
		ConnID:     connID,
		Env:        string(drv.Profile().Env),
		Action:     "killOp",
		Risk:       string(dba.RiskHigh),
		Statement:  fmt.Sprintf("db.adminCommand({ killOp: 1, op: %q })", opID),
		Result:     resTag,
		Error:      errMsg,
		DurationMs: time.Since(start).Milliseconds(),
	})
	return err
}

// ---------- Phase 9: Table Designer, Privilege Editor, Import & Logical Backup/Restore ----------

func (s *TableFoldService) InspectTableForDesigner(connID, schema, table string) (*dba.TableDesignState, error) {
	return s.InspectTableForDesignerCtx(context.Background(), connID, schema, table)
}

func (s *TableFoldService) InspectTableForDesignerCtx(ctx context.Context, connID, schema, table string) (*dba.TableDesignState, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, connID, schema)
	if err != nil {
		return nil, err
	}
	return dba.InspectTableForDesigner(ctx, drv, storeScope, table)
}

func (s *TableFoldService) populateDesignerGroupShards(ctx context.Context, req *dba.TableDesignRequest) {
	if !req.BatchGroup || strings.TrimSpace(req.GroupKey) == "" {
		return
	}
	if shards, err := s.store.ListTablesInGroup(ctx, req.ConnID, req.Schema, req.GroupKey); err == nil && len(shards) > 0 {
		req.ShardTables = shards
	}
}

func (s *TableFoldService) PreviewTableDesign(req dba.TableDesignRequest) (*dba.TableDesignPreview, error) {
	return s.PreviewTableDesignCtx(context.Background(), req)
}

func (s *TableFoldService) PreviewTableDesignCtx(ctx context.Context, req dba.TableDesignRequest) (*dba.TableDesignPreview, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 25*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return nil, err
	}
	req.Schema = storeScope
	s.populateDesignerGroupShards(ctx, &req)
	return dba.PreviewTableDesign(ctx, drv, req)
}

func (s *TableFoldService) PlanTableDesign(req dba.TableDesignRequest) (*dba.ChangePlan, error) {
	return s.PlanTableDesignCtx(context.Background(), req)
}

func (s *TableFoldService) PlanTableDesignCtx(ctx context.Context, req dba.TableDesignRequest) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 25*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return nil, err
	}
	req.Schema = storeScope
	s.populateDesignerGroupShards(ctx, &req)
	plan, err := dba.BuildTableDesignPlan(ctx, drv, req)
	if err != nil {
		return nil, err
	}
	if storeScope != "" {
		plan.Schema = storeScope
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) PlanPrivilegeChange(req dba.PrivilegeEditRequest) (*dba.ChangePlan, error) {
	return s.PlanPrivilegeChangeCtx(context.Background(), req)
}

func (s *TableFoldService) PlanPrivilegeChangeCtx(ctx context.Context, req dba.PrivilegeEditRequest) (*dba.ChangePlan, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Database)
	if err != nil {
		return nil, err
	}
	plan, err := dba.PlanPrivilegeChangeWithLocale(drv, req, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	if drv.Dialect() == driver.DialectPostgres && storeScope != "" {
		plan.Schema = storeScope
	}
	return s.plans.Register(plan), nil
}

func (s *TableFoldService) PreviewImport(req dba.ImportRequest) (*dba.ImportPreviewResult, error) {
	return s.PreviewImportCtx(context.Background(), req)
}

func (s *TableFoldService) PreviewImportCtx(ctx context.Context, req dba.ImportRequest) (*dba.ImportPreviewResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return nil, err
	}
	if drv.Dialect() != driver.DialectMongoDB {
		req.Schema = storeScope
	}
	return dba.PreviewImport(ctx, drv, req, s.allowedSQLiteRoot)
}

func (s *TableFoldService) StartImport(req dba.ImportRequest) (jobs.Job, error) {
	return s.StartImportCtx(context.Background(), req)
}

func (s *TableFoldService) StartImportCtx(ctx context.Context, req dba.ImportRequest) (jobs.Job, error) {
	ctx = s.localeCtx(ctx)
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(cctx, req.ConnID, req.Schema)
	if err != nil {
		return jobs.Job{}, err
	}
	if drv.Dialect() != driver.DialectMongoDB {
		req.Schema = storeScope
	}
	clientAddr := audit.ClientAddrFromContext(ctx, s.mode)
	profile := drv.Profile()
	if profile.ReadOnly {
		audit.Record(ctx, s.store, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "import",
			Risk:       string(dba.RiskHigh),
			Statement:  fmt.Sprintf("IMPORT %s INTO %s.%s", strings.ToUpper(req.Format), req.Schema, req.Table),
			Result:     "rejected",
			Error:      i18n.T(ctx, "dba.transfer_ro_audit"),
		})
		return jobs.Job{}, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "dba.transfer_ro_err"))
	}
	job := s.jobs.StartCtx(ctx, req.ConnID, "import", i18n.T(ctx, "app.job_import", req.Table), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.RunImportJob(jctx, s.store, drv, req, s.allowedSQLiteRoot, clientAddr, rep)
	})
	return job, nil
}

func (s *TableFoldService) BuildBackupCommand(req dba.BackupCommandRequest) (*dba.BackupCommandResult, error) {
	return s.BuildBackupCommandCtx(context.Background(), req)
}

func (s *TableFoldService) BuildBackupCommandCtx(ctx context.Context, req dba.BackupCommandRequest) (*dba.BackupCommandResult, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 10*time.Second)
	defer cancel()
	p, err := s.store.GetConnection(ctx, req.ConnID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", req.ConnID))
	}
	return dba.BuildBackupCommandWithLocale(*p, req, i18n.FromContext(ctx))
}

func (s *TableFoldService) storeBackupJSON(backupID, jobID, payload string) {
	s.backupsMu.Lock()
	defer s.backupsMu.Unlock()
	if _, exists := s.backups[backupID]; !exists {
		s.backupOrder = append(s.backupOrder, backupID)
	}
	s.backups[backupID] = payload
	if jobID != "" && jobID != backupID {
		s.backupAliases[jobID] = backupID
	}
	for len(s.backupOrder) > 6 {
		evict := s.backupOrder[0]
		s.backupOrder = s.backupOrder[1:]
		delete(s.backups, evict)
		for k, target := range s.backupAliases {
			if target == evict {
				delete(s.backupAliases, k)
			}
		}
	}
}

func (s *TableFoldService) GetLogicalBackupJSON(backupID string) (string, error) {
	return s.GetLogicalBackupJSONCtx(context.Background(), backupID)
}

func (s *TableFoldService) GetLogicalBackupJSONCtx(ctx context.Context, backupID string) (string, error) {
	ctx = s.localeCtx(ctx)
	s.backupsMu.Lock()
	defer s.backupsMu.Unlock()
	key := backupID
	if target, ok := s.backupAliases[key]; ok {
		key = target
	}
	raw, ok := s.backups[key]
	if !ok {
		return "", fmt.Errorf("%s", i18n.T(ctx, "app.backup_not_found", backupID))
	}
	return raw, nil
}

func (s *TableFoldService) StartLogicalBackup(req dba.LogicalBackupRequest) (jobs.Job, error) {
	return s.StartLogicalBackupCtx(context.Background(), req)
}

func (s *TableFoldService) StartLogicalBackupCtx(ctx context.Context, req dba.LogicalBackupRequest) (jobs.Job, error) {
	ctx, cancel := context.WithTimeout(s.localeCtx(ctx), 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(ctx, req.ConnID, req.Schema)
	if err != nil {
		return jobs.Job{}, err
	}
	if drv.Dialect() != driver.DialectMongoDB {
		req.Schema = storeScope
	}
	job := s.jobs.StartCtx(ctx, req.ConnID, "logical_backup", i18n.T(ctx, "app.job_logical_backup", req.Schema), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		bundle, berr := dba.CreateLogicalBackup(jctx, drv, req, rep)
		if berr != nil {
			return nil, berr
		}
		raw, merr := dba.MarshalBackupJSON(bundle)
		if merr == nil {
			s.storeBackupJSON(bundle.BackupID, rep.JobID(), raw)
		}
		return bundle, nil
	})
	return job, nil
}

func (s *TableFoldService) StartLogicalRestore(req dba.LogicalRestoreRequest) (jobs.Job, error) {
	return s.StartLogicalRestoreCtx(context.Background(), req)
}

func (s *TableFoldService) StartLogicalRestoreCtx(ctx context.Context, req dba.LogicalRestoreRequest) (jobs.Job, error) {
	ctx = s.localeCtx(ctx)
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	drv, storeScope, err := s.getDriverForScope(cctx, req.ConnID, req.TargetSchema)
	if err != nil {
		return jobs.Job{}, err
	}
	if drv.Dialect() != driver.DialectMongoDB {
		req.TargetSchema = storeScope
	}
	rawJSON := strings.TrimSpace(req.BundleJSON)
	if rawJSON == "" && strings.TrimSpace(req.BackupID) != "" {
		rawJSON, err = s.GetLogicalBackupJSONCtx(ctx, strings.TrimSpace(req.BackupID))
		if err != nil {
			return jobs.Job{}, err
		}
	}
	bundle, err := dba.UnmarshalBackupJSONWithLocale(rawJSON, i18n.FromContext(ctx))
	if err != nil {
		return jobs.Job{}, err
	}
	profile := drv.Profile()
	clientAddr := audit.ClientAddrFromContext(ctx, s.mode)
	risk := dba.RiskHigh
	if req.Overwrite {
		risk = dba.RiskDestructive
	}
	stmtSummary := fmt.Sprintf("RESTORE BACKUP %s TO %s (overwrite=%t)", bundle.BackupID, req.TargetSchema, req.Overwrite)
	if profile.ReadOnly {
		audit.Record(ctx, s.store, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "restore",
			Risk:       string(risk),
			Statement:  stmtSummary,
			Result:     "rejected",
			Error:      i18n.T(ctx, "dba.restore_ro_audit"),
		})
		return jobs.Job{}, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "dba.restore_ro_err"))
	}
	pseudoPlan := &dba.ChangePlan{
		ConnID:         profile.ID,
		Kind:           "restore",
		Schema:         req.TargetSchema,
		Engine:         profile.Dialect,
		Env:            profile.Env,
		TargetObject:   req.TargetSchema,
		Risk:           risk,
		ConfirmMode:    dba.ConfirmModeFor(profile.Env, risk),
		CombinedScript: stmtSummary,
	}
	if err := dba.ValidateConfirmationWithLocale(pseudoPlan, profile, req.ConfirmText, i18n.FromContext(ctx)); err != nil {
		audit.Record(ctx, s.store, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "restore",
			Risk:       string(risk),
			Statement:  stmtSummary,
			Result:     "rejected",
			Error:      err.Error(),
		})
		return jobs.Job{}, err
	}
	job := s.jobs.StartCtx(ctx, req.ConnID, "logical_restore", i18n.T(ctx, "app.job_logical_restore", req.TargetSchema), func(jctx context.Context, rep *jobs.Reporter) (any, error) {
		return dba.RestoreLogicalBackup(jctx, s.store, drv, bundle, req.TargetSchema, req.Overwrite, clientAddr, rep)
	})
	return job, nil
}

// ---------- internal helpers ----------

func (s *TableFoldService) resolveConnectionScope(ctx context.Context, connID, rawScope string) (*driver.ConnectionProfile, string, string, error) {
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, "", "", err
	}
	if p == nil {
		return nil, "", "", fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	if p.Dialect == driver.DialectPostgres {
		dbName, _, canonical := driver.ResolvePostgresScope(rawScope, *p)
		return p, dbName, canonical, nil
	}
	if p.Dialect == driver.DialectRedis {
		dbName, _ := driver.ResolveRedisDBScope(rawScope, *p)
		return p, dbName, dbName, nil
	}
	return p, "", strings.TrimSpace(rawScope), nil
}

func (s *TableFoldService) canonicalScope(ctx context.Context, connID, rawScope string) string {
	_, _, storeScope, err := s.resolveConnectionScope(ctx, connID, rawScope)
	if err != nil {
		return rawScope
	}
	return storeScope
}

func (s *TableFoldService) getDriverForScope(ctx context.Context, connID, rawScope string) (driver.DBDriver, string, error) {
	p, targetDB, storeScope, err := s.resolveConnectionScope(ctx, connID, rawScope)
	if err != nil {
		return nil, "", err
	}
	if p.Dialect != driver.DialectPostgres && p.Dialect != driver.DialectRedis {
		drv, err := s.getDriver(ctx, connID)
		return drv, storeScope, err
	}
	if p.Dialect == driver.DialectPostgres && strings.TrimSpace(rawScope) == "" {
		drv, err := s.getDriver(ctx, connID)
		if err != nil {
			return nil, "", err
		}
		effDB := driver.DefaultPostgresDatabase(drv.Profile())
		return drv, effDB + "/public", nil
	}
	if p.Dialect == driver.DialectRedis && strings.TrimSpace(rawScope) == "" {
		drv, err := s.getDriver(ctx, connID)
		if err != nil {
			return nil, "", err
		}
		dbName, _ := driver.ResolveRedisDBScope("", drv.Profile())
		return drv, dbName, nil
	}
	if existing := s.drivers.GetExistingForDatabase(connID, p.Dialect, targetDB); existing != nil {
		return existing, storeScope, nil
	}
	sec := s.loadSecrets(p.CredentialRef)
	drv, err := s.drivers.GetOrOpenForDatabaseWithLocale(*p, sec, targetDB, i18n.FromContext(ctx))
	if err != nil {
		return nil, "", err
	}
	return drv, storeScope, nil
}

func (s *TableFoldService) getDriver(ctx context.Context, connID string) (driver.DBDriver, error) {
	if existing := s.drivers.GetExisting(connID); existing != nil {
		return existing, nil
	}
	p, err := s.store.GetConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.conn_not_found", connID))
	}
	sec := s.loadSecrets(p.CredentialRef)
	return s.drivers.GetOrOpenWithLocale(*p, sec, i18n.FromContext(ctx))
}

func (s *TableFoldService) loadSecrets(ref string) driver.Secrets {
	if ref == "" {
		return driver.Secrets{}
	}
	raw, err := s.creds.Get(ref)
	if err != nil || raw == "" {
		return driver.Secrets{}
	}
	var sec driver.Secrets
	if err := json.Unmarshal([]byte(raw), &sec); err != nil {
		return driver.Secrets{Password: raw}
	}
	return sec
}

func (s *TableFoldService) saveSecrets(ref string, sec driver.Secrets) error {
	raw, err := json.Marshal(sec)
	if err != nil {
		return err
	}
	return s.creds.Set(ref, string(raw))
}

func (s *TableFoldService) loadRules(ctx context.Context, connID, schema string) []sharding.Rule {
	sch := s.normalizeRuleSchema(ctx, connID, schema)
	raw, err := s.store.GetRulePackYAML(ctx, connID, sch)
	if (err != nil || strings.TrimSpace(raw) == "") && strings.Contains(sch, "/") && driver.PostgresNamespace(sch) == "public" {
		if p, perr := s.store.GetConnection(ctx, connID); perr == nil && p != nil && p.Dialect == driver.DialectPostgres {
			if legacyRaw, lerr := s.store.GetRulePackYAML(ctx, connID, "public"); lerr == nil && strings.TrimSpace(legacyRaw) != "" {
				raw = legacyRaw
				err = nil
			}
		}
	}
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	pack, err := sharding.ImportYAML([]byte(raw))
	if err != nil {
		return nil
	}
	return pack.Rules
}

func (s *TableFoldService) loadConnectionRulesBySchema(ctx context.Context, connID string) (map[string][]sharding.Rule, []sharding.Rule) {
	rawBySchema, err := s.store.ListConnectionRulePacks(ctx, connID)
	if err != nil || len(rawBySchema) == 0 {
		return nil, nil
	}
	bySchema := make(map[string][]sharding.Rule, len(rawBySchema))
	var fallback []sharding.Rule
	defSch := s.normalizeRuleSchema(ctx, connID, "")
	for sch, raw := range rawBySchema {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		pack, err := sharding.ImportYAML([]byte(raw))
		if err != nil || len(pack.Rules) == 0 {
			continue
		}
		bySchema[sch] = pack.Rules
		if sch == defSch || len(fallback) == 0 {
			fallback = pack.Rules
		}
	}
	return bySchema, fallback
}

func (s *TableFoldService) resolveTableDetail(ctx context.Context, connID, schema, table string, drv driver.DBDriver) (*driver.TableDetail, error) {
	if cached, err := s.store.GetSchemaTemplate(ctx, connID, schema, table); err == nil && cached != nil {
		return cached, nil
	}
	detail, err := drv.DescribeTable(ctx, schema, table)
	if err != nil {
		return nil, err
	}
	_ = s.store.SaveSchemaTemplate(ctx, connID, schema, table, detail)
	return detail, nil
}

type storeTableLookup struct {
	st     *store.Store
	connID string
	schema string
}

func (l storeTableLookup) ListTablesInGroup(ctx context.Context, groupKey string) ([]string, error) {
	return l.st.ListTablesInGroup(ctx, l.connID, l.schema, groupKey)
}

func (l storeTableLookup) ListTablesByPrefix(ctx context.Context, prefix string) ([]string, error) {
	return l.st.ListTablesByPrefix(ctx, l.connID, l.schema, prefix)
}

func (l storeTableLookup) TableExistsSet(ctx context.Context, candidates []string) (map[string]bool, error) {
	return l.st.TableExistsSet(ctx, l.connID, l.schema, candidates)
}

func (l storeTableLookup) HasSyncedTables(ctx context.Context) (bool, error) {
	if meta, err := l.st.GetCatalogMeta(ctx, l.connID, l.schema); err == nil && meta != nil {
		return true, nil
	}
	cnt, err := l.st.CountCatalogTables(ctx, l.connID, l.schema)
	if err != nil {
		return false, err
	}
	return cnt > 0, nil
}

func (s *TableFoldService) lookupFor(connID, schema string) sharding.TableLookup {
	return storeTableLookup{st: s.store, connID: connID, schema: schema}
}
