package dba

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// ---------- PostgreSQL MVCC Bloat, XID Wraparound & xmin Blockers (D13) ----------

// PGXminBlocker identifies an object holding back PostgreSQL's global xmin cleanup horizon.
type PGXminBlocker struct {
	Kind        string  `json:"kind"` // "backend" | "prepared" | "slot" | "standby"
	ID          string  `json:"id"`
	User        string  `json:"user,omitempty"`
	AppName     string  `json:"appName,omitempty"`
	State       string  `json:"state,omitempty"`
	XminAge     int64   `json:"xminAge"`
	DurationSec float64 `json:"durationSec,omitempty"`
	Detail      string  `json:"detail,omitempty"`
	ActionHint  string  `json:"actionHint"`
	FixSQL      string  `json:"fixSql,omitempty"`
}

// PGTableBloatRow reports statistical bloat, XID age, and sanitized maintenance statements for one table.
type PGTableBloatRow struct {
	Relation       string  `json:"relation"`
	XidAge         int64   `json:"xidAge"`
	MxidAge        int64   `json:"mxidAge"`
	LiveTuples     int64   `json:"liveTuples"`
	DeadTuples     int64   `json:"deadTuples"`
	DeadRatioPct   float64 `json:"deadRatioPct"`
	HeapBytes      int64   `json:"heapBytes"`
	ToastBytes     int64   `json:"toastBytes"`
	IndexBytes     int64   `json:"indexBytes"`
	EstBloatBytes  int64   `json:"estBloatBytes"`
	LastAutovacuum string  `json:"lastAutovacuum,omitempty"`
	LastVacuum     string  `json:"lastVacuum,omitempty"`
	AutovacCount   int64   `json:"autovacCount"`
	VacuumSQL      string  `json:"vacuumSql"`
	FreezeSQL      string  `json:"freezeSql"`
	RepackCommand  string  `json:"repackCommand"`
}

// PGProgressRow reports live progress from pg_stat_progress_vacuum / pg_stat_progress_create_index.
type PGProgressRow struct {
	Kind        string  `json:"kind"` // "vacuum" | "create_index"
	PID         int64   `json:"pid"`
	Relation    string  `json:"relation"`
	Phase       string  `json:"phase"`
	DoneBlocks  int64   `json:"doneBlocks"`
	TotalBlocks int64   `json:"totalBlocks"`
	ProgressPct float64 `json:"progressPct"`
	Extra       string  `json:"extra,omitempty"`
}

// PGStorageReport summarizes database XID wraparound risk, xmin horizon blockers, bloat, and active workers.
type PGStorageReport struct {
	Database              string            `json:"database"`
	ServerVersion         string            `json:"serverVersion"`
	XidAge                int64             `json:"xidAge"`
	MxidAge               int64             `json:"mxidAge"`
	AutovacFreezeMaxAge   int64             `json:"autovacFreezeMaxAge"`
	FreezeMaxPct          float64           `json:"freezeMaxPct"`
	HardLimitPct          float64           `json:"hardLimitPct"`
	XidLevel              string            `json:"xidLevel"` // "ok" | "warn" | "danger"
	TotalDeadTuples       int64             `json:"totalDeadTuples"`
	TotalEstBloatBytes    int64             `json:"totalEstBloatBytes"`
	ActiveAutovacuum      int               `json:"activeAutovacuum"`
	AutovacuumMaxWorkers  int               `json:"autovacuumMaxWorkers"`
	XminBlockers          []PGXminBlocker   `json:"xminBlockers"`
	Tables                []PGTableBloatRow `json:"tables"`
	Progress              []PGProgressRow   `json:"progress"`
	EstimateNote          string            `json:"estimateNote"`
	Degraded              bool              `json:"degraded,omitempty"`
	Warnings              []string          `json:"warnings,omitempty"`
	FixSQL                string            `json:"fixSql,omitempty"`
}

const pgHardXidLimit = 2_147_483_647.0

// CollectPGStorageReport gathers XID wraparound health, 4 xmin horizon blockers, Top-20 table bloat, and live vacuum progress.
func CollectPGStorageReport(ctx context.Context, drv driver.DBDriver, schema string) (*PGStorageReport, error) {
	if strings.TrimSpace(schema) != "" {
		schema = driver.PostgresNamespace(schema)
	}
	db := drv.RawDB()
	info, _ := drv.ServerInfo(ctx)
	dbName := drv.Profile().Database
	if dbName == "" {
		dbName = "postgres"
	}
	rep := &PGStorageReport{
		Database:             dbName,
		ServerVersion:        info.Version,
		AutovacFreezeMaxAge:  200_000_000,
		AutovacuumMaxWorkers: 3,
		XidLevel:             "ok",
		XminBlockers:         []PGXminBlocker{},
		Tables:               []PGTableBloatRow{},
		Progress:             []PGProgressRow{},
		EstimateNote:         i18n.T(ctx, "dba.pg_bloat_est_note"),
	}

	var freezeStr, maxWorkersStr string
	_ = db.QueryRowContext(ctx, "SELECT current_setting('autovacuum_freeze_max_age')").Scan(&freezeStr)
	if v, err := strconv.ParseInt(strings.TrimSpace(freezeStr), 10, 64); err == nil && v > 0 {
		rep.AutovacFreezeMaxAge = v
	}
	_ = db.QueryRowContext(ctx, "SELECT current_setting('autovacuum_max_workers')").Scan(&maxWorkersStr)
	if v, err := strconv.Atoi(strings.TrimSpace(maxWorkersStr)); err == nil && v > 0 {
		rep.AutovacuumMaxWorkers = v
	}

	// Database XID age & MXID age
	_ = db.QueryRowContext(ctx, `
		SELECT COALESCE(age(datfrozenxid), 0), COALESCE(mxid_age(datminmxid), 0)
		FROM pg_catalog.pg_database
		WHERE datname = current_database()
	`).Scan(&rep.XidAge, &rep.MxidAge)

	if rep.AutovacFreezeMaxAge > 0 {
		rep.FreezeMaxPct = math.Round((float64(rep.XidAge)/float64(rep.AutovacFreezeMaxAge))*10000) / 100
	}
	rep.HardLimitPct = math.Round((float64(rep.XidAge)/pgHardXidLimit)*10000) / 100
	switch {
	case rep.HardLimitPct >= 75:
		rep.XidLevel = "danger"
	case rep.HardLimitPct >= 50 || rep.FreezeMaxPct >= 100:
		rep.XidLevel = "warn"
	default:
		rep.XidLevel = "ok"
	}

	// Active autovacuum worker count & total dead tuples
	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pg_catalog.pg_stat_activity WHERE backend_type = 'autovacuum worker'
	`).Scan(&rep.ActiveAutovacuum)
	_ = db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(n_dead_tup), 0) FROM pg_catalog.pg_stat_user_tables
	`).Scan(&rep.TotalDeadTuples)

	// Collect all 4 xmin horizon blocker classes safely.
	rep.XminBlockers = collectPGXminBlockers(ctx, db)

	// Top 20 tables by XID age & dead tuples: select Top 20 OIDs BEFORE invoking pg_relation_size/pg_indexes_size (60k-table friendly).
	host := drv.Profile().Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := drv.Profile().Port
	if port <= 0 {
		port = 5432
	}
	user := drv.Profile().User
	if user == "" {
		user = "postgres"
	}
	rows, err := db.QueryContext(ctx, `
		WITH cand AS (
			SELECT
				c.oid,
				n.nspname || '.' || c.relname AS rel_label,
				age(c.relfrozenxid)::bigint AS xid_age,
				mxid_age(c.relminmxid)::bigint AS mxid_age,
				GREATEST(c.reltuples, 0)::double precision AS rel_tuples,
				GREATEST(c.relpages, 0)::bigint AS rel_pages,
				c.reltoastrelid,
				s.n_live_tup,
				s.n_dead_tup,
				COALESCE(to_char(s.last_autovacuum, 'YYYY-MM-DD HH24:MI:SS'), '') AS last_autovac,
				COALESCE(to_char(s.last_vacuum, 'YYYY-MM-DD HH24:MI:SS'), '') AS last_vac,
				COALESCE(s.autovacuum_count, 0) AS autovac_cnt
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_stat_user_tables s ON s.relid = c.oid
			WHERE c.relkind IN ('r', 'm')
			  AND ($1 = '' OR n.nspname = $1)
			ORDER BY GREATEST(age(c.relfrozenxid)::bigint, 0) DESC, s.n_dead_tup DESC
			LIMIT 20
		)
		SELECT
			cand.rel_label,
			cand.xid_age,
			cand.mxid_age,
			cand.n_live_tup,
			cand.n_dead_tup,
			pg_catalog.pg_relation_size(cand.oid) AS heap_bytes,
			CASE WHEN cand.reltoastrelid <> 0 THEN pg_catalog.pg_relation_size(cand.reltoastrelid) ELSE 0 END AS toast_bytes,
			pg_catalog.pg_indexes_size(cand.oid) AS index_bytes,
			cand.rel_pages,
			cand.rel_tuples,
			COALESCE((SELECT SUM(st.avg_width) FROM pg_catalog.pg_stats st WHERE st.schemaname || '.' || st.tablename = cand.rel_label), 64) AS sum_avg_width,
			cand.last_autovac,
			cand.last_vac,
			cand.autovac_cnt
		FROM cand
		ORDER BY cand.n_dead_tup DESC, cand.xid_age DESC
	`, schema)
	if err != nil {
		rep.Degraded = true
		rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.pg_bloat_query_err", err))
		rep.FixSQL = fmt.Sprintf(`GRANT pg_read_all_stats TO "%s";`, user)
	} else {
		defer rows.Close()
		const blockSize = 8192.0
		const availPerPage = 8000.0 // block_size - page_header - margin
		for rows.Next() {
			var r PGTableBloatRow
			var relPages int64
			var relTuples float64
			var avgWidth float64
			if err := rows.Scan(
				&r.Relation, &r.XidAge, &r.MxidAge, &r.LiveTuples, &r.DeadTuples,
				&r.HeapBytes, &r.ToastBytes, &r.IndexBytes,
				&relPages, &relTuples, &avgWidth,
				&r.LastAutovacuum, &r.LastVacuum, &r.AutovacCount,
			); err != nil {
				continue
			}
			totalTup := r.LiveTuples + r.DeadTuples
			if totalTup > 0 {
				r.DeadRatioPct = math.Round((float64(r.DeadTuples)/float64(totalTup))*10000) / 100
			}
			// Statistical bloat approximation per docs/dba/11-postgresql.md §1.2.
			if relPages > 0 && relTuples > 0 {
				rowBytes := 24.0 + math.Max(16.0, avgWidth) + 8.0
				expectedPages := math.Ceil((relTuples * rowBytes) / availPerPage)
				if float64(relPages) > expectedPages {
					r.EstBloatBytes = int64((float64(relPages) - expectedPages) * blockSize)
				}
			}
			rep.TotalEstBloatBytes += r.EstBloatBytes

			qRel := quotePGQualified(r.Relation)
			r.VacuumSQL = fmt.Sprintf("VACUUM (VERBOSE, ANALYZE) %s;", qRel)
			r.FreezeSQL = fmt.Sprintf("VACUUM (FREEZE) %s;", qRel)
			// Sanitized external pg_repack command (--no-password / .pgpass, never inline password).
			r.RepackCommand = fmt.Sprintf(`pg_repack -h %s -p %d -U %s -d %s --table %s --no-password`, host, port, user, dbName, r.Relation)
			rep.Tables = append(rep.Tables, r)
		}
	}

	if prog, perr := CollectPGVacuumProgress(ctx, drv); perr == nil {
		rep.Progress = prog
	}
	return rep, nil
}

func collectPGXminBlockers(ctx context.Context, db *sql.DB) []PGXminBlocker {
	var all []PGXminBlocker

	// 1) Long transactions / idle in transaction holding backend_xmin
	if rows, err := db.QueryContext(ctx, `
		SELECT
			pid::text,
			COALESCE(usename, ''),
			COALESCE(application_name, ''),
			COALESCE(state, ''),
			age(backend_xmin)::bigint,
			COALESCE(EXTRACT(EPOCH FROM (now() - xact_start)), 0),
			COALESCE(LEFT(query, 240), '')
		FROM pg_catalog.pg_stat_activity
		WHERE backend_xmin IS NOT NULL AND pid <> pg_backend_pid()
		ORDER BY age(backend_xmin) DESC
		LIMIT 20
	`); err == nil {
		for rows.Next() {
			var b PGXminBlocker
			b.Kind = "backend"
			if rows.Scan(&b.ID, &b.User, &b.AppName, &b.State, &b.XminAge, &b.DurationSec, &b.Detail) == nil {
				b.ActionHint = i18n.T(ctx, "dba.pg_xmin_hint_backend")
				b.FixSQL = fmt.Sprintf("SELECT pg_terminate_backend(%s);", b.ID)
				all = append(all, b)
			}
		}
		rows.Close()
	}

	// 2) Prepared transactions (2PC)
	if rows, err := db.QueryContext(ctx, `
		SELECT
			gid,
			COALESCE(owner, ''),
			COALESCE(database, ''),
			age(transaction)::bigint,
			COALESCE(EXTRACT(EPOCH FROM (now() - prepared)), 0)
		FROM pg_catalog.pg_prepared_xacts
		ORDER BY age(transaction) DESC
		LIMIT 20
	`); err == nil {
		for rows.Next() {
			var b PGXminBlocker
			var dbName string
			b.Kind = "prepared"
			if rows.Scan(&b.ID, &b.User, &dbName, &b.XminAge, &b.DurationSec) == nil {
				b.Detail = "database=" + dbName
				b.ActionHint = i18n.T(ctx, "dba.pg_xmin_hint_prepared")
				b.FixSQL = fmt.Sprintf("ROLLBACK PREPARED '%s';", strings.ReplaceAll(b.ID, "'", "''"))
				all = append(all, b)
			}
		}
		rows.Close()
	}

	// 3) Replication slots with xmin or catalog_xmin
	if rows, err := db.QueryContext(ctx, `
		SELECT
			slot_name,
			COALESCE(slot_type, ''),
			active::text,
			GREATEST(COALESCE(age(xmin)::bigint, 0), COALESCE(age(catalog_xmin)::bigint, 0)) AS x_age
		FROM pg_catalog.pg_replication_slots
		WHERE xmin IS NOT NULL OR catalog_xmin IS NOT NULL
		ORDER BY x_age DESC
		LIMIT 20
	`); err == nil {
		for rows.Next() {
			var b PGXminBlocker
			var activeStr string
			b.Kind = "slot"
			if rows.Scan(&b.ID, &b.AppName, &activeStr, &b.XminAge) == nil {
				b.State = "active=" + activeStr
				b.ActionHint = i18n.T(ctx, "dba.pg_xmin_hint_slot")
				b.FixSQL = fmt.Sprintf("SELECT pg_drop_replication_slot('%s');", strings.ReplaceAll(b.ID, "'", "''"))
				all = append(all, b)
			}
		}
		rows.Close()
	}

	// 4) Standby hot_standby_feedback backend_xmin
	if rows, err := db.QueryContext(ctx, `
		SELECT
			COALESCE(application_name, 'standby'),
			COALESCE(usename, ''),
			COALESCE(state, ''),
			age(backend_xmin)::bigint,
			COALESCE(client_addr::text, '')
		FROM pg_catalog.pg_stat_replication
		WHERE backend_xmin IS NOT NULL
		ORDER BY age(backend_xmin) DESC
		LIMIT 20
	`); err == nil {
		for rows.Next() {
			var b PGXminBlocker
			b.Kind = "standby"
			if rows.Scan(&b.ID, &b.User, &b.State, &b.XminAge, &b.Detail) == nil {
				b.ActionHint = i18n.T(ctx, "dba.pg_xmin_hint_standby")
				all = append(all, b)
			}
		}
		rows.Close()
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].XminAge > all[j].XminAge
	})
	return all
}

// CollectPGVacuumProgress inspects pg_stat_progress_vacuum and pg_stat_progress_create_index safely (PG 12–17+).
func CollectPGVacuumProgress(ctx context.Context, drv driver.DBDriver) ([]PGProgressRow, error) {
	if drv.Dialect() != driver.DialectPostgres {
		return nil, driver.ErrNotSupported{Feature: driver.FeatStorageBloat, Reason: i18n.T(ctx, "dba.pg_vac_prog_engine"), Locale: i18n.FromContext(ctx)}
	}
	db := drv.RawDB()
	out := []PGProgressRow{}

	if rows, err := db.QueryContext(ctx, `
		SELECT
			pid,
			CASE
				WHEN datname = current_database() THEN COALESCE(relid::regclass::text, '')
				WHEN COALESCE(datname, '') <> '' AND relid IS NOT NULL THEN datname || '.oid#' || relid::text
				ELSE COALESCE(relid::text, '')
			END,
			COALESCE(phase, ''),
			COALESCE(heap_blks_scanned, 0),
			COALESCE(heap_blks_total, 0),
			COALESCE(index_vacuum_count, 0)
		FROM pg_catalog.pg_stat_progress_vacuum
	`); err == nil {
		for rows.Next() {
			var r PGProgressRow
			var idxVac int64
			r.Kind = "vacuum"
			if rows.Scan(&r.PID, &r.Relation, &r.Phase, &r.DoneBlocks, &r.TotalBlocks, &idxVac) == nil {
				if r.TotalBlocks > 0 {
					r.ProgressPct = math.Round((float64(r.DoneBlocks)/float64(r.TotalBlocks))*10000) / 100
				}
				r.Extra = i18n.T(ctx, "dba.pg_vac_idx_cycles", idxVac)
				out = append(out, r)
			}
		}
		rows.Close()
	}

	if rows, err := db.QueryContext(ctx, `
		SELECT
			pid,
			CASE
				WHEN datname = current_database() THEN COALESCE(relid::regclass::text, '')
				WHEN COALESCE(datname, '') <> '' AND relid IS NOT NULL THEN datname || '.oid#' || relid::text
				ELSE COALESCE(relid::text, '')
			END,
			COALESCE(phase, ''),
			COALESCE(blocks_done, 0),
			COALESCE(blocks_total, 0)
		FROM pg_catalog.pg_stat_progress_create_index
	`); err == nil {
		for rows.Next() {
			var r PGProgressRow
			r.Kind = "create_index"
			if rows.Scan(&r.PID, &r.Relation, &r.Phase, &r.DoneBlocks, &r.TotalBlocks) == nil {
				if r.TotalBlocks > 0 {
					r.ProgressPct = math.Round((float64(r.DoneBlocks)/float64(r.TotalBlocks))*10000) / 100
				}
				out = append(out, r)
			}
		}
		rows.Close()
	}
	return out, nil
}

// ---------- PostgreSQL Replication & Slots (D18) ----------

// PGReplicationSlot represents one physical or logical slot in pg_replication_slots.
type PGReplicationSlot struct {
	SlotName         string `json:"slotName"`
	Plugin           string `json:"plugin,omitempty"`
	SlotType         string `json:"slotType"`
	Database         string `json:"database,omitempty"`
	Active           bool   `json:"active"`
	WalStatus        string `json:"walStatus,omitempty"`
	SafeWalSize      *int64 `json:"safeWalSize,omitempty"`
	RetainedWalBytes int64  `json:"retainedWalBytes"`
	XminAge          int64  `json:"xminAge,omitempty"`
	Zombie           bool   `json:"zombie"` // active == false && retainedWalBytes > 1 GB
}

// PGStandbyReplica models one downstream streaming replica row in pg_stat_replication.
type PGStandbyReplica struct {
	PID             int64  `json:"pid"`
	User            string `json:"user"`
	ApplicationName string `json:"applicationName"`
	ClientAddr      string `json:"clientAddr"`
	State           string `json:"state"`
	SyncState       string `json:"syncState"`
	ReplayLagBytes  int64  `json:"replayLagBytes"`
	WriteLag        string `json:"writeLag,omitempty"`
	FlushLag        string `json:"flushLag,omitempty"`
	ReplayLag       string `json:"replayLag,omitempty"`
}

// PGReplInfo bundles PostgreSQL replication slots (with zombie slots pinned first) and standby streaming status.
type PGReplInfo struct {
	InRecovery bool                `json:"inRecovery"`
	CurrentLSN string              `json:"currentLsn,omitempty"`
	Slots      []PGReplicationSlot `json:"slots"`
	Standbys   []PGStandbyReplica  `json:"standbys"`
}

// CollectPGReplication inspects pg_replication_slots (primary/standby LSN safe) and pg_stat_replication.
func CollectPGReplication(ctx context.Context, drv driver.DBDriver) (*ReplicationReport, error) {
	db := drv.RawDB()
	rep := &ReplicationReport{
		ConnID: drv.Profile().ID,
		Engine: drv.Dialect(),
		Role:   "primary",
		Postgres: &PGReplInfo{
			Slots:    []PGReplicationSlot{},
			Standbys: []PGStandbyReplica{},
		},
	}

	var inRecovery bool
	var currentLSN string
	_ = db.QueryRowContext(ctx, "SELECT pg_catalog.pg_is_in_recovery()").Scan(&inRecovery)
	rep.Postgres.InRecovery = inRecovery
	if inRecovery {
		rep.Role = "replica"
		_ = db.QueryRowContext(ctx, "SELECT COALESCE(pg_catalog.pg_last_wal_receive_lsn()::text, '')").Scan(&currentLSN)
	} else {
		_ = db.QueryRowContext(ctx, "SELECT COALESCE(pg_catalog.pg_current_wal_lsn()::text, '')").Scan(&currentLSN)
	}
	rep.Postgres.CurrentLSN = currentLSN

	// Use pg_last_wal_receive_lsn on replica so pg_current_wal_lsn never throws an error on standby connections.
	lsnExpr := "pg_catalog.pg_current_wal_lsn()"
	if inRecovery {
		lsnExpr = "pg_catalog.pg_last_wal_receive_lsn()"
	}

	slotSQL13 := fmt.Sprintf(`
		SELECT
			slot_name,
			COALESCE(plugin, ''),
			COALESCE(slot_type, ''),
			COALESCE(database, ''),
			active,
			COALESCE(wal_status, ''),
			safe_wal_size,
			COALESCE(pg_catalog.pg_wal_lsn_diff(%s, restart_lsn)::bigint, 0),
			GREATEST(COALESCE(age(xmin)::bigint, 0), COALESCE(age(catalog_xmin)::bigint, 0))
		FROM pg_catalog.pg_replication_slots
	`, lsnExpr)
	sRows, err := db.QueryContext(ctx, slotSQL13)
	if err != nil {
		// PG 12 fallback without wal_status/safe_wal_size
		slotSQL12 := fmt.Sprintf(`
			SELECT
				slot_name,
				COALESCE(plugin, ''),
				COALESCE(slot_type, ''),
				COALESCE(database, ''),
				active,
				'' AS wal_status,
				NULL::bigint AS safe_wal_size,
				COALESCE(pg_catalog.pg_wal_lsn_diff(%s, restart_lsn)::bigint, 0),
				GREATEST(COALESCE(age(xmin)::bigint, 0), COALESCE(age(catalog_xmin)::bigint, 0))
			FROM pg_catalog.pg_replication_slots
		`, lsnExpr)
		sRows, err = db.QueryContext(ctx, slotSQL12)
	}
	if err != nil {
		rep.Degraded = true
		rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.pg_slots_err", err))
		rep.FixSQL = fmt.Sprintf(`GRANT pg_read_all_stats TO "%s";`, drv.Profile().User)
	} else {
		const oneGB = int64(1) << 30
		for sRows.Next() {
			var sl PGReplicationSlot
			var safeWal sql.NullInt64
			if sRows.Scan(&sl.SlotName, &sl.Plugin, &sl.SlotType, &sl.Database, &sl.Active, &sl.WalStatus, &safeWal, &sl.RetainedWalBytes, &sl.XminAge) == nil {
				if safeWal.Valid {
					v := safeWal.Int64
					sl.SafeWalSize = &v
				}
				if !sl.Active && sl.RetainedWalBytes > oneGB {
					sl.Zombie = true
				}
				rep.Postgres.Slots = append(rep.Postgres.Slots, sl)
			}
		}
		sRows.Close()
		// Pin zombie slots (>1GB retained & inactive) at the top, then sort by retained WAL descending.
		sort.SliceStable(rep.Postgres.Slots, func(i, j int) bool {
			if rep.Postgres.Slots[i].Zombie != rep.Postgres.Slots[j].Zombie {
				return rep.Postgres.Slots[i].Zombie
			}
			return rep.Postgres.Slots[i].RetainedWalBytes > rep.Postgres.Slots[j].RetainedWalBytes
		})
	}

	if stRows, stErr := db.QueryContext(ctx, `
		SELECT
			pid,
			COALESCE(usename, ''),
			COALESCE(application_name, ''),
			COALESCE(client_addr::text, 'local'),
			COALESCE(state, ''),
			COALESCE(sync_state, ''),
			COALESCE(pg_catalog.pg_wal_lsn_diff(sent_lsn, replay_lsn)::bigint, 0),
			COALESCE(write_lag::text, ''),
			COALESCE(flush_lag::text, ''),
			COALESCE(replay_lag::text, '')
		FROM pg_catalog.pg_stat_replication
		ORDER BY application_name ASC
	`); stErr == nil {
		for stRows.Next() {
			var sb PGStandbyReplica
			if stRows.Scan(&sb.PID, &sb.User, &sb.ApplicationName, &sb.ClientAddr, &sb.State, &sb.SyncState, &sb.ReplayLagBytes, &sb.WriteLag, &sb.FlushLag, &sb.ReplayLag) == nil {
				rep.Postgres.Standbys = append(rep.Postgres.Standbys, sb)
			}
		}
		stRows.Close()
	}
	return rep, nil
}

// PlanDropPGReplicationSlot constructs a destructive confirmation-gated ChangePlan to drop a zombie slot (English locale).
func PlanDropPGReplicationSlot(drv driver.DBDriver, slotName string) (*ChangePlan, error) {
	return PlanDropPGReplicationSlotWithLocale(drv, slotName, i18n.LocaleEN)
}

// PlanDropPGReplicationSlotWithLocale constructs a destructive confirmation-gated ChangePlan using loc.
func PlanDropPGReplicationSlotWithLocale(drv driver.DBDriver, slotName string, loc i18n.Locale) (*ChangePlan, error) {
	if drv.Dialect() != driver.DialectPostgres {
		return nil, driver.ErrNotSupported{Feature: driver.FeatInternalsRepl, Reason: i18n.TLocale(loc, "dba.pg_drop_slot_engine"), Locale: loc}
	}
	clean := strings.TrimSpace(slotName)
	if clean == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.pg_drop_slot_need_name"))
	}
	env := drv.Profile().Env
	stmt := fmt.Sprintf("SELECT pg_catalog.pg_drop_replication_slot('%s');", strings.ReplaceAll(clean, "'", "''"))
	return &ChangePlan{
		ConnID:       drv.Profile().ID,
		Kind:         "pg_drop_slot",
		Engine:       driver.DialectPostgres,
		Env:          env,
		Title:        i18n.TLocale(loc, "dba.pg_drop_slot_plan_title", clean),
		TargetObject: clean,
		Risk:         RiskDestructive,
		ConfirmMode:  ConfirmModeFor(env, RiskDestructive),
		Warnings: []string{
			i18n.TLocale(loc, "dba.pg_drop_slot_warn"),
		},
		Steps: []PlanStep{{
			Index:     1,
			Title:     i18n.TLocale(loc, "dba.pg_drop_slot_step", clean),
			Statement: stmt,
			Lock:      LockNone,
		}},
	}, nil
}

// ---------- PostgreSQL Privilege Matrix & HBA Rules (D19) ----------

// CollectPGPrivileges audits pg_roles, role membership, schema public ACLs, and pg_hba_file_rules.
func CollectPGPrivileges(ctx context.Context, drv driver.DBDriver) (*PrivilegeMatrix, error) {
	db := drv.RawDB()
	mat := &PrivilegeMatrix{
		ConnID:   drv.Profile().ID,
		Engine:   drv.Dialect(),
		Accounts: []PrivilegeAccount{},
		Risks:    []PrivilegeRiskItem{},
	}

	membersOf := map[string][]string{}
	if mRows, merr := db.QueryContext(ctx, `
		SELECT m.rolname, r.rolname
		FROM pg_catalog.pg_auth_members am
		JOIN pg_catalog.pg_roles r ON r.oid = am.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = am.member
	`); merr == nil {
		for mRows.Next() {
			var member, role string
			if mRows.Scan(&member, &role) == nil {
				membersOf[member] = append(membersOf[member], role)
			}
		}
		mRows.Close()
	}

	rows, err := db.QueryContext(ctx, `
		SELECT
			rolname,
			rolsuper,
			rolcreaterole,
			rolcreatedb,
			rolcanlogin,
			rolreplication,
			rolbypassrls
		FROM pg_catalog.pg_roles
		WHERE rolname NOT LIKE 'pg\_%' ESCAPE '\'
		ORDER BY rolsuper DESC, rolcanlogin DESC, rolname ASC
		LIMIT 300
	`)
	if err != nil {
		mat.Degraded = true
		mat.Warnings = append(mat.Warnings, i18n.T(ctx, "dba.pg_roles_err", err))
		return mat, nil
	}
	defer rows.Close()

	superuserCount := 0
	for rows.Next() {
		var name string
		var super, createRole, createDB, canLogin, repl, bypassRLS bool
		if err := rows.Scan(&name, &super, &createRole, &createDB, &canLogin, &repl, &bypassRLS); err != nil {
			continue
		}
		if super {
			superuserCount++
		}
		var tags []string
		if super {
			tags = append(tags, "SUPERUSER")
		}
		if canLogin {
			tags = append(tags, "LOGIN")
		} else {
			tags = append(tags, "NOLOGIN")
		}
		if createRole {
			tags = append(tags, "CREATEROLE")
		}
		if createDB {
			tags = append(tags, "CREATEDB")
		}
		if repl {
			tags = append(tags, "REPLICATION")
		}
		if bypassRLS {
			tags = append(tags, "BYPASSRLS")
		}
		var accRisks []string
		if bypassRLS && !super {
			accRisks = append(accRisks, i18n.T(ctx, "dba.pg_priv_bypassrls_tag"))
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "high",
				Subject:  name,
				Title:    i18n.T(ctx, "dba.pg_priv_bypassrls_title", name),
				Detail:   i18n.T(ctx, "dba.pg_priv_bypassrls_detail"),
				FixSQL:   fmt.Sprintf(`ALTER ROLE "%s" NOBYPASSRLS;`, name),
			})
		}

		mat.Accounts = append(mat.Accounts, PrivilegeAccount{
			Name:         name,
			SuperOrAdmin: super,
			CanLogin:     canLogin,
			Replication:  repl,
			BypassRLS:    bypassRLS,
			MemberOf:     membersOf[name],
			Summary:      strings.Join(tags, " · "),
			Risks:        accRisks,
		})
	}

	if superuserCount > 2 {
		mat.Risks = append(mat.Risks, PrivilegeRiskItem{
			Severity: "warn",
			Subject:  "pg_roles",
			Title:    i18n.T(ctx, "dba.pg_priv_super_count_title", superuserCount),
			Detail:   i18n.T(ctx, "dba.pg_priv_super_count_detail"),
		})
	}

	// Check PUBLIC CREATE privilege on schema public (legacy PG <15 default).
	var publicCanCreate bool
	if err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_catalog.pg_namespace n,
			     LATERAL pg_catalog.aclexplode(COALESCE(n.nspacl, pg_catalog.acldefault('n', n.nspowner))) a
			WHERE n.nspname = 'public' AND a.grantee = 0 AND a.privilege_type = 'CREATE'
		)
	`).Scan(&publicCanCreate); err == nil && publicCanCreate {
		mat.Risks = append(mat.Risks, PrivilegeRiskItem{
			Severity: "warn",
			Subject:  "SCHEMA public",
			Title:    i18n.T(ctx, "dba.pg_priv_public_create_title"),
			Detail:   i18n.T(ctx, "dba.pg_priv_public_create_detail"),
			FixSQL:   "REVOKE CREATE ON SCHEMA public FROM PUBLIC;",
		})
	}

	// Check pg_hba_file_rules (requires superuser or pg_read_all_settings; degrade cleanly).
	hbaRows, hbaErr := db.QueryContext(ctx, `
		SELECT
			COALESCE(line_number, 0),
			COALESCE(type, ''),
			COALESCE(array_to_string(database, ','), ''),
			COALESCE(array_to_string(user_name, ','), ''),
			COALESCE(address, ''),
			COALESCE(auth_method, ''),
			COALESCE(error, '')
		FROM pg_catalog.pg_hba_file_rules
		LIMIT 100
	`)
	if hbaErr != nil {
		mat.Degraded = true
		mat.Warnings = append(mat.Warnings, i18n.T(ctx, "dba.pg_priv_hba_err", hbaErr))
		mat.FixSQL = fmt.Sprintf(`GRANT pg_read_all_settings TO "%s";`, drv.Profile().User)
	} else {
		defer hbaRows.Close()
		for hbaRows.Next() {
			var lineNo int
			var rType, dbs, users, addr, auth, rErr string
			if hbaRows.Scan(&lineNo, &rType, &dbs, &users, &addr, &auth, &rErr) == nil {
				rule := PGHSBARule{
					LineNumber: lineNo,
					Type:       rType,
					Database:   strings.Split(dbs, ","),
					UserName:   strings.Split(users, ","),
					Address:    addr,
					AuthMethod: auth,
					Error:      rErr,
				}
				mat.HBARules = append(mat.HBARules, rule)
				if strings.EqualFold(auth, "trust") && (rType == "host" || rType == "hostssl" || rType == "hostnossl") {
					mat.Risks = append(mat.Risks, PrivilegeRiskItem{
						Severity: "high",
						Subject:  fmt.Sprintf("pg_hba line %d (%s)", lineNo, addr),
						Title:    i18n.T(ctx, "dba.pg_priv_hba_trust_title", lineNo),
						Detail:   i18n.T(ctx, "dba.pg_priv_hba_trust_detail", addr, users),
					})
				}
			}
		}
	}

	return mat, nil
}

func quotePGQualified(rel string) string {
	parts := strings.SplitN(rel, ".", 2)
	q := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	if len(parts) == 2 {
		return q(parts[0]) + "." + q(parts[1])
	}
	return q(rel)
}
