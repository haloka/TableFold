package driver

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/haloka/TableFold/internal/i18n"
)

// Dialect identifies the target database engine.
type Dialect string

const (
	DialectMySQL    Dialect = "mysql"
	DialectMariaDB  Dialect = "mariadb"
	DialectPostgres Dialect = "postgres"
	DialectSQLite   Dialect = "sqlite"
	DialectMongoDB  Dialect = "mongodb"
	DialectRedis    Dialect = "redis"
)

// SQLiteAttachment describes one ATTACH DATABASE mount attached on every pooled connection.
type SQLiteAttachment struct {
	Alias    string `json:"alias"`
	FilePath string `json:"filePath"`
	ReadOnly bool   `json:"readOnly"`
}

// SQLiteConfig holds SQLite target connection options.
type SQLiteConfig struct {
	FilePath    string             `json:"filePath"`
	Mode        string             `json:"mode"` // "immutable" | "ro" | "rw"
	CopyTempWAL bool               `json:"copyTempWal,omitempty"`
	Attachments []SQLiteAttachment `json:"attachments,omitempty"`
}

// MongoConfig holds MongoDB connection, topology, auth, and read-preference options.
type MongoConfig struct {
	URI                 string `json:"uri,omitempty"`
	AuthSource          string `json:"authSource,omitempty"`
	AuthMechanism       string `json:"authMechanism,omitempty"` // "" | "SCRAM-SHA-256" | "SCRAM-SHA-1" | "MONGODB-X509"
	ReplicaSet          string `json:"replicaSet,omitempty"`
	ReadPreference      string `json:"readPreference,omitempty"` // "primary" | "primaryPreferred" | "secondary" | "secondaryPreferred" | "nearest"
	MaxStalenessSeconds int    `json:"maxStalenessSeconds,omitempty"`
	DirectConnection    bool   `json:"directConnection,omitempty"`
	SRVWarning          bool   `json:"srvWarning,omitempty"`
}

// RedisConfig holds Redis / Valkey topology, sampling, and read-routing options.
type RedisConfig struct {
	Mode             string            `json:"mode,omitempty"` // "standalone" | "sentinel" | "cluster"
	URI              string            `json:"uri,omitempty"`
	Addrs            []string          `json:"addrs,omitempty"`
	MasterName       string            `json:"masterName,omitempty"`
	SentinelUser     string            `json:"sentinelUser,omitempty"`
	DB               int               `json:"db,omitempty"`
	RESPProtocol     int               `json:"respProtocol,omitempty"`     // 2 | 3
	KeySeparators    string            `json:"keySeparators,omitempty"`    // default ":"
	ScanSampleBudget int               `json:"scanSampleBudget,omitempty"` // default 10000
	ReadFromReplica  bool              `json:"readFromReplica,omitempty"`
	AddrMap          map[string]string `json:"addrMap,omitempty"`
}

// IsMySQLFamily reports whether d uses MySQL wire/SQL conventions (backticks, # comments, \' escapes).
func (d Dialect) IsMySQLFamily() bool {
	return d == DialectMySQL || d == DialectMariaDB
}

// UsesDoubleQuoteIdent reports whether d quotes identifiers with double quotes ("...").
func (d Dialect) UsesDoubleQuoteIdent() bool {
	return d == DialectPostgres || d == DialectSQLite
}

// EnvTag identifies the safety tier of a connection.
type EnvTag string

const (
	EnvProd    EnvTag = "PROD"
	EnvStaging EnvTag = "STAGING"
	EnvDev     EnvTag = "DEV"
	EnvLocal   EnvTag = "LOCAL"
)

// SSHTunnelConfig describes optional SSH bastion forwarding settings.
type SSHTunnelConfig struct {
	Enabled        bool   `json:"enabled"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	User           string `json:"user"`
	AuthMethod     string `json:"authMethod"` // "key" | "password"
	PrivateKeyPath string `json:"privateKeyPath,omitempty"`
}

// ConnectionProfile stores metadata for a saved database connection without raw passwords.
type ConnectionProfile struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Dialect       Dialect         `json:"dialect"`
	Env           EnvTag          `json:"env"`
	Host          string          `json:"host"`
	Port          int             `json:"port"`
	User          string          `json:"user"`
	Database      string          `json:"database"`
	Databases     []string        `json:"databases,omitempty"`
	SSLMode       string          `json:"sslMode"` // "preferred" | "require" | "skip-verify" | "disable"
	ReadOnly      bool            `json:"readOnly"`
	CredentialRef string          `json:"credentialRef"`
	ServerVersion string          `json:"serverVersion,omitempty"`
	SSH           SSHTunnelConfig `json:"ssh"`
	SQLite        *SQLiteConfig   `json:"sqlite,omitempty"`
	Mongo         *MongoConfig    `json:"mongo,omitempty"`
	Redis         *RedisConfig    `json:"redis,omitempty"`
}

// NormalizedSQLiteConfig returns effective SQLite settings and enforces PROD/read-only safety defaults.
func (p ConnectionProfile) NormalizedSQLiteConfig() SQLiteConfig {
	var cfg SQLiteConfig
	if p.SQLite != nil {
		cfg = *p.SQLite
	}
	if cfg.FilePath == "" {
		cfg.FilePath = p.Host
	}
	if cfg.Mode == "" {
		if p.Env == EnvProd || p.ReadOnly {
			cfg.Mode = "ro"
		} else {
			cfg.Mode = "rw"
		}
	}
	if cfg.Mode != "immutable" && cfg.Mode != "ro" && cfg.Mode != "rw" {
		cfg.Mode = "ro"
	}
	if p.ReadOnly && cfg.Mode == "rw" {
		cfg.Mode = "ro"
	}
	return cfg
}

// NormalizedMongoConfig returns effective MongoDB options (English locale).
func (p ConnectionProfile) NormalizedMongoConfig() (MongoConfig, error) {
	return p.NormalizedMongoConfigWithLocale(i18n.LocaleEN)
}

// NormalizedMongoConfigWithLocale returns effective MongoDB options and enforces PROD/read-only and staleness bounds.
func (p ConnectionProfile) NormalizedMongoConfigWithLocale(loc i18n.Locale) (MongoConfig, error) {
	var cfg MongoConfig
	if p.Mongo != nil {
		cfg = *p.Mongo
	}
	cfg.URI = strings.TrimSpace(cfg.URI)
	cfg.AuthSource = strings.TrimSpace(cfg.AuthSource)
	cfg.AuthMechanism = strings.TrimSpace(cfg.AuthMechanism)
	cfg.ReplicaSet = strings.TrimSpace(cfg.ReplicaSet)
	cfg.ReadPreference = strings.TrimSpace(cfg.ReadPreference)

	if cfg.AuthSource == "" {
		cfg.AuthSource = "admin"
	}
	if cfg.ReadPreference == "" {
		if p.Env == EnvProd && p.ReadOnly {
			cfg.ReadPreference = "secondaryPreferred"
		} else if p.ReadOnly {
			cfg.ReadPreference = "primaryPreferred"
		} else {
			cfg.ReadPreference = "primary"
		}
	}
	switch cfg.ReadPreference {
	case "primary", "primaryPreferred", "secondary", "secondaryPreferred", "nearest":
	default:
		return MongoConfig{}, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_bad_read_pref", cfg.ReadPreference))
	}
	if cfg.MaxStalenessSeconds > 0 && cfg.MaxStalenessSeconds < 90 {
		return MongoConfig{}, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_min_staleness", cfg.MaxStalenessSeconds))
	}
	if cfg.MaxStalenessSeconds > 0 && cfg.ReadPreference == "primary" {
		return MongoConfig{}, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_primary_no_staleness"))
	}
	cfg.SRVWarning = strings.HasPrefix(strings.ToLower(cfg.URI), "mongodb+srv://") && p.SSH.Enabled
	return cfg, nil
}

// NormalizedRedisConfig returns effective Redis options (English locale).
func (p ConnectionProfile) NormalizedRedisConfig() (RedisConfig, error) {
	return p.NormalizedRedisConfigWithLocale(i18n.LocaleEN)
}

// NormalizedRedisConfigWithLocale returns effective Redis options with PROD/read-only safety defaults.
func (p ConnectionProfile) NormalizedRedisConfigWithLocale(loc i18n.Locale) (RedisConfig, error) {
	var cfg RedisConfig
	if p.Redis != nil {
		cfg = *p.Redis
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode == "" {
		cfg.Mode = "standalone"
	}
	switch cfg.Mode {
	case "standalone", "sentinel", "cluster":
	default:
		return RedisConfig{}, fmt.Errorf("%s", i18n.TLocale(loc, "driver.redis_bad_mode", cfg.Mode))
	}
	cfg.URI = strings.TrimSpace(cfg.URI)
	cfg.MasterName = strings.TrimSpace(cfg.MasterName)
	cfg.SentinelUser = strings.TrimSpace(cfg.SentinelUser)
	if cfg.Mode != "sentinel" {
		cfg.MasterName = ""
		cfg.SentinelUser = ""
	} else if cfg.MasterName == "" {
		return RedisConfig{}, fmt.Errorf("%s", i18n.TLocale(loc, "driver.redis_sentinel_master_required"))
	}
	if cfg.RESPProtocol != 2 && cfg.RESPProtocol != 3 {
		cfg.RESPProtocol = 3
	}
	if strings.TrimSpace(cfg.KeySeparators) == "" {
		cfg.KeySeparators = ":"
	}
	if cfg.ScanSampleBudget <= 0 {
		cfg.ScanSampleBudget = 10000
	}
	if cfg.ScanSampleBudget > 100000 {
		cfg.ScanSampleBudget = 100000
	}
	if cfg.DB < 0 {
		cfg.DB = 0
	}
	if cfg.Mode == "cluster" {
		cfg.DB = 0
	}
	if p.Env == EnvProd && p.ReadOnly && p.Redis == nil {
		cfg.ReadFromReplica = true
	}
	return cfg, nil
}

// ResolveRedisDBScope parses a Redis DB scope ("db0".."db15" or "0".."15") into canonical "dbN" and integer index.
func ResolveRedisDBScope(rawScope string, p ConnectionProfile) (string, int) {
	cfg, _ := p.NormalizedRedisConfig()
	if cfg.Mode == "cluster" {
		return "db0", 0
	}
	raw := strings.TrimSpace(rawScope)
	if raw == "" {
		raw = strings.TrimSpace(p.Database)
	}
	if raw == "" {
		return fmt.Sprintf("db%d", cfg.DB), cfg.DB
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "db") {
		lower = strings.TrimPrefix(lower, "db")
	}
	var idx int
	if _, err := fmt.Sscanf(lower, "%d", &idx); err == nil && idx >= 0 {
		return fmt.Sprintf("db%d", idx), idx
	}
	return fmt.Sprintf("db%d", cfg.DB), cfg.DB
}

// Secrets carries ephemeral credentials fetched from keyring/vault or entered by user.
type Secrets struct {
	Password         string `json:"password,omitempty"`
	SSHPassword      string `json:"sshPassword,omitempty"`
	SSHPassphrase    string `json:"sshPassphrase,omitempty"`
	SentinelPassword string `json:"sentinelPassword,omitempty"`
}

// TableMeta holds lightweight level-1 catalog info without scanning row counts or sizes.
type TableMeta struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

// ColumnMeta describes a column fetched lazily at level-2.
type ColumnMeta struct {
	Name           string `json:"name"`
	Type           string `json:"type"`
	Affinity       string `json:"affinity,omitempty"`
	Nullable       bool   `json:"nullable"`
	PrimaryKey     bool   `json:"primaryKey"`
	UniqueKey      bool   `json:"uniqueKey"`
	Generated      bool   `json:"generated,omitempty"`
	Hidden         int    `json:"hidden,omitempty"`
	HasDefault     bool   `json:"hasDefault,omitempty"`
	DefaultVal     string `json:"defaultVal,omitempty"`
	AutoIncrement  bool   `json:"autoIncrement,omitempty"`
	Extra          string `json:"extra,omitempty"`
	CharSet        string `json:"charSet,omitempty"`
	Collation      string `json:"collation,omitempty"`
	GenerationExpr string `json:"generationExpr,omitempty"`
	Comment        string `json:"comment,omitempty"`
}

// IndexMeta describes a table index fetched lazily at level-2.
type IndexMeta struct {
	Name         string   `json:"name"`
	Columns      []string `json:"columns"`
	Unique       bool     `json:"unique"`
	PartialWhere string   `json:"partialWhere,omitempty"`
	Origin       string   `json:"origin,omitempty"`
	SQL          string   `json:"sql,omitempty"`
}

// ForeignKeyMeta describes a foreign key constraint on a table.
type ForeignKeyMeta struct {
	ID         int      `json:"id"`
	Columns    []string `json:"columns"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	OnUpdate   string   `json:"onUpdate,omitempty"`
	OnDelete   string   `json:"onDelete,omitempty"`
}

// TriggerMeta describes a database trigger bound to a table.
type TriggerMeta struct {
	Name   string `json:"name"`
	Table  string `json:"table"`
	Timing string `json:"timing,omitempty"`
	Event  string `json:"event,omitempty"`
	SQL    string `json:"sql"`
}

// TableDetail holds level-2 schema details for a table or shared logical template.
type TableDetail struct {
	Schema        string           `json:"schema"`
	Table         string           `json:"table"`
	Kind          string           `json:"kind,omitempty"` // "table" | "view" | "virtual_table"
	EstimatedRow  int64            `json:"estimatedRows"`
	PrimaryKeys   []string         `json:"primaryKeys"`
	UniqueKeys    [][]string       `json:"uniqueKeys"`
	Columns       []ColumnMeta     `json:"columns"`
	Indexes       []IndexMeta      `json:"indexes"`
	ForeignKeys   []ForeignKeyMeta `json:"foreignKeys,omitempty"`
	Triggers      []TriggerMeta    `json:"triggers,omitempty"`
	NoPK          bool             `json:"noPK"`
	Strict        bool             `json:"strict,omitempty"`
	WithoutRowID  bool             `json:"withoutRowId,omitempty"`
	VirtualModule string           `json:"virtualModule,omitempty"`
	ShadowTables  []string         `json:"shadowTables,omitempty"`
	DDL           string           `json:"ddl,omitempty"`
}

// CellKind describes the lossless wire category of a result column or CellEnvelope.
type CellKind string

const (
	CellNull          CellKind = "null"
	CellMissing       CellKind = "missing"
	CellInt           CellKind = "int"
	CellDecimal       CellKind = "decimal"
	CellFloat         CellKind = "float"
	CellBool          CellKind = "bool"
	CellString        CellKind = "string"
	CellTime          CellKind = "time"
	CellInterval      CellKind = "interval"
	CellJSON          CellKind = "json"
	CellBinary        CellKind = "binary"
	CellUUID          CellKind = "uuid"
	CellEnum          CellKind = "enum"
	CellSet           CellKind = "set"
	CellBits          CellKind = "bits"
	CellArray         CellKind = "array"
	CellDocument      CellKind = "document"
	CellGeometry      CellKind = "geometry"
	CellNetwork       CellKind = "network"
	CellRange         CellKind = "range"
	CellVector        CellKind = "vector"
	CellObjectID      CellKind = "objectId"
	CellBSONTimestamp CellKind = "bsonTimestamp"
	CellRegex         CellKind = "regex"
	CellMinMaxKey     CellKind = "minMaxKey"
	CellDBRef         CellKind = "dbRef"
	CellUnknown       CellKind = "unknown"
)

// ResultColumn describes one column in a query result set.
type ResultColumn struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Kind        CellKind `json:"kind"`
	Numeric     bool     `json:"numeric"`
	RawNumeric  bool     `json:"rawNumeric,omitempty"`
	Affinity    string   `json:"affinity,omitempty"`
	EnumValues  []string `json:"enumValues,omitempty"`
	ElementKind CellKind `json:"elementKind,omitempty"`
	SRID        int      `json:"srid,omitempty"`
	PK           bool     `json:"pk,omitempty"`
	Provenance   bool     `json:"provenance,omitempty"`
	Scale        *int     `json:"scale,omitempty"`
	PathSegments []string `json:"pathSegments,omitempty"`
}

// CatalogFingerprint is an ultra-cheap 1-row table-name digest for drift detection (no stats I/O).
type CatalogFingerprint struct {
	TableCount  int64  `json:"tableCount"`
	Fingerprint string `json:"fingerprint"`
}

// DBDriver defines the database adapter contract implemented by SQL (and future) engine drivers.
type DBDriver interface {
	Dialect() Dialect
	Profile() ConnectionProfile
	RawDB() *sql.DB
	Ping(ctx context.Context) (string, error)
	ServerInfo(ctx context.Context) (ServerInfo, error)
	Capabilities(ctx context.Context) (CapabilityManifest, error)
	ListDatabases(ctx context.Context) ([]string, error)
	ListChildren(ctx context.Context, path CatalogPath) ([]CatalogNode, error)
	ListTables(ctx context.Context, schema string) ([]TableMeta, error)
	CatalogFingerprint(ctx context.Context, schema string) (CatalogFingerprint, error)
	DescribeTable(ctx context.Context, schema, table string) (*TableDetail, error)
	AcquireConn(ctx context.Context, schema string) (*sql.Conn, int64, error)
	CancelQuery(ctx context.Context, backendID int64) error
	KillConnection(ctx context.Context, backendID int64) error
	Close() error
}

// EngineDriver and SQLSessionDriver alias the multi-engine contracts from docs/dba/01-engine-abstraction.md.
type EngineDriver = DBDriver
type SQLSessionDriver = DBDriver
