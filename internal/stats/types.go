package stats

import "time"

// CapacitySnapshot represents an on-demand lightweight database capacity snapshot (Option A).
type CapacitySnapshot struct {
	ConnectionID   string            `json:"connectionId"`
	Schema         string            `json:"schema"`
	CollectedAt    time.Time         `json:"collectedAt"`
	DurationSec    float64           `json:"durationSec"`
	TotalTables    int               `json:"totalTables"`
	TotalGroups    int               `json:"totalGroups"`
	DataBytes      int64             `json:"dataBytes"`
	IndexBytes     int64             `json:"indexBytes"`
	DiskFileBytes  int64             `json:"diskFileBytes"`
	FreeBytes      int64             `json:"freeBytes"`
	LogBytes       int64             `json:"logBytes"`
	Delta24hBytes  *int64            `json:"delta24hBytes,omitempty"`
	Delta7dBytes   *int64            `json:"delta7dBytes,omitempty"`
	Schemas        []SchemaStat      `json:"schemas"`
	Groups         []GroupStat       `json:"groups"`
	ReclaimableTop []ReclaimableInfo `json:"reclaimableTop"`
	Collations     []CollationStat   `json:"collations"`
	Diagnostics    []DiagnosticItem  `json:"diagnostics"`
	Warnings       []string          `json:"warnings,omitempty"`
}

// SchemaStat summarizes capacity per database/schema.
type SchemaStat struct {
	Name          string `json:"name"`
	Tables        int    `json:"tables"`
	EstimatedRows int64  `json:"estimatedRows"`
	DataBytes     int64  `json:"dataBytes"`
	IndexBytes    int64  `json:"indexBytes"`
	FreeBytes     int64  `json:"freeBytes"`
}

// ShardSizeEntry represents one physical shard's size & row count for skew breakdown.
type ShardSizeEntry struct {
	Table         string `json:"table"`
	EstimatedRows int64  `json:"estimatedRows"`
	DataBytes     int64  `json:"dataBytes"`
	IndexBytes    int64  `json:"indexBytes"`
	FreeBytes     int64  `json:"freeBytes"`
}

// GroupStat summarizes folded logical table group capacity and intra-group skew.
type GroupStat struct {
	GroupKey      string           `json:"groupKey"`
	Schema        string           `json:"schema"`
	TableCount    int              `json:"tableCount"`
	EstimatedRows int64            `json:"estimatedRows"`
	DataBytes     int64            `json:"dataBytes"`
	IndexBytes    int64            `json:"indexBytes"`
	FreeBytes     int64            `json:"freeBytes"`
	Skew          *ShardSkew       `json:"skew,omitempty"`
	TopShards     []ShardSizeEntry `json:"topShards,omitempty"`
}

// ShardSkew exposes hot shards inside a single logical group (e.g. a 1.8GB outlier).
type ShardSkew struct {
	MaxTable    string  `json:"maxTable"`
	MaxBytes    int64   `json:"maxBytes"`
	MinTable    string  `json:"minTable"`
	MinBytes    int64   `json:"minBytes"`
	MedianBytes int64   `json:"medianBytes"`
	SkewRatio   float64 `json:"skewRatio"`
}

// ReclaimableInfo describes a table with significant reclaimable space and safe maintenance SQL.
type ReclaimableInfo struct {
	Schema         string `json:"schema"`
	Table          string `json:"table"`
	FileBytes      int64  `json:"fileBytes"`
	FreeBytes      int64  `json:"freeBytes"`
	MaintenanceSQL string `json:"maintenanceSql"`
}

// CollationStat tracks table collation distribution to flag accidental mixed collations.
type CollationStat struct {
	Name   string `json:"name"`
	Tables int    `json:"tables"`
	Bytes  int64  `json:"bytes"`
}

// DiagnosticItem captures lightweight read-only checks (no-PK tables, mixed collations, long trx).
type DiagnosticItem struct {
	ID       string   `json:"id"`
	Severity string   `json:"severity"` // "crit" | "warn" | "notice" | "ok"
	Title    string   `json:"title"`
	Summary  string   `json:"summary"`
	Count    int      `json:"count"`
	Samples  []string `json:"samples,omitempty"`
}
