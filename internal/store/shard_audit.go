package store

import (
	"context"
	"database/sql"
	"errors"
)

// ShardAuditRunRecord persists summary & cluster payload of a shard drift audit run.
type ShardAuditRunRecord struct {
	ID               string `json:"id"`
	ConnID           string `json:"connId"`
	Schema           string `json:"schema"`
	GroupKey         string `json:"groupKey"`
	BaselineMode     string `json:"baselineMode"`
	TotalShards      int    `json:"totalShards"`
	ConsistentShards int    `json:"consistentShards"`
	AnomalousShards  int    `json:"anomalousShards"`
	DurationMs       int64  `json:"durationMs"`
	PayloadJSON      string `json:"payloadJson"`
	CreatedAt        string `json:"createdAt"`
}

func (s *Store) SaveShardAuditRun(ctx context.Context, r ShardAuditRunRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO shard_audit_runs (id, connection_id, schema_name, group_key, baseline_mode, total_shards, consistent_shards, anomalous_shards, duration_ms, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			payload_json = excluded.payload_json,
			anomalous_shards = excluded.anomalous_shards,
			consistent_shards = excluded.consistent_shards
	`, r.ID, r.ConnID, r.Schema, r.GroupKey, r.BaselineMode, r.TotalShards, r.ConsistentShards, r.AnomalousShards, r.DurationMs, r.PayloadJSON)
	return err
}

func (s *Store) LatestShardAuditRun(ctx context.Context, connID, schema, groupKey string) (*ShardAuditRunRecord, error) {
	var r ShardAuditRunRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT id, connection_id, schema_name, group_key, baseline_mode, total_shards, consistent_shards, anomalous_shards, duration_ms, payload_json, created_at
		FROM shard_audit_runs
		WHERE connection_id = ? AND schema_name = ? AND group_key = ?
		ORDER BY created_at DESC LIMIT 1
	`, connID, schema, groupKey).Scan(
		&r.ID, &r.ConnID, &r.Schema, &r.GroupKey, &r.BaselineMode,
		&r.TotalShards, &r.ConsistentShards, &r.AnomalousShards, &r.DurationMs, &r.PayloadJSON, &r.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) GetShardAuditRun(ctx context.Context, id string) (*ShardAuditRunRecord, error) {
	var r ShardAuditRunRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT id, connection_id, schema_name, group_key, baseline_mode, total_shards, consistent_shards, anomalous_shards, duration_ms, payload_json, created_at
		FROM shard_audit_runs
		WHERE id = ?
	`, id).Scan(
		&r.ID, &r.ConnID, &r.Schema, &r.GroupKey, &r.BaselineMode,
		&r.TotalShards, &r.ConsistentShards, &r.AnomalousShards, &r.DurationMs, &r.PayloadJSON, &r.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}
