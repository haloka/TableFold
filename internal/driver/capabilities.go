package driver

import "github.com/haloka/TableFold/internal/i18n"

// SupportLevel declares how well an active connection supports a capability.
type SupportLevel string

const (
	SupportFull     SupportLevel = "full"
	SupportPartial  SupportLevel = "partial"
	SupportExternal SupportLevel = "external"
	SupportNone     SupportLevel = "none"
)

// FeatureKey identifies a single engine-adaptive UI or backend capability.
type FeatureKey string

const (
	FeatQueryEditor         FeatureKey = "query.editor"
	FeatQueryCancel         FeatureKey = "query.cancel"
	FeatQueryTxManual       FeatureKey = "query.tx_manual"
	FeatQuerySharding       FeatureKey = "query.sharding"
	FeatExplainEstimate     FeatureKey = "explain.estimate"
	FeatExplainAnalyze      FeatureKey = "explain.analyze"
	FeatInspectorDDL           FeatureKey = "inspector.ddl"
	FeatInspectorRebuild       FeatureKey = "inspector.rebuild"
	FeatInspectorAffinity      FeatureKey = "inspector.affinity"
	FeatInspectorPartitions    FeatureKey = "inspector.partitions"
	FeatInspectorSchemaProfile FeatureKey = "inspector.schema_profile"
	FeatMongoPipeline          FeatureKey = "mongo.pipeline"
	FeatMongoChangeStream      FeatureKey = "mongo.change_stream"
	FeatStorageOverview        FeatureKey = "storage.overview"
	FeatStorageDbstat          FeatureKey = "storage.dbstat"
	FeatStorageBloat           FeatureKey = "storage.bloat"
	FeatStorageChunks          FeatureKey = "storage.chunks"
	FeatMonitorSessions     FeatureKey = "monitor.sessions"
	FeatMonitorLocks        FeatureKey = "monitor.locks"
	FeatMonitorSlowQueries  FeatureKey = "monitor.slow_queries"
	FeatInternalsSettings   FeatureKey = "internals.settings"
	FeatInternalsRepl       FeatureKey = "internals.replication"
	FeatInternalsSecurity   FeatureKey = "internals.security"
	FeatHealthChecks        FeatureKey = "health.checks"
	FeatBackupCLIGen        FeatureKey = "backup.cli_gen"
	FeatBackupOnlineCopy    FeatureKey = "backup.online_copy"
)

// FeatureStatus describes support level plus actionable degrade reason & remediation hint.
type FeatureStatus struct {
	Level  SupportLevel `json:"level"`
	Reason string       `json:"reason,omitempty"`
	Fix    string       `json:"fix,omitempty"`
}

// ServerInfo describes the connected engine release and read-only/topology state.
type ServerInfo struct {
	Engine     Dialect           `json:"engine"`
	Version    string            `json:"version"`
	RawVersion string            `json:"rawVersion,omitempty"`
	ReadOnly   bool              `json:"readOnly"`
	Topology   string            `json:"topology,omitempty"` // "standalone" | "primary" | "replica" | "file"
	Extra      map[string]string `json:"extra,omitempty"`
}

// CapabilityManifest declares all feature capabilities probed for a connection.
type CapabilityManifest struct {
	ConnID   string                       `json:"connId"`
	Server   ServerInfo                   `json:"server"`
	Features map[FeatureKey]FeatureStatus `json:"features"`
}

// ErrNotSupported is returned when a backend operation is unavailable on the current engine/permission set.
type ErrNotSupported struct {
	Feature FeatureKey  `json:"feature"`
	Reason  string      `json:"reason"`
	Fix     string      `json:"fix,omitempty"`
	Locale  i18n.Locale `json:"-"`
}

func (e ErrNotSupported) Error() string {
	if e.Fix != "" {
		return i18n.TLocale(e.Locale, "driver.not_supported_with_fix", e.Feature, e.Reason, e.Fix)
	}
	return i18n.TLocale(e.Locale, "driver.not_supported", e.Feature, e.Reason)
}

func fullCap() FeatureStatus {
	return FeatureStatus{Level: SupportFull}
}

func partialCap(reason, fix string) FeatureStatus {
	return FeatureStatus{Level: SupportPartial, Reason: reason, Fix: fix}
}

func noneCap(reason, fix string) FeatureStatus {
	return FeatureStatus{Level: SupportNone, Reason: reason, Fix: fix}
}

func externalCap(reason, fix string) FeatureStatus {
	return FeatureStatus{Level: SupportExternal, Reason: reason, Fix: fix}
}
