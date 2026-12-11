package dba

import (
	"context"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// StorageReport unifies engine-specific deep storage diagnostics for CapacityView v2.
type StorageReport struct {
	ConnID   string              `json:"connId"`
	Schema   string              `json:"schema"`
	Engine   driver.Dialect      `json:"engine"`
	MySQL    *MySQLStorageReport `json:"mysql,omitempty"`
	Postgres *PGStorageReport    `json:"postgres,omitempty"`
	SQLite   *SQLiteFileReport   `json:"sqlite,omitempty"`
	Mongo    *MongoStorageReport `json:"mongo,omitempty"`
	Redis    *RedisStorageReport `json:"redis,omitempty"`
}

// CollectStorageReport dispatches engine-specific deep storage diagnostics.
func CollectStorageReport(ctx context.Context, drv driver.DBDriver, schema string) (*StorageReport, error) {
	rep := &StorageReport{
		ConnID: drv.Profile().ID,
		Schema: schema,
		Engine: drv.Dialect(),
	}
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		m, err := CollectMySQLStorageReport(ctx, drv, schema)
		if err != nil {
			return nil, err
		}
		rep.MySQL = m
	case driver.DialectPostgres:
		p, err := CollectPGStorageReport(ctx, drv, schema)
		if err != nil {
			return nil, err
		}
		rep.Postgres = p
	case driver.DialectSQLite:
		s, err := SQLiteFileStatus(ctx, drv, schema)
		if err != nil {
			return nil, err
		}
		rep.SQLite = s
	case driver.DialectMongoDB:
		m, err := CollectMongoStorageReport(ctx, drv, schema)
		if err != nil {
			return nil, err
		}
		rep.Mongo = m
	case driver.DialectRedis:
		r, err := CollectRedisStorageReport(ctx, drv, schema)
		if err != nil {
			return nil, err
		}
		rep.Redis = r
	default:
		return nil, driver.ErrNotSupported{
			Feature: driver.FeatStorageOverview,
			Reason:  i18n.T(ctx, "dba.reports_storage_unsupported", drv.Dialect()),
			Locale:  i18n.FromContext(ctx),
		}
	}
	return rep, nil
}

// ReplicationReport unifies MySQL Replica/GTID and PostgreSQL Slots/WAL status.
type ReplicationReport struct {
	ConnID           string          `json:"connId"`
	Engine           driver.Dialect  `json:"engine"`
	Role             string          `json:"role"` // "primary" | "replica" | "standalone"
	Degraded         bool            `json:"degraded,omitempty"`
	Warnings         []string        `json:"warnings,omitempty"`
	FixSQL           string          `json:"fixSql,omitempty"`
	MySQL            *MySQLReplInfo  `json:"mysql,omitempty"`
	Postgres         *PGReplInfo     `json:"postgres,omitempty"`
	Mongo            *MongoReplInfo  `json:"mongo,omitempty"`
	Redis            *RedisReplInfo  `json:"redis,omitempty"`
	ControlTemplates []ControlScript `json:"controlTemplates,omitempty"`
}

// ControlScript carries a copyable / open-in-editor DBA script template (never silently executed).
type ControlScript struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	DangerNote  string `json:"dangerNote,omitempty"`
	SQL         string `json:"sql"`
}

// CollectReplicationReport dispatches engine-specific replication diagnostics.
func CollectReplicationReport(ctx context.Context, drv driver.DBDriver) (*ReplicationReport, error) {
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		return CollectMySQLReplication(ctx, drv)
	case driver.DialectPostgres:
		return CollectPGReplication(ctx, drv)
	case driver.DialectMongoDB:
		return CollectMongoReplication(ctx, drv)
	case driver.DialectRedis:
		return CollectRedisReplication(ctx, drv)
	default:
		return nil, driver.ErrNotSupported{
			Feature: driver.FeatInternalsRepl,
			Reason:  i18n.T(ctx, "dba.reports_repl_unsupported", drv.Dialect()),
			Locale:  i18n.FromContext(ctx),
		}
	}
}

// PrivilegeRiskItem flags one security/least-privilege audit finding.
type PrivilegeRiskItem struct {
	Severity string `json:"severity"` // "high" | "warn" | "info"
	Subject  string `json:"subject"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	FixSQL   string `json:"fixSql,omitempty"`
}

// PrivilegeAccount describes a normalized MySQL user or PostgreSQL role.
type PrivilegeAccount struct {
	Name          string   `json:"name"`
	Host          string   `json:"host,omitempty"`
	AuthPlugin    string   `json:"authPlugin,omitempty"`
	EmptyPassword bool     `json:"emptyPassword,omitempty"`
	Locked        bool     `json:"locked,omitempty"`
	SuperOrAdmin  bool     `json:"superOrAdmin"`
	CanWrite      bool     `json:"canWrite,omitempty"`
	CanLogin      bool     `json:"canLogin"`
	BypassRLS     bool     `json:"bypassRls,omitempty"`
	Replication   bool     `json:"replication,omitempty"`
	GrantOption   bool     `json:"grantOption,omitempty"`
	MemberOf      []string `json:"memberOf,omitempty"`
	Summary       string   `json:"summary"`
	Risks         []string `json:"risks,omitempty"`
}

// PGHSBARule represents one row from pg_hba_file_rules (when permitted).
type PGHSBARule struct {
	LineNumber int      `json:"lineNumber"`
	Type       string   `json:"type"`
	Database   []string `json:"database"`
	UserName   []string `json:"userName"`
	Address    string   `json:"address,omitempty"`
	AuthMethod string   `json:"authMethod"`
	Error      string   `json:"error,omitempty"`
}

// PrivilegeMatrix bundles accounts/roles and actionable risk findings.
type PrivilegeMatrix struct {
	ConnID   string              `json:"connId"`
	Engine   driver.Dialect      `json:"engine"`
	Degraded bool                `json:"degraded,omitempty"`
	Warnings []string            `json:"warnings,omitempty"`
	FixSQL   string              `json:"fixSql,omitempty"`
	Accounts []PrivilegeAccount  `json:"accounts"`
	Risks    []PrivilegeRiskItem `json:"risks"`
	HBARules []PGHSBARule        `json:"hbaRules,omitempty"`
}

// CollectPrivilegeMatrix dispatches engine-specific privilege & security auditing.
func CollectPrivilegeMatrix(ctx context.Context, drv driver.DBDriver) (*PrivilegeMatrix, error) {
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		return CollectMySQLPrivileges(ctx, drv)
	case driver.DialectPostgres:
		return CollectPGPrivileges(ctx, drv)
	case driver.DialectMongoDB:
		return CollectMongoPrivileges(ctx, drv)
	case driver.DialectRedis:
		return CollectRedisPrivileges(ctx, drv)
	default:
		return nil, driver.ErrNotSupported{
			Feature: driver.FeatInternalsSecurity,
			Reason:  i18n.T(ctx, "dba.reports_priv_unsupported", drv.Dialect()),
			Locale:  i18n.FromContext(ctx),
		}
	}
}
