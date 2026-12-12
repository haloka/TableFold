package store

// SchemaDDL defines the pure-Go SQLite local cache schema used by TableFold.
const SchemaDDL = `
CREATE TABLE IF NOT EXISTS connections (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	dialect TEXT NOT NULL,
	env TEXT NOT NULL DEFAULT 'DEV',
	host TEXT NOT NULL,
	port INTEGER NOT NULL,
	username TEXT NOT NULL,
	database_name TEXT NOT NULL DEFAULT '',
	ssl_mode TEXT NOT NULL DEFAULT 'preferred',
	read_only INTEGER NOT NULL DEFAULT 1,
	credential_ref TEXT NOT NULL,
	ssh_json TEXT NOT NULL DEFAULT '{}',
	options_json TEXT NOT NULL DEFAULT '{}',
	server_version TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS databases_cache (
	connection_id TEXT NOT NULL,
	db_name TEXT NOT NULL,
	synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, db_name)
);

CREATE TABLE IF NOT EXISTS catalog_meta (
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	table_count INTEGER NOT NULL DEFAULT 0,
	fingerprint TEXT NOT NULL DEFAULT '',
	synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, schema_name)
);

CREATE TABLE IF NOT EXISTS table_catalog (
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	table_name TEXT NOT NULL,
	group_key TEXT NOT NULL,
	group_kind TEXT NOT NULL DEFAULT 'single',
	rule_id TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL DEFAULT '',
	synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, schema_name, table_name)
);

CREATE INDEX IF NOT EXISTS idx_table_catalog_group
	ON table_catalog (connection_id, schema_name, group_key, table_name);

CREATE VIRTUAL TABLE IF NOT EXISTS table_catalog_fts USING fts5(
	connection_id UNINDEXED,
	schema_name UNINDEXED,
	table_name,
	group_key,
	tokenize = 'unicode61 tokenchars _'
);

CREATE TABLE IF NOT EXISTS schema_templates (
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	group_key TEXT NOT NULL,
	template_table TEXT NOT NULL,
	detail_json TEXT NOT NULL,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, schema_name, group_key)
);

CREATE TABLE IF NOT EXISTS object_inspector_cache (
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	object_name TEXT NOT NULL,
	fingerprint TEXT NOT NULL DEFAULT '',
	detail_json TEXT NOT NULL,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, schema_name, object_name)
);

CREATE TABLE IF NOT EXISTS sharding_rules (
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL DEFAULT '',
	yaml_body TEXT NOT NULL,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, schema_name)
);

CREATE TABLE IF NOT EXISTS capacity_snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	collected_at DATETIME NOT NULL,
	total_data_bytes INTEGER NOT NULL,
	total_index_bytes INTEGER NOT NULL,
	total_free_bytes INTEGER NOT NULL,
	payload_json TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_capacity_snapshots_conn_time
	ON capacity_snapshots (connection_id, schema_name, collected_at DESC);

CREATE TABLE IF NOT EXISTS query_history (
	id TEXT PRIMARY KEY,
	doc_id TEXT NOT NULL,
	conn_id TEXT NOT NULL,
	db_name TEXT NOT NULL,
	sql_text TEXT NOT NULL,
	ok INTEGER NOT NULL,
	duration_ms INTEGER NOT NULL,
	rows_count INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_query_history_time
	ON query_history (created_at DESC);

CREATE TABLE IF NOT EXISTS workspace_docs (
	id TEXT PRIMARY KEY,
	sort_order INTEGER NOT NULL DEFAULT 0,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	conn_id TEXT NOT NULL,
	db_name TEXT NOT NULL,
	sql_text TEXT NOT NULL,
	saved_sql TEXT NOT NULL,
	limit_val INTEGER NOT NULL DEFAULT 200,
	tx_mode TEXT NOT NULL DEFAULT 'auto',
	include_plan INTEGER NOT NULL DEFAULT 0,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS catalog_nodes (
	connection_id TEXT NOT NULL,
	catalog_name TEXT NOT NULL,
	namespace_name TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	parent_name TEXT NOT NULL DEFAULT '',
	group_key TEXT NOT NULL DEFAULT '',
	badges_json TEXT NOT NULL DEFAULT '[]',
	actions_json TEXT NOT NULL DEFAULT '[]',
	has_children INTEGER NOT NULL DEFAULT 0,
	meta_json TEXT NOT NULL DEFAULT '{}',
	synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, catalog_name, namespace_name, kind, name)
);

CREATE INDEX IF NOT EXISTS idx_catalog_nodes_parent
	ON catalog_nodes (connection_id, catalog_name, namespace_name, parent_name, kind);

CREATE VIRTUAL TABLE IF NOT EXISTS catalog_nodes_fts USING fts5(
	connection_id UNINDEXED,
	catalog_name UNINDEXED,
	namespace_name UNINDEXED,
	kind UNINDEXED,
	name,
	group_key,
	tokenize = 'unicode61 tokenchars _'
);

CREATE TABLE IF NOT EXISTS audit_log (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	os_user TEXT NOT NULL,
	client_addr TEXT NOT NULL DEFAULT '',
	connection_id TEXT NOT NULL,
	env TEXT NOT NULL,
	action TEXT NOT NULL,
	risk TEXT NOT NULL,
	statement TEXT NOT NULL,
	stmt_hash TEXT NOT NULL,
	affected INTEGER NOT NULL DEFAULT 0,
	result TEXT NOT NULL,
	error TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_audit_log_time
	ON audit_log (at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_conn_time
	ON audit_log (connection_id, at DESC, id DESC);

CREATE TABLE IF NOT EXISTS shard_audit_runs (
	id TEXT PRIMARY KEY,
	connection_id TEXT NOT NULL,
	schema_name TEXT NOT NULL,
	group_key TEXT NOT NULL,
	baseline_mode TEXT NOT NULL,
	total_shards INTEGER NOT NULL DEFAULT 0,
	consistent_shards INTEGER NOT NULL DEFAULT 0,
	anomalous_shards INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	payload_json TEXT NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS pinned_collections (
	connection_id TEXT NOT NULL,
	db_name TEXT NOT NULL,
	collection_name TEXT NOT NULL,
	pinned_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	PRIMARY KEY (connection_id, db_name, collection_name)
);

CREATE INDEX IF NOT EXISTS idx_shard_audit_runs_lookup
	ON shard_audit_runs (connection_id, schema_name, group_key, created_at DESC);

CREATE TABLE IF NOT EXISTS saved_queries (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	dialect TEXT NOT NULL DEFAULT 'mysql',
	conn_id TEXT NOT NULL DEFAULT '',
	db_name TEXT NOT NULL DEFAULT '',
	sql_text TEXT NOT NULL,
	pinned INTEGER NOT NULL DEFAULT 0,
	view_mode TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_saved_queries_updated
	ON saved_queries (pinned DESC, updated_at DESC);

CREATE TABLE IF NOT EXISTS sql_snippets (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	dialect TEXT NOT NULL DEFAULT '',
	tags TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_sql_snippets_updated
	ON sql_snippets (updated_at DESC);
`
