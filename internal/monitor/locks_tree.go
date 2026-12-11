package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// LockEdge describes a blocking relationship between two active sessions.
type LockEdge struct {
	WaiterPID   int64   `json:"waiterPid"`
	BlockerPID  int64   `json:"blockerPid"`
	LockKind    string  `json:"lockKind"` // "ROW" | "GAP" | "MDL" | "RELATION" | "LOCK"
	LockMode    string  `json:"lockMode"`
	LockObject  string  `json:"lockObject"`
	WaitSec     float64 `json:"waitSec"`
}

// LockTreeNode represents one session inside a hierarchical blocking tree (rooted at Root Blocker).
type LockTreeNode struct {
	Session      SessionInfo    `json:"session"`
	IsRoot       bool           `json:"isRoot,omitempty"`
	Depth        int            `json:"depth"`
	BlockedByPID int64          `json:"blockedByPid,omitempty"`
	LockKind     string         `json:"lockKind,omitempty"`
	LockMode     string         `json:"lockMode,omitempty"`
	LockObject   string         `json:"lockObject,omitempty"`
	WaitSec      float64        `json:"waitSec,omitempty"`
	BlockedCount int            `json:"blockedCount"` // total transitive downstream blocked waiters
	MaxWaitSec   float64        `json:"maxWaitSec"`
	FoldedCount  int            `json:"foldedCount,omitempty"` // len(Children) - 5 when > 5
	Children     []LockTreeNode `json:"children,omitempty"`
}

// LockGraph bundles hierarchical blocking trees and degradation diagnostics for Monitor v2.
type LockGraph struct {
	ConnID        string         `json:"connId"`
	Engine        driver.Dialect `json:"engine"`
	TotalWaiters  int            `json:"totalWaiters"`
	TotalRoots    int            `json:"totalRoots"`
	CycleDetected bool           `json:"cycleDetected,omitempty"`
	Degraded      bool           `json:"degraded,omitempty"`
	Warnings      []string       `json:"warnings,omitempty"`
	FixSQL        string         `json:"fixSql,omitempty"`
	Roots         []LockTreeNode `json:"roots"`
}

// CollectLockGraph inspects active sessions and cascading lock blocking trees read-only.
func CollectLockGraph(ctx context.Context, drv driver.DBDriver) (*LockGraph, error) {
	graph := &LockGraph{
		ConnID: drv.Profile().ID,
		Engine: drv.Dialect(),
		Roots:  []LockTreeNode{},
	}

	switch drv.Dialect() {
	case driver.DialectSQLite:
		graph.Warnings = []string{i18n.T(ctx, "monitor.locks_sqlite_notice")}
		return graph, nil

	case driver.DialectMongoDB:
		graph.Warnings = []string{i18n.T(ctx, "monitor.locks_mongo_notice")}
		return graph, nil

	case driver.DialectRedis:
		graph.Warnings = []string{i18n.T(ctx, "monitor.locks_redis_notice")}
		return graph, nil

	case driver.DialectMySQL, driver.DialectMariaDB:
		return collectMySQLLockGraph(ctx, drv)

	case driver.DialectPostgres:
		return collectPostgresLockGraph(ctx, drv)

	default:
		return nil, fmt.Errorf("unsupported dialect %q", drv.Dialect())
	}
}

func collectMySQLLockGraph(ctx context.Context, drv driver.DBDriver) (*LockGraph, error) {
	graph := &LockGraph{
		ConnID: drv.Profile().ID,
		Engine: drv.Dialect(),
		Roots:  []LockTreeNode{},
	}
	snap, err := collectMySQL(ctx, drv)
	if err != nil {
		return nil, err
	}
	sessMap := make(map[int64]SessionInfo, len(snap.Sessions))
	for _, s := range snap.Sessions {
		sessMap[s.ID] = s
	}

	db := drv.RawDB()
	var edges []LockEdge
	edgeSeen := map[string]bool{}
	addEdge := func(e LockEdge) {
		if e.WaiterPID <= 0 || e.BlockerPID <= 0 || e.WaiterPID == e.BlockerPID {
			return
		}
		key := fmt.Sprintf("%d->%d:%s:%s", e.WaiterPID, e.BlockerPID, e.LockKind, e.LockObject)
		if edgeSeen[key] {
			return
		}
		edgeSeen[key] = true
		edges = append(edges, e)
	}

	// 1. MySQL 8.0+ performance_schema.data_lock_waits + data_locks + threads (rich gap / next-key / insert-intention detail)
	psRows, psErr := db.QueryContext(ctx, `
		SELECT
			req_t.PROCESSLIST_ID AS waiter_pid,
			blk_t.PROCESSLIST_ID AS blocker_pid,
			COALESCE(req_l.LOCK_TYPE, 'RECORD') AS lock_type,
			COALESCE(req_l.LOCK_MODE, 'X') AS lock_mode,
			CONCAT(COALESCE(req_l.OBJECT_SCHEMA,''), '.', COALESCE(req_l.OBJECT_NAME,'')) AS lock_obj,
			COALESCE(req_t.PROCESSLIST_TIME, 0) AS wait_sec
		FROM performance_schema.data_lock_waits w
		JOIN performance_schema.data_locks req_l ON req_l.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID
		JOIN performance_schema.threads req_t ON req_t.THREAD_ID = w.REQUESTING_THREAD_ID
		JOIN performance_schema.threads blk_t ON blk_t.THREAD_ID = w.BLOCKING_THREAD_ID
		WHERE req_t.PROCESSLIST_ID IS NOT NULL AND blk_t.PROCESSLIST_ID IS NOT NULL
		LIMIT 200
	`)
	if psErr == nil {
		for psRows.Next() {
			var e LockEdge
			var rawType string
			if psRows.Scan(&e.WaiterPID, &e.BlockerPID, &rawType, &e.LockMode, &e.LockObject, &e.WaitSec) == nil {
				e.LockKind = rawType
				if strings.Contains(strings.ToUpper(e.LockMode), "GAP") {
					e.LockKind = "GAP"
				}
				addEdge(e)
			}
		}
		psRows.Close()
	} else {
		// Fallback to sys.innodb_lock_waits or existing snap.Locks
		if len(snap.Locks) == 0 {
			graph.Degraded = true
			graph.Warnings = append(graph.Warnings, i18n.T(ctx, "monitor.locks_mysql_degraded"))
			graph.FixSQL = fmt.Sprintf("GRANT SELECT ON performance_schema.* TO '%s'@'%%'; GRANT SELECT ON sys.* TO '%s'@'%%';", drv.Profile().User, drv.Profile().User)
		}
	}

	// 2. Metadata lock waits + fallback edges collected by collectMySQL
	for _, lw := range snap.Locks {
		kind := "ROW"
		if strings.Contains(strings.ToUpper(lw.LockType), "MDL") || strings.Contains(strings.ToUpper(lw.LockType), "METADATA") {
			kind = "MDL"
		}
		addEdge(LockEdge{
			WaiterPID:  lw.WaiterPID,
			BlockerPID: lw.BlockerPID,
			LockKind:   kind,
			LockMode:   lw.LockType,
			LockObject: lw.LockObject,
			WaitSec:    lw.WaitSec,
		})
	}

	roots, cyc := BuildLockTree(sessMap, edges)
	graph.Roots = roots
	graph.CycleDetected = cyc
	graph.TotalRoots = len(roots)
	waiters := map[int64]bool{}
	for _, e := range edges {
		waiters[e.WaiterPID] = true
	}
	graph.TotalWaiters = len(waiters)
	return graph, nil
}

func collectPostgresLockGraph(ctx context.Context, drv driver.DBDriver) (*LockGraph, error) {
	graph := &LockGraph{
		ConnID: drv.Profile().ID,
		Engine: drv.Dialect(),
		Roots:  []LockTreeNode{},
	}
	db := drv.RawDB()

	rows, err := db.QueryContext(ctx, `
		WITH waiting AS (
			SELECT pid
			FROM pg_catalog.pg_stat_activity
			WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid()
		),
		blockers AS (
			SELECT DISTINCT unnest(pg_catalog.pg_blocking_pids(pid)) AS pid
			FROM waiting
		)
		SELECT
			a.pid,
			COALESCE(a.usename, ''),
			COALESCE(host(a.client_addr), 'local'),
			COALESCE(a.datname, ''),
			COALESCE(a.state, ''),
			COALESCE(a.wait_event_type || ':' || a.wait_event, ''),
			COALESCE(EXTRACT(EPOCH FROM (now() - a.query_start)), 0),
			COALESCE(EXTRACT(EPOCH FROM (now() - a.xact_start)), 0),
			COALESCE(LEFT(a.query, 1000), ''),
			pg_catalog.pg_blocking_pids(a.pid)::bigint[]
		FROM pg_catalog.pg_stat_activity a
		WHERE a.pid IN (SELECT pid FROM waiting UNION SELECT pid FROM blockers)
		LIMIT 300
	`)
	if err != nil {
		graph.Degraded = true
		graph.Warnings = append(graph.Warnings, i18n.T(ctx, "monitor.locks_pg_failed", err))
		graph.FixSQL = fmt.Sprintf(`GRANT pg_read_all_stats TO "%s";`, drv.Profile().User)
		return graph, nil
	}
	defer rows.Close()

	sessMap := map[int64]SessionInfo{}
	blockedByMap := map[int64][]int64{}
	for rows.Next() {
		var s SessionInfo
		var waitEv string
		var arrRaw string
		if err := rows.Scan(&s.ID, &s.User, &s.Host, &s.DB, &s.Command, &waitEv, &s.DurationSec, &s.TxAgeSec, &s.SQL, &arrRaw); err != nil {
			continue
		}
		if waitEv != "" {
			s.State = waitEv
		} else {
			s.State = s.Command
		}
		blockers := parsePGIntArray(arrRaw)
		s.BlockedBy = blockers
		sessMap[s.ID] = s
		if len(blockers) > 0 {
			blockedByMap[s.ID] = blockers
		}
	}

	// Enrich requested ungranted lock mode + relation name from pg_locks.
	type waitLockMeta struct {
		mode string
		obj  string
		kind string
	}
	waitMeta := map[int64]waitLockMeta{}
	if lRows, lErr := db.QueryContext(ctx, `
		SELECT
			l.pid,
			COALESCE(l.locktype, ''),
			COALESCE(l.mode, ''),
			CASE
				WHEN c.oid IS NOT NULL THEN n.nspname || '.' || c.relname
				WHEN d.datname IS NOT NULL AND l.relation IS NOT NULL THEN d.datname || '.oid#' || l.relation::text
				ELSE COALESCE(l.locktype, '')
			END
		FROM pg_catalog.pg_locks l
		LEFT JOIN pg_catalog.pg_database d ON d.oid = l.database
		LEFT JOIN pg_catalog.pg_class c ON c.oid = l.relation AND d.datname = current_database()
		LEFT JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE NOT l.granted
	`); lErr == nil {
		for lRows.Next() {
			var pid int64
			var lType, lMode, lObj string
			if lRows.Scan(&pid, &lType, &lMode, &lObj) == nil {
				waitMeta[pid] = waitLockMeta{
					kind: strings.ToUpper(lType),
					mode: lMode,
					obj:  lObj,
				}
			}
		}
		lRows.Close()
	}

	var edges []LockEdge
	for waiterPID, blockers := range blockedByMap {
		w := sessMap[waiterPID]
		m := waitMeta[waiterPID]
		if m.mode == "" {
			m.mode = "Lock"
			m.kind = "LOCK"
		}
		for _, blockerPID := range blockers {
			edges = append(edges, LockEdge{
				WaiterPID:  waiterPID,
				BlockerPID: blockerPID,
				LockKind:   m.kind,
				LockMode:   m.mode,
				LockObject: m.obj,
				WaitSec:    w.DurationSec,
			})
		}
	}

	roots, cyc := BuildLockTree(sessMap, edges)
	graph.Roots = roots
	graph.CycleDetected = cyc
	graph.TotalRoots = len(roots)
	graph.TotalWaiters = len(blockedByMap)
	return graph, nil
}

func parsePGIntArray(raw string) []int64 {
	trimmed := strings.Trim(strings.TrimSpace(raw), "{}")
	if trimmed == "" {
		return nil
	}
	var out []int64
	for _, part := range strings.Split(trimmed, ",") {
		var v int64
		if _, err := fmt.Sscanf(strings.TrimSpace(part), "%d", &v); err == nil && v > 0 {
			out = append(out, v)
		}
	}
	return out
}

// BuildLockTree constructs root-blocker trees with cycle protection and >5 child folding metadata.
func BuildLockTree(sessions map[int64]SessionInfo, edges []LockEdge) ([]LockTreeNode, bool) {
	if len(edges) == 0 {
		return []LockTreeNode{}, false
	}

	childrenByBlocker := map[int64][]LockEdge{}
	hasBlocker := map[int64]bool{}
	allIDs := map[int64]bool{}

	// Deduplicate edges per (waiter -> primary blocker) keeping first or longest edge per waiter->blocker pair,
	// while also keeping primary parent edge for clean tree rendering.
	seenPair := map[string]bool{}
	waiterPrimary := map[int64]bool{}
	for _, e := range edges {
		if e.WaiterPID == e.BlockerPID {
			continue
		}
		pair := fmt.Sprintf("%d->%d", e.BlockerPID, e.WaiterPID)
		if seenPair[pair] {
			continue
		}
		seenPair[pair] = true
		allIDs[e.WaiterPID] = true
		allIDs[e.BlockerPID] = true
		hasBlocker[e.WaiterPID] = true

		// Attach waiter to its first blocker so each waiter appears cleanly once in the cascade tree.
		if !waiterPrimary[e.WaiterPID] {
			waiterPrimary[e.WaiterPID] = true
			childrenByBlocker[e.BlockerPID] = append(childrenByBlocker[e.BlockerPID], e)
		}
	}

	var rootIDs []int64
	for id := range allIDs {
		if !hasBlocker[id] && len(childrenByBlocker[id]) > 0 {
			rootIDs = append(rootIDs, id)
		}
	}
	cycleDetected := false
	// If edges exist only inside a pure cycle with no unblocked root, break cycle deterministically at lowest PID.
	if len(rootIDs) == 0 && len(allIDs) > 0 {
		cycleDetected = true
		minID := int64(0)
		for id := range allIDs {
			if len(childrenByBlocker[id]) > 0 && (minID == 0 || id < minID) {
				minID = id
			}
		}
		if minID > 0 {
			rootIDs = append(rootIDs, minID)
		}
	}
	sort.Slice(rootIDs, func(i, j int) bool { return rootIDs[i] < rootIDs[j] })

	var buildSubtree func(pid int64, incoming *LockEdge, depth int, path map[int64]bool) LockTreeNode
	buildSubtree = func(pid int64, incoming *LockEdge, depth int, path map[int64]bool) LockTreeNode {
		s, ok := sessions[pid]
		if !ok {
			s = SessionInfo{ID: pid, Command: "unknown", State: "session not visible"}
		}
		node := LockTreeNode{
			Session: s,
			IsRoot:  depth == 0,
			Depth:   depth,
		}
		if incoming != nil {
			node.BlockedByPID = incoming.BlockerPID
			node.LockKind = incoming.LockKind
			node.LockMode = incoming.LockMode
			node.LockObject = incoming.LockObject
			node.WaitSec = incoming.WaitSec
			node.MaxWaitSec = incoming.WaitSec
		}

		path[pid] = true
		chEdges := childrenByBlocker[pid]
		sort.SliceStable(chEdges, func(i, j int) bool {
			return chEdges[i].WaitSec > chEdges[j].WaitSec
		})
		for _, e := range chEdges {
			if path[e.WaiterPID] {
				cycleDetected = true
				continue
			}
			childNode := buildSubtree(e.WaiterPID, &e, depth+1, path)
			node.BlockedCount += 1 + childNode.BlockedCount
			if childNode.MaxWaitSec > node.MaxWaitSec {
				node.MaxWaitSec = childNode.MaxWaitSec
			}
			node.Children = append(node.Children, childNode)
		}
		delete(path, pid)

		if len(node.Children) > 5 {
			node.FoldedCount = len(node.Children) - 5
		}
		return node
	}

	roots := make([]LockTreeNode, 0, len(rootIDs))
	for _, rID := range rootIDs {
		roots = append(roots, buildSubtree(rID, nil, 0, map[int64]bool{}))
	}
	sort.SliceStable(roots, func(i, j int) bool {
		if roots[i].BlockedCount != roots[j].BlockedCount {
			return roots[i].BlockedCount > roots[j].BlockedCount
		}
		return roots[i].MaxWaitSec > roots[j].MaxWaitSec
	})
	return roots, cycleDetected
}

func nullableString(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return ns.String
}
