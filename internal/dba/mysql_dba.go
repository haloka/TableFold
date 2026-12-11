package dba

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// ---------- InnoDB Deadlock Replay (D11) ----------

// DeadlockLockDesc represents one RECORD LOCKS or TABLE LOCK block held/waited by a transaction.
type DeadlockLockDesc struct {
	LockType  string `json:"lockType"` // "RECORD" | "TABLE"
	SpaceID   string `json:"spaceId,omitempty"`
	PageNo    string `json:"pageNo,omitempty"`
	NBits     string `json:"nBits,omitempty"`
	IndexName string `json:"indexName,omitempty"`
	Schema    string `json:"schema,omitempty"`
	Table     string `json:"table,omitempty"`
	Partition string `json:"partition,omitempty"`
	TrxID     string `json:"trxId,omitempty"`
	LockMode  string `json:"lockMode"`
	Raw       string `json:"raw"`
}

// DeadlockTx models one participating transaction in the InnoDB deadlock graph.
type DeadlockTx struct {
	Index        int                `json:"index"`
	TrxID        string             `json:"trxId"`
	ActiveSec    float64            `json:"activeSec"`
	Action       string             `json:"action,omitempty"`
	ThreadID     int64              `json:"threadId"`
	OSThread     string             `json:"osThread,omitempty"`
	QueryID      int64              `json:"queryId,omitempty"`
	Host         string             `json:"host,omitempty"`
	User         string             `json:"user,omitempty"`
	TablesInUse  int                `json:"tablesInUse,omitempty"`
	TablesLocked int                `json:"tablesLocked,omitempty"`
	LockStructs  int                `json:"lockStructs,omitempty"`
	RowLocks     int                `json:"rowLocks,omitempty"`
	UndoEntries  int                `json:"undoEntries,omitempty"`
	SQL          string             `json:"sql"`
	Holds        []DeadlockLockDesc `json:"holds"`
	Waits        *DeadlockLockDesc  `json:"waits,omitempty"`
	IsVictim     bool               `json:"isVictim"`
}

// DeadlockReport contains parsed LATEST DETECTED DEADLOCK output from InnoDB.
type DeadlockReport struct {
	ConnID            string         `json:"connId,omitempty"`
	HasDeadlock       bool           `json:"hasDeadlock"`
	DetectedAt        string         `json:"detectedAt,omitempty"`
	VictimTx          int            `json:"victimTx,omitempty"`
	Transactions      []DeadlockTx   `json:"transactions"`
	RawSection        string         `json:"rawSection,omitempty"`
	PrintAllDeadlocks string         `json:"printAllDeadlocks,omitempty"` // "ON" | "OFF" | ""
	Degraded          bool           `json:"degraded,omitempty"`
	Warnings          []string       `json:"warnings,omitempty"`
	FixSQL            string         `json:"fixSql,omitempty"`
}

var (
	reDeadlockTxHeader    = regexp.MustCompile(`^\*\*\* \((\d+)\) TRANSACTION:\s*$`)
	reDeadlockHoldsHdr    = regexp.MustCompile(`^\*\*\* \((\d+)\) HOLDS THE LOCK\(S\):\s*$`)
	reDeadlockWaitsHdr    = regexp.MustCompile(`^\*\*\* \((\d+)\) WAITING FOR THIS LOCK TO BE GRANTED:\s*$`)
	reDeadlockVictim      = regexp.MustCompile(`^\*\*\* WE ROLL BACK TRANSACTION \((\d+)\)`)
	reDeadlockTrxLine     = regexp.MustCompile(`TRANSACTION\s+([A-Za-z0-9]+),\s+ACTIVE\s+(\d+(?:\.\d+)?)\s+sec(?:\s+(.*))?$`)
	reDeadlockTables      = regexp.MustCompile(`mysql tables in use\s+(\d+),\s+locked\s+(\d+)`)
	reDeadlockLockCounts  = regexp.MustCompile(`(\d+)\s+lock struct\(s\).*?(\d+)\s+row lock\(s\)(?:,\s+undo log entries\s+(\d+))?`)
	reDeadlockThread      = regexp.MustCompile(`MySQL thread id\s+(\d+),\s+OS thread handle\s+([^,\s]+),\s+query id\s+(\d+)\s+(\S+)\s+(\S+)`)
	reDeadlockTimestamp   = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2})\b`)
	reRecordLockMeta      = regexp.MustCompile(`(?i)RECORD LOCKS(?:\s+space id\s+(\d+))?(?:\s+page no\s+(\d+))?(?:\s+n bits\s+(\d+))?(?:\s+index\s+` + "`?" + `([^` + "`" + `\s]+)` + "`?" + `)?(?:\s+of table\s+([^/\s]+))?.*?\btrx id\s+([A-Za-z0-9]+)\s+(lock_mode\s+.*)$`)
	rePartitionComment    = regexp.MustCompile(`/\*\s*Partition\s+` + "`?" + `([^` + "`" + `\s*]+)` + "`?" + `\s*\*/`)
	reTableLockMeta       = regexp.MustCompile(`(?i)TABLE LOCK\s+table\s+(\S+)\s+trx id\s+([A-Za-z0-9]+)\s+lock mode\s+(\S+)`)
	reInnoDBHistory       = regexp.MustCompile(`(?i)History list length\s+(\d+)`)
	reInnoDBLSN           = regexp.MustCompile(`(?i)Log sequence number\s+(\d+)`)
	reInnoDBCheckpoint    = regexp.MustCompile(`(?i)Last checkpoint at\s+(\d+)`)
)

// ParseInnoDBDeadlock parses the LATEST DETECTED DEADLOCK block from SHOW ENGINE INNODB STATUS output.
func ParseInnoDBDeadlock(statusText string) (*DeadlockReport, error) {
	rep := &DeadlockReport{Transactions: []DeadlockTx{}}
	lines := strings.Split(strings.ReplaceAll(statusText, "\r\n", "\n"), "\n")

	startIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "LATEST DETECTED DEADLOCK" {
			startIdx = i
			break
		}
	}
	if startIdx < 0 {
		return rep, nil
	}

	// Find section boundaries between LATEST DETECTED DEADLOCK's opening dashed line and the next top-level section.
	i := startIdx + 1
	if i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "---") {
		i++
	}
	endIdx := len(lines)
	for j := i; j < len(lines); j++ {
		trimmed := strings.TrimSpace(lines[j])
		if strings.HasPrefix(trimmed, "------------") && j+1 < len(lines) {
			next := strings.TrimSpace(lines[j+1])
			// Top-level InnoDB sections are uppercase titles like TRANSACTIONS, FILE I/O, BUFFER POOL AND MEMORY, ROW OPERATIONS.
			if next != "" && !strings.HasPrefix(next, "***") && next == strings.ToUpper(next) {
				endIdx = j
				break
			}
		}
	}
	sectionLines := lines[i:endIdx]
	rep.RawSection = strings.TrimSpace(strings.Join(sectionLines, "\n"))
	if rep.RawSection == "" {
		return rep, nil
	}

	type parseStage int
	const (
		stageNone parseStage = iota
		stageTxMeta
		stageTxSQL
		stageHolds
		stageWaits
	)

	txByIndex := map[int]*DeadlockTx{}
	var txOrder []int
	ensureTx := func(idx int) *DeadlockTx {
		if t, ok := txByIndex[idx]; ok {
			return t
		}
		t := &DeadlockTx{Index: idx, Holds: []DeadlockLockDesc{}}
		txByIndex[idx] = t
		txOrder = append(txOrder, idx)
		return t
	}

	stage := stageNone
	activeTxIdx := 0
	var sqlBuf []string
	var lockBlockBuf []string

	flushSQL := func() {
		if activeTxIdx > 0 && len(sqlBuf) > 0 {
			if tx, ok := txByIndex[activeTxIdx]; ok {
				joined := strings.TrimSpace(strings.Join(sqlBuf, "\n"))
				if tx.SQL == "" {
					tx.SQL = joined
				} else if joined != "" {
					tx.SQL = tx.SQL + "\n" + joined
				}
			}
		}
		sqlBuf = nil
	}

	flushLock := func() {
		if activeTxIdx <= 0 || len(lockBlockBuf) == 0 {
			lockBlockBuf = nil
			return
		}
		rawBlock := strings.TrimSpace(strings.Join(lockBlockBuf, "\n"))
		lockBlockBuf = nil
		if rawBlock == "" {
			return
		}
		for _, desc := range parseInnoDBLockBlocks(rawBlock) {
			tx := ensureTx(activeTxIdx)
			switch stage {
			case stageHolds:
				tx.Holds = append(tx.Holds, desc)
			case stageWaits:
				d := desc
				tx.Waits = &d
			}
		}
	}

	for _, rawLine := range sectionLines {
		trimmed := strings.TrimSpace(rawLine)

		if rep.DetectedAt == "" {
			if m := reDeadlockTimestamp.FindStringSubmatch(trimmed); len(m) >= 2 {
				rep.DetectedAt = m[1]
				continue
			}
		}

		if m := reDeadlockTxHeader.FindStringSubmatch(trimmed); len(m) >= 2 {
			flushSQL()
			flushLock()
			idx, _ := strconv.Atoi(m[1])
			ensureTx(idx)
			activeTxIdx = idx
			stage = stageTxMeta
			continue
		}
		if m := reDeadlockHoldsHdr.FindStringSubmatch(trimmed); len(m) >= 2 {
			flushSQL()
			flushLock()
			idx, _ := strconv.Atoi(m[1])
			ensureTx(idx)
			activeTxIdx = idx
			stage = stageHolds
			continue
		}
		if m := reDeadlockWaitsHdr.FindStringSubmatch(trimmed); len(m) >= 2 {
			flushSQL()
			flushLock()
			idx, _ := strconv.Atoi(m[1])
			ensureTx(idx)
			activeTxIdx = idx
			stage = stageWaits
			continue
		}
		if m := reDeadlockVictim.FindStringSubmatch(trimmed); len(m) >= 2 {
			flushSQL()
			flushLock()
			rep.VictimTx, _ = strconv.Atoi(m[1])
			stage = stageNone
			continue
		}

		if activeTxIdx == 0 {
			continue
		}
		tx := ensureTx(activeTxIdx)

		switch stage {
		case stageTxMeta:
			if m := reDeadlockTrxLine.FindStringSubmatch(trimmed); len(m) >= 3 {
				tx.TrxID = m[1]
				tx.ActiveSec, _ = strconv.ParseFloat(m[2], 64)
				if len(m) >= 4 {
					tx.Action = strings.TrimSpace(m[3])
				}
				continue
			}
			if m := reDeadlockTables.FindStringSubmatch(trimmed); len(m) >= 3 {
				tx.TablesInUse, _ = strconv.Atoi(m[1])
				tx.TablesLocked, _ = strconv.Atoi(m[2])
				continue
			}
			if m := reDeadlockLockCounts.FindStringSubmatch(trimmed); len(m) >= 3 {
				tx.LockStructs, _ = strconv.Atoi(m[1])
				tx.RowLocks, _ = strconv.Atoi(m[2])
				if len(m) >= 4 && m[3] != "" {
					tx.UndoEntries, _ = strconv.Atoi(m[3])
				}
				continue
			}
			if m := reDeadlockThread.FindStringSubmatch(trimmed); len(m) >= 6 {
				tx.ThreadID, _ = strconv.ParseInt(m[1], 10, 64)
				tx.OSThread = m[2]
				tx.QueryID, _ = strconv.ParseInt(m[3], 10, 64)
				tx.Host = m[4]
				tx.User = m[5]
				stage = stageTxSQL
				continue
			}
		case stageTxSQL:
			if trimmed != "" {
				sqlBuf = append(sqlBuf, rawLine)
			}
		case stageHolds, stageWaits:
			// InnoDB prints "Record lock, heap no X PHYSICAL RECORD: ..." hex dump lines below each RECORD LOCKS line; skip hex noise.
			if strings.HasPrefix(trimmed, "Record lock, heap no") ||
				strings.HasPrefix(trimmed, "RECORD LOCKS") ||
				strings.HasPrefix(trimmed, "TABLE LOCK") {
				if (strings.HasPrefix(trimmed, "RECORD LOCKS") || strings.HasPrefix(trimmed, "TABLE LOCK")) && len(lockBlockBuf) > 0 {
					flushLock()
				}
				if strings.HasPrefix(trimmed, "RECORD LOCKS") || strings.HasPrefix(trimmed, "TABLE LOCK") {
					lockBlockBuf = append(lockBlockBuf, trimmed)
				}
			}
		}
	}

	flushSQL()
	flushLock()

	sort.Ints(txOrder)
	for _, idx := range txOrder {
		tx := *txByIndex[idx]
		if idx == rep.VictimTx {
			tx.IsVictim = true
		}
		rep.Transactions = append(rep.Transactions, tx)
	}
	rep.HasDeadlock = len(rep.Transactions) > 0
	return rep, nil
}

func parseInnoDBLockBlocks(raw string) []DeadlockLockDesc {
	lines := strings.Split(raw, "\n")
	var out []DeadlockLockDesc
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := reRecordLockMeta.FindStringSubmatch(line); len(m) >= 8 {
			schema, table := splitQualifiedIdent(m[5])
			part := ""
			if pm := rePartitionComment.FindStringSubmatch(line); len(pm) >= 2 {
				part = pm[1]
			}
			out = append(out, DeadlockLockDesc{
				LockType:  "RECORD",
				SpaceID:   m[1],
				PageNo:    m[2],
				NBits:     m[3],
				IndexName: m[4],
				Schema:    schema,
				Table:     table,
				Partition: part,
				TrxID:     m[6],
				LockMode:  normalizeInnoDBLockMode(m[7]),
				Raw:       line,
			})
			continue
		}
		if m := reTableLockMeta.FindStringSubmatch(line); len(m) >= 4 {
			schema, table := splitQualifiedIdent(m[1])
			out = append(out, DeadlockLockDesc{
				LockType: "TABLE",
				Schema:   schema,
				Table:    table,
				TrxID:    m[2],
				LockMode: "TABLE " + strings.ToUpper(m[3]),
				Raw:      line,
			})
		}
	}
	return out
}

func splitQualifiedIdent(ident string) (string, string) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(ident), "`", "")
	if parts := strings.SplitN(cleaned, ".", 2); len(parts) == 2 {
		return parts[0], parts[1]
	}
	return "", cleaned
}

func normalizeInnoDBLockMode(rawMode string) string {
	upper := strings.ToUpper(strings.TrimSpace(rawMode))
	base := "X"
	if strings.Contains(upper, "LOCK_MODE S") || strings.HasPrefix(upper, "S ") {
		base = "S"
	} else if strings.Contains(upper, "LOCK_MODE AUTO_INC") {
		base = "AUTO_INC"
	}
	var flags []string
	if strings.Contains(upper, "LOCKS REC BUT NOT GAP") {
		flags = append(flags, "REC_NOT_GAP")
	} else if strings.Contains(upper, "LOCKS GAP BEFORE REC") {
		flags = append(flags, "GAP")
	} else if base == "X" || base == "S" {
		flags = append(flags, "Next-Key")
	}
	if strings.Contains(upper, "INSERT INTENTION") {
		flags = append(flags, "INSERT_INTENTION")
	}
	if len(flags) == 0 {
		return base
	}
	if len(flags) == 1 && flags[0] == "Next-Key" {
		return base + " (Next-Key)"
	}
	return base + "," + strings.Join(flags, ",")
}

// CollectMySQLDeadlock reads SHOW ENGINE INNODB STATUS safely with graceful degradation when lacking PROCESS.
func CollectMySQLDeadlock(ctx context.Context, drv driver.DBDriver) (*DeadlockReport, error) {
	if drv.Dialect() != driver.DialectMySQL && drv.Dialect() != driver.DialectMariaDB {
		return nil, driver.ErrNotSupported{
			Feature: driver.FeatMonitorLocks,
			Reason:  i18n.T(ctx, "dba.mysql_deadlock_engine"),
			Locale:  i18n.FromContext(ctx),
		}
	}
	db := drv.RawDB()
	statusText, err := queryInnoDBStatus(ctx, db)
	if err != nil {
		return &DeadlockReport{
			ConnID:       drv.Profile().ID,
			Transactions: []DeadlockTx{},
			Degraded:     true,
			Warnings:     []string{i18n.T(ctx, "dba.mysql_innodb_status_no_perm", err)},
			FixSQL:       fmt.Sprintf("GRANT PROCESS ON *.* TO '%s'@'%%';", drv.Profile().User),
		}, nil
	}

	rep, err := ParseInnoDBDeadlock(statusText)
	if err != nil {
		return nil, err
	}
	rep.ConnID = drv.Profile().ID

	var printAll sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.innodb_print_all_deadlocks").Scan(&printAll); err == nil && printAll.Valid {
		v := strings.ToUpper(strings.TrimSpace(printAll.String))
		if v == "1" || v == "ON" {
			rep.PrintAllDeadlocks = "ON"
		} else {
			rep.PrintAllDeadlocks = "OFF"
		}
	}
	return rep, nil
}

func queryInnoDBStatus(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, "SHOW ENGINE INNODB STATUS")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	statusCol := len(cols) - 1
	for i, c := range cols {
		if strings.EqualFold(c, "Status") {
			statusCol = i
			break
		}
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", nil
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return "", err
	}
	return vals[statusCol].String, nil
}

// ParseInnoDBMetrics extracts History list length, LSN, and Last checkpoint at from SHOW ENGINE INNODB STATUS.
func ParseInnoDBMetrics(statusText string) (historyLen, lsn, checkpoint *int64) {
	if m := reInnoDBHistory.FindStringSubmatch(statusText); len(m) >= 2 {
		if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			historyLen = &v
		}
	}
	if m := reInnoDBLSN.FindStringSubmatch(statusText); len(m) >= 2 {
		if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			lsn = &v
		}
	}
	if m := reInnoDBCheckpoint.FindStringSubmatch(statusText); len(m) >= 2 {
		if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			checkpoint = &v
		}
	}
	return historyLen, lsn, checkpoint
}

// ---------- MySQL Storage, InnoDB KPIs & Partitions (D14) ----------

// MySQLPartitionItem models one partition inside a partitioned MySQL table.
type MySQLPartitionItem struct {
	Name        string `json:"name"`
	Ordinal     int    `json:"ordinal"`
	Description string `json:"description"`
	TableRows   int64  `json:"tableRows"`
	DataBytes   int64  `json:"dataBytes"`
	IndexBytes  int64  `json:"indexBytes"`
	IsMaxValue  bool   `json:"isMaxValue"`
}

// MySQLPartitionTable summarizes one partitioned table for the Partition Manager.
type MySQLPartitionTable struct {
	Schema              string               `json:"schema"`
	Table               string               `json:"table"`
	Method              string               `json:"method"`
	Expression          string               `json:"expression"`
	TotalRows           int64                `json:"totalRows"`
	TotalBytes          int64                `json:"totalBytes"`
	HasMaxValue         bool                 `json:"hasMaxValue"`
	HasNonEmptyMaxValue bool                 `json:"hasNonEmptyMaxValue"`
	Partitions          []MySQLPartitionItem `json:"partitions"`
}

// MySQLStorageReport holds InnoDB runtime KPIs plus partition breakdowns.
type MySQLStorageReport struct {
	BufferPoolHitRatio  float64               `json:"bufferPoolHitRatio"`
	BufferPoolBytes     int64                 `json:"bufferPoolBytes"`
	DirtyPageRatio      float64               `json:"dirtyPageRatio"`
	DirtyBytes          int64                 `json:"dirtyBytes"`
	HistoryListLength   *int64                `json:"historyListLength,omitempty"`
	HistoryLevel        string                `json:"historyLevel"` // "ok" | "warn" | "danger" | "unknown"
	RedoCapacityBytes   int64                 `json:"redoCapacityBytes"`
	CheckpointAgeBytes  *int64                `json:"checkpointAgeBytes,omitempty"`
	CheckpointPct       *float64              `json:"checkpointPct,omitempty"`
	CheckpointLevel     string                `json:"checkpointLevel"`
	BinlogFormat        string                `json:"binlogFormat,omitempty"`
	DegradedProcessPriv bool                  `json:"degradedProcessPriv,omitempty"`
	Warnings            []string              `json:"warnings,omitempty"`
	FixSQL              string                `json:"fixSql,omitempty"`
	PartitionTables     []MySQLPartitionTable `json:"partitionTables"`
}

// CollectMySQLStorageReport gathers InnoDB buffer pool, redo/HLL KPIs, and partition distribution.
func CollectMySQLStorageReport(ctx context.Context, drv driver.DBDriver, schema string) (*MySQLStorageReport, error) {
	db := drv.RawDB()
	if schema == "" {
		schema = drv.Profile().Database
	}
	rep := &MySQLStorageReport{
		HistoryLevel:    "unknown",
		CheckpointLevel: "unknown",
		PartitionTables: []MySQLPartitionTable{},
	}

	// 1. GLOBAL STATUS counters (Buffer Pool Hit Ratio & Dirty Page Ratio — works without PROCESS).
	statusMap := map[string]int64{}
	if rows, err := db.QueryContext(ctx, `
		SHOW GLOBAL STATUS WHERE Variable_name IN (
			'Innodb_buffer_pool_read_requests',
			'Innodb_buffer_pool_reads',
			'Innodb_buffer_pool_pages_total',
			'Innodb_buffer_pool_pages_dirty',
			'Innodb_page_size'
		)
	`); err == nil {
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				if n, perr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); perr == nil {
					statusMap[k] = n
				}
			}
		}
		rows.Close()
	}

	pageSize := statusMap["Innodb_page_size"]
	if pageSize <= 0 {
		pageSize = 16384
	}
	readReqs := statusMap["Innodb_buffer_pool_read_requests"]
	diskReads := statusMap["Innodb_buffer_pool_reads"]
	if readReqs+diskReads > 0 {
		rep.BufferPoolHitRatio = math.Round((float64(readReqs)/float64(readReqs+diskReads))*10000) / 100
	} else {
		rep.BufferPoolHitRatio = 100
	}
	pagesTotal := statusMap["Innodb_buffer_pool_pages_total"]
	pagesDirty := statusMap["Innodb_buffer_pool_pages_dirty"]
	rep.BufferPoolBytes = pagesTotal * pageSize
	rep.DirtyBytes = pagesDirty * pageSize
	if pagesTotal > 0 {
		rep.DirtyPageRatio = math.Round((float64(pagesDirty)/float64(pagesTotal))*10000) / 100
	}

	// 2. Redo capacity + binlog_format from GLOBAL VARIABLES.
	var redoCap, logFileSize, logGroupCnt, bpSize int64
	if rows, err := db.QueryContext(ctx, `
		SHOW GLOBAL VARIABLES WHERE Variable_name IN (
			'innodb_redo_log_capacity',
			'innodb_log_file_size',
			'innodb_log_files_in_group',
			'innodb_buffer_pool_size',
			'binlog_format'
		)
	`); err == nil {
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				switch k {
				case "innodb_redo_log_capacity":
					redoCap, _ = strconv.ParseInt(v, 10, 64)
				case "innodb_log_file_size":
					logFileSize, _ = strconv.ParseInt(v, 10, 64)
				case "innodb_log_files_in_group":
					logGroupCnt, _ = strconv.ParseInt(v, 10, 64)
				case "innodb_buffer_pool_size":
					bpSize, _ = strconv.ParseInt(v, 10, 64)
				case "binlog_format":
					rep.BinlogFormat = strings.ToUpper(strings.TrimSpace(v))
				}
			}
		}
		rows.Close()
	}
	if rep.BufferPoolBytes == 0 && bpSize > 0 {
		rep.BufferPoolBytes = bpSize
	}
	if redoCap > 0 {
		rep.RedoCapacityBytes = redoCap
	} else if logFileSize > 0 && logGroupCnt > 0 {
		rep.RedoCapacityBytes = logFileSize * logGroupCnt
	}

	// 3. History list length & Checkpoint age from SHOW ENGINE INNODB STATUS (requires PROCESS).
	if statusText, err := queryInnoDBStatus(ctx, db); err == nil && statusText != "" {
		hll, lsn, ckpt := ParseInnoDBMetrics(statusText)
		if hll != nil {
			rep.HistoryListLength = hll
			switch {
			case *hll >= 5_000_000:
				rep.HistoryLevel = "danger"
			case *hll >= 1_000_000:
				rep.HistoryLevel = "warn"
			default:
				rep.HistoryLevel = "ok"
			}
		}
		if lsn != nil && ckpt != nil && *lsn >= *ckpt {
			age := *lsn - *ckpt
			rep.CheckpointAgeBytes = &age
			if rep.RedoCapacityBytes > 0 {
				pct := math.Round((float64(age)/float64(rep.RedoCapacityBytes))*10000) / 100
				rep.CheckpointPct = &pct
				switch {
				case pct >= 75:
					rep.CheckpointLevel = "danger"
				case pct >= 55:
					rep.CheckpointLevel = "warn"
				default:
					rep.CheckpointLevel = "ok"
				}
			}
		}
	} else if err != nil {
		rep.DegradedProcessPriv = true
		rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.mysql_process_priv_warn", err))
		rep.FixSQL = fmt.Sprintf("GRANT PROCESS ON *.* TO '%s'@'%%';", drv.Profile().User)
	}

	// 4. Partition tables in schema.
	if schema != "" {
		pts, perr := listMySQLPartitions(ctx, db, schema, "")
		if perr == nil {
			rep.PartitionTables = pts
		} else {
			rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.mysql_part_meta_err", perr))
		}
	}
	return rep, nil
}

func listMySQLPartitions(ctx context.Context, db *sql.DB, schema, onlyTable string) ([]MySQLPartitionTable, error) {
	query := `
		SELECT
			TABLE_SCHEMA,
			TABLE_NAME,
			COALESCE(PARTITION_NAME, ''),
			COALESCE(PARTITION_ORDINAL_POSITION, 0),
			COALESCE(PARTITION_METHOD, ''),
			COALESCE(PARTITION_EXPRESSION, ''),
			COALESCE(PARTITION_DESCRIPTION, ''),
			COALESCE(TABLE_ROWS, 0),
			COALESCE(DATA_LENGTH, 0),
			COALESCE(INDEX_LENGTH, 0)
		FROM information_schema.PARTITIONS
		WHERE TABLE_SCHEMA = ? AND PARTITION_NAME IS NOT NULL
	`
	args := []any{schema}
	if onlyTable != "" {
		query += " AND TABLE_NAME = ?"
		args = append(args, onlyTable)
	}
	query += " ORDER BY TABLE_NAME ASC, PARTITION_ORDINAL_POSITION ASC LIMIT 500"

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byTable := map[string]*MySQLPartitionTable{}
	var order []string
	for rows.Next() {
		var sch, tbl, pName, method, expr, desc string
		var ord int
		var tRows, dataB, idxB int64
		if err := rows.Scan(&sch, &tbl, &pName, &ord, &method, &expr, &desc, &tRows, &dataB, &idxB); err != nil {
			return nil, err
		}
		pt, ok := byTable[tbl]
		if !ok {
			pt = &MySQLPartitionTable{
				Schema:     sch,
				Table:      tbl,
				Method:     method,
				Expression: expr,
				Partitions: []MySQLPartitionItem{},
			}
			byTable[tbl] = pt
			order = append(order, tbl)
		}
		isMax := strings.EqualFold(strings.TrimSpace(desc), "MAXVALUE")
		if isMax {
			pt.HasMaxValue = true
			if tRows > 0 || dataB > 0 {
				pt.HasNonEmptyMaxValue = true
			}
		}
		pt.TotalRows += tRows
		pt.TotalBytes += dataB + idxB
		pt.Partitions = append(pt.Partitions, MySQLPartitionItem{
			Name:        pName,
			Ordinal:     ord,
			Description: desc,
			TableRows:   tRows,
			DataBytes:   dataB,
			IndexBytes:  idxB,
			IsMaxValue:  isMax,
		})
	}
	out := make([]MySQLPartitionTable, 0, len(order))
	for _, tbl := range order {
		out = append(out, *byTable[tbl])
	}
	return out, rows.Err()
}

// MySQLPartitionPlanRequest builds a reviewable ChangePlan for MySQL partition lifecycle maintenance.
type MySQLPartitionPlanRequest struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Action     string `json:"action"`     // "add_future" | "drop" | "truncate"
	Partitions int    `json:"partitions"` // count for add_future (default 3)
	TargetName string `json:"targetName"` // partition name for drop/truncate
}

// PlanMySQLPartitionChange generates a reviewable ChangePlan for extending or dropping MySQL partitions.
func PlanMySQLPartitionChange(ctx context.Context, drv driver.DBDriver, req MySQLPartitionPlanRequest) (*ChangePlan, error) {
	if drv.Dialect() != driver.DialectMySQL && drv.Dialect() != driver.DialectMariaDB {
		return nil, driver.ErrNotSupported{Feature: driver.FeatInspectorPartitions, Reason: i18n.T(ctx, "dba.mysql_part_engine"), Locale: i18n.FromContext(ctx)}
	}
	schema := req.Schema
	if schema == "" {
		schema = drv.Profile().Database
	}
	pts, err := listMySQLPartitions(ctx, drv.RawDB(), schema, req.Table)
	if err != nil {
		return nil, err
	}
	if len(pts) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mysql_part_none", schema, req.Table))
	}
	pt := pts[0]
	qTbl := fmt.Sprintf("`%s`.`%s`", strings.ReplaceAll(schema, "`", "``"), strings.ReplaceAll(req.Table, "`", "``"))
	env := drv.Profile().Env

	switch req.Action {
	case "drop", "truncate":
		if strings.TrimSpace(req.TargetName) == "" {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mysql_part_need_name"))
		}
		qPart := "`" + strings.ReplaceAll(req.TargetName, "`", "``") + "`"
		verb := "DROP"
		title := i18n.T(ctx, "dba.mysql_part_drop_title", req.Table, req.TargetName)
		if req.Action == "truncate" {
			verb = "TRUNCATE"
			title = i18n.T(ctx, "dba.mysql_part_trunc_title", req.Table, req.TargetName)
		}
		stmt := fmt.Sprintf("ALTER TABLE %s %s PARTITION %s;", qTbl, verb, qPart)
		return &ChangePlan{
			ConnID:       drv.Profile().ID,
			Kind:         "mysql_partition_" + req.Action,
			Schema:       schema,
			Engine:       drv.Dialect(),
			Env:          env,
			Title:        title,
			TargetObject: req.TargetName,
			Risk:         RiskDestructive,
			ConfirmMode:  ConfirmModeFor(env, RiskDestructive),
			Warnings:     []string{i18n.T(ctx, "dba.mysql_part_drop_warn")},
			Steps: []PlanStep{{
				Index:     1,
				Title:     title,
				Statement: stmt,
				Lock:      LockExclusiveTable,
				Note:      i18n.T(ctx, "dba.mysql_part_mdl_note"),
			}},
		}, nil

	default: // "add_future"
		count := req.Partitions
		if count <= 0 || count > 24 {
			count = 3
		}
		specs, notes := inferFutureMySQLPartitions(ctx, pt, count)
		var stmt string
		var lock LockLevel = LockMetadata
		if pt.HasMaxValue {
			maxPart := pt.Partitions[len(pt.Partitions)-1]
			qMax := "`" + strings.ReplaceAll(maxPart.Name, "`", "``") + "`"
			specs = append(specs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (MAXVALUE)", qMax))
			stmt = fmt.Sprintf("ALTER TABLE %s REORGANIZE PARTITION %s INTO (\n  %s\n);", qTbl, qMax, strings.Join(specs, ",\n  "))
			if pt.HasNonEmptyMaxValue {
				lock = LockExclusiveTable
				notes = append(notes, i18n.T(ctx, "dba.mysql_part_maxval_warn"))
			}
		} else {
			stmt = fmt.Sprintf("ALTER TABLE %s ADD PARTITION (\n  %s\n);", qTbl, strings.Join(specs, ",\n  "))
		}
		risk := RiskLow
		if lock == LockExclusiveTable {
			risk = RiskHigh
		}
		return &ChangePlan{
			ConnID:       drv.Profile().ID,
			Kind:         "mysql_partition_add",
			Schema:       schema,
			Engine:       drv.Dialect(),
			Env:          env,
			Title:        i18n.T(ctx, "dba.mysql_part_add_title", req.Table, count),
			TargetObject: req.Table,
			Risk:         risk,
			ConfirmMode:  ConfirmModeFor(env, risk),
			Warnings:     notes,
			Steps: []PlanStep{{
				Index:     1,
				Title:     i18n.T(ctx, "dba.mysql_part_add_step", count),
				Statement: stmt,
				Lock:      lock,
			}},
		}, nil
	}
}

func inferFutureMySQLPartitions(ctx context.Context, pt MySQLPartitionTable, count int) ([]string, []string) {
	var notes []string
	var lastNonMax *MySQLPartitionItem
	for i := len(pt.Partitions) - 1; i >= 0; i-- {
		if !pt.Partitions[i].IsMaxValue {
			p := pt.Partitions[i]
			lastNonMax = &p
			break
		}
	}
	boundPlaceholder := i18n.T(ctx, "dba.mysql_part_bound_placeholder")
	if lastNonMax == nil {
		var out []string
		for i := 1; i <= count; i++ {
			out = append(out, fmt.Sprintf("PARTITION `p_next_%d` VALUES LESS THAN (%s)", i, boundPlaceholder))
		}
		notes = append(notes, i18n.T(ctx, "dba.mysql_part_maxval_only_note"))
		return out, notes
	}

	rawDesc := strings.TrimSpace(strings.Trim(lastNonMax.Description, "'\""))
	upperExpr := strings.ToUpper(pt.Expression)
	var out []string

	// Pattern A: date literal e.g. 2026-12-01 (RANGE COLUMNS or DATE)
	if t, err := time.Parse("2006-01-02", rawDesc); err == nil {
		for i := 1; i <= count; i++ {
			nt := t.AddDate(0, i, 0)
			out = append(out, fmt.Sprintf("PARTITION `p%s` VALUES LESS THAN ('%s')", nt.Format("200601"), nt.Format("2006-01-02")))
		}
		notes = append(notes, i18n.T(ctx, "dba.mysql_part_date_inferred", rawDesc, count))
		return out, notes
	}

	// Pattern B: numeric boundary
	if n, err := strconv.ParseInt(rawDesc, 10, 64); err == nil {
		switch {
		case strings.Contains(upperExpr, "TO_DAYS"):
			// Unix epoch days from year 0000 in MySQL TO_DAYS (719528 == 1970-01-01)
			base := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(n-719528) * 24 * time.Hour)
			for i := 1; i <= count; i++ {
				nt := base.AddDate(0, i, 0)
				out = append(out, fmt.Sprintf("PARTITION `p%s` VALUES LESS THAN (TO_DAYS('%s'))", nt.Format("200601"), nt.Format("2006-01-02")))
			}
			notes = append(notes, i18n.T(ctx, "dba.mysql_part_todays_inferred", base.Format("2006-01-02")))
			return out, notes
		case strings.Contains(upperExpr, "UNIX_TIMESTAMP") || n > 1_000_000_000:
			base := time.Unix(n, 0).UTC()
			for i := 1; i <= count; i++ {
				nt := base.AddDate(0, i, 0)
				out = append(out, fmt.Sprintf("PARTITION `p%s` VALUES LESS THAN (%d)", nt.Format("200601"), nt.Unix()))
			}
			notes = append(notes, i18n.T(ctx, "dba.mysql_part_unix_inferred", base.Format("2006-01-02")))
			return out, notes
		case len(rawDesc) == 6 && n >= 197001 && n <= 299912:
			t, err2 := time.Parse("200601", rawDesc)
			if err2 == nil {
				for i := 1; i <= count; i++ {
					nt := t.AddDate(0, i, 0)
					ym := nt.Format("200601")
					out = append(out, fmt.Sprintf("PARTITION `p%s` VALUES LESS THAN (%s)", ym, ym))
				}
				return out, notes
			}
		}
		// Generic integer step from last two partitions.
		step := int64(1000000)
		for i := len(pt.Partitions) - 2; i >= 0; i-- {
			if prev, e2 := strconv.ParseInt(strings.TrimSpace(pt.Partitions[i].Description), 10, 64); e2 == nil && n > prev {
				step = n - prev
				break
			}
		}
		for i := 1; i <= count; i++ {
			v := n + step*int64(i)
			out = append(out, fmt.Sprintf("PARTITION `p_%d` VALUES LESS THAN (%d)", v, v))
		}
		return out, notes
	}

	for i := 1; i <= count; i++ {
		out = append(out, fmt.Sprintf("PARTITION `p_next_%d` VALUES LESS THAN (%s)", i, boundPlaceholder))
	}
	notes = append(notes, i18n.T(ctx, "dba.mysql_part_unknown_bound_note"))
	return out, notes
}

// ---------- MySQL Online DDL Precheck & COPY Interceptor (D14) ----------

// OnlineDDLClauseResult reports MySQL's expected ALGORITHM / LOCK behavior for one ALTER TABLE clause.
type OnlineDDLClauseResult struct {
	Clause        string `json:"clause"`
	Algorithm     string `json:"algorithm"` // "INSTANT" | "INPLACE" | "COPY"
	Lock          string `json:"lock"`      // "NONE" | "SHARED" | "EXCLUSIVE"
	RebuildsTable bool   `json:"rebuildsTable,omitempty"`
	Reason        string `json:"reason"`
}

// OnlineDDLPrecheck summarizes clause analysis, PROD >1GB safety interception, and sanitized external CLI commands.
type OnlineDDLPrecheck struct {
	Schema                 string                  `json:"schema"`
	Table                  string                  `json:"table"`
	ServerVersion          string                  `json:"serverVersion"`
	TotalRowVersions       int                     `json:"totalRowVersions"`
	TableBytes             int64                   `json:"tableBytes"`
	EstimatedRows          int64                   `json:"estimatedRows"`
	OverallAlgorithm       string                  `json:"overallAlgorithm"` // "INSTANT" | "INPLACE" | "COPY"
	OverallLock            string                  `json:"overallLock"`      // "NONE" | "SHARED" | "EXCLUSIVE"
	Clauses                []OnlineDDLClauseResult `json:"clauses"`
	RecommendedSQL         string                  `json:"recommendedSql"`
	ProdBlocked            bool                    `json:"prodBlocked"`
	Warnings               []string                `json:"warnings,omitempty"`
	GhostCommand           string                  `json:"ghostCommand,omitempty"`
	GhostUnavailableReason string                  `json:"ghostUnavailableReason,omitempty"`
	PtOscCommand           string                  `json:"ptOscCommand,omitempty"`
}

// AlterTableMetadata supplies live table context (version, row versions, size, existing columns, keys) to the analyzer.
type AlterTableMetadata struct {
	ServerVersion    string
	TotalRowVersions int
	TableBytes       int64
	EstimatedRows    int64
	BinlogFormat     string
	HasPrimaryKey    bool
	HasNonNullUnique bool
	Columns          map[string]driver.ColumnMeta // lowercase column name -> meta
	Env              driver.EnvTag
	Host             string
	Port             int
	User             string
}

var (
	reVarcharLen  = regexp.MustCompile(`(?i)\bVARCHAR\s*\(\s*(\d+)\s*\)`)
	reCharsetHint = regexp.MustCompile(`(?i)\b(?:CHARACTER\s+SET|CHARSET)\s+([A-Za-z0-9_]+)`)
)

// skipMySQLNoise advances past whitespace, -- comments, # comments, and non-executable /* ... */ block comments.
// If an executable /*! [digits] ... */ conditional comment opener is encountered, it steps past the opener and sets inExecComment=true.
func skipMySQLNoise(s string, i int, inExecComment *bool) int {
	n := len(s)
	for i < n {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' && (i+2 == n || s[i+2] == ' ' || s[i+2] == '\t' || s[i+2] == '\r' || s[i+2] == '\n') {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return n
			}
			i += nl + 1
			continue
		}
		if c == '#' {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return n
			}
			i += nl + 1
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			if i+2 < n && s[i+2] == '!' {
				j := i + 3
				for j < n && s[j] >= '0' && s[j] <= '9' {
					j++
				}
				if inExecComment != nil {
					*inExecComment = true
				}
				i = j
				continue
			}
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return n
			}
			i += 2 + end + 2
			continue
		}
		break
	}
	return i
}

func isMySQLIdentChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '$' || b >= 0x80
}

func readMySQLIdentifier(s string, i int) (ident string, next int, ok bool) {
	n := len(s)
	if i >= n {
		return "", i, false
	}
	if s[i] == '`' || s[i] == '"' {
		q := s[i]
		i++
		var b strings.Builder
		for i < n {
			if s[i] == q {
				if i+1 < n && s[i+1] == q {
					b.WriteByte(q)
					i += 2
					continue
				}
				return b.String(), i + 1, b.Len() > 0
			}
			b.WriteByte(s[i])
			i++
		}
		return "", i, false
	}
	if !isMySQLIdentChar(s[i]) {
		return "", i, false
	}
	start := i
	for i < n && isMySQLIdentChar(s[i]) {
		i++
	}
	return s[start:i], i, true
}

func readMySQLKeyword(s string, i int) (kw string, next int, ok bool) {
	n := len(s)
	start := i
	for i < n && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || s[i] == '_') {
		i++
	}
	if i == start {
		return "", i, false
	}
	if i < n && isMySQLIdentChar(s[i]) {
		return "", start, false
	}
	return strings.ToUpper(s[start:i]), i, true
}

func parseMySQLAlterHeader(sqlText string) (schema, table, body string, ok bool) {
	inExec := false
	i := skipMySQLNoise(sqlText, 0, &inExec)
	kw, next, hasKW := readMySQLKeyword(sqlText, i)
	if !hasKW || kw != "ALTER" {
		return "", "", "", false
	}
	i = next
	for {
		i = skipMySQLNoise(sqlText, i, &inExec)
		kw, next, hasKW = readMySQLKeyword(sqlText, i)
		if !hasKW {
			return "", "", "", false
		}
		if kw == "ONLINE" || kw == "OFFLINE" || kw == "IGNORE" {
			i = next
			continue
		}
		if kw == "TABLE" {
			i = next
			break
		}
		return "", "", "", false
	}

	i = skipMySQLNoise(sqlText, i, &inExec)
	id1, next1, ok1 := readMySQLIdentifier(sqlText, i)
	if !ok1 {
		return "", "", "", false
	}
	i = skipMySQLNoise(sqlText, next1, &inExec)
	if i < len(sqlText) && sqlText[i] == '.' {
		i = skipMySQLNoise(sqlText, i+1, &inExec)
		id2, next2, ok2 := readMySQLIdentifier(sqlText, i)
		if !ok2 {
			return "", "", "", false
		}
		schema = id1
		table = id2
		i = next2
	} else {
		table = id1
	}

	rem := strings.TrimSpace(sqlText[i:])
	rem = strings.TrimRight(rem, "; \t\r\n")
	if inExec && strings.HasSuffix(rem, "*/") {
		rem = strings.TrimSpace(strings.TrimSuffix(rem, "*/"))
	}
	if rem == "" {
		return "", "", "", false
	}
	return schema, table, rem, true
}

// stripMySQLComments removes comments while preserving string literals, quoted identifiers, and /*! ... */ bodies.
func stripMySQLComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	i := 0
	for i < n {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			q := c
			start := i
			i++
			for i < n {
				if q != '`' && s[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if s[i] == q {
					if i+1 < n && s[i+1] == q {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteString(s[start:i])
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' && (i+2 == n || s[i+2] == ' ' || s[i+2] == '\t' || s[i+2] == '\r' || s[i+2] == '\n') {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl + 1
			b.WriteByte(' ')
			continue
		}
		if c == '#' {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl + 1
			b.WriteByte(' ')
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			if i+2 < n && s[i+2] == '!' {
				j := i + 3
				for j < n && s[j] >= '0' && s[j] <= '9' {
					j++
				}
				if end := strings.Index(s[j:], "*/"); end >= 0 {
					b.WriteByte(' ')
					b.WriteString(s[j : j+end])
					b.WriteByte(' ')
					i = j + end + 2
					continue
				}
			}
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				break
			}
			i += 2 + end + 2
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
		i++
	}
	return strings.TrimSpace(b.String())
}

// AnalyzeMySQLAlterDDL classifies each ALTER TABLE clause according to docs/dba/10-mysql.md §4 (English locale).
func AnalyzeMySQLAlterDDL(defaultSchema, sqlText string, meta AlterTableMetadata) (*OnlineDDLPrecheck, error) {
	return AnalyzeMySQLAlterDDLWithLocale(defaultSchema, sqlText, meta, i18n.LocaleEN)
}

// AnalyzeMySQLAlterDDLWithLocale classifies each ALTER TABLE clause using loc.
func AnalyzeMySQLAlterDDLWithLocale(defaultSchema, sqlText string, meta AlterTableMetadata, loc i18n.Locale) (*OnlineDDLPrecheck, error) {
	targetSchema, table, body, ok := parseMySQLAlterHeader(sqlText)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mysql_alter_invalid"))
	}
	schema := targetSchema
	if schema == "" {
		schema = defaultSchema
	}

	clauses := splitTopLevelCommas(body)
	var filtered []string
	var userAlgo, userLock string
	for _, cl := range clauses {
		trim := strings.TrimSpace(stripMySQLComments(cl))
		upper := strings.ToUpper(trim)
		if strings.HasPrefix(upper, "ALGORITHM") {
			userAlgo = trim
			continue
		}
		if strings.HasPrefix(upper, "LOCK") {
			userLock = trim
			continue
		}
		if trim != "" {
			filtered = append(filtered, trim)
		}
	}
	if len(filtered) == 0 {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mysql_alter_no_clauses"))
	}

	ver := parseSemverTuple(meta.ServerVersion)
	res := &OnlineDDLPrecheck{
		Schema:           schema,
		Table:            table,
		ServerVersion:    meta.ServerVersion,
		TotalRowVersions: meta.TotalRowVersions,
		TableBytes:       meta.TableBytes,
		EstimatedRows:    meta.EstimatedRows,
		OverallAlgorithm: "INSTANT",
		OverallLock:      "NONE",
		Warnings:         []string{},
	}

	for _, cl := range filtered {
		cr := classifyMySQLAlterClause(cl, ver, meta, loc)
		res.Clauses = append(res.Clauses, cr)
		res.OverallAlgorithm = worseAlgo(res.OverallAlgorithm, cr.Algorithm)
		res.OverallLock = worseLock(res.OverallLock, cr.Lock)
	}

	// Build recommended SQL appending explicit ALGORITHM and LOCK clauses.
	cleanBase := strings.TrimRight(strings.TrimSpace(sqlText), "; \t\r\n")
	if userAlgo == "" && userLock == "" {
		res.RecommendedSQL = fmt.Sprintf("%s,\n  ALGORITHM=%s, LOCK=%s;", cleanBase, res.OverallAlgorithm, res.OverallLock)
	} else {
		res.RecommendedSQL = cleanBase + ";"
	}

	if meta.TotalRowVersions >= 64 {
		res.Warnings = append(res.Warnings, i18n.TLocale(loc, "dba.mysql_row_versions_warn", meta.TotalRowVersions))
	}

	const oneGB = int64(1) << 30
	if res.OverallAlgorithm == "COPY" && meta.TableBytes > oneGB {
		if meta.Env == driver.EnvProd {
			res.ProdBlocked = true
			res.Warnings = append(res.Warnings, i18n.TLocale(loc, "dba.mysql_copy_prod_blocked", table, float64(meta.TableBytes)/float64(oneGB)))
		} else {
			res.Warnings = append(res.Warnings, i18n.TLocale(loc, "dba.mysql_copy_large_warn", table, float64(meta.TableBytes)/float64(oneGB)))
		}
		res.GhostCommand, res.GhostUnavailableReason, res.PtOscCommand = BuildOnlineCopyCommandsWithLocale(schema, table, filtered, meta, loc)
	} else if res.OverallAlgorithm == "COPY" {
		res.GhostCommand, res.GhostUnavailableReason, res.PtOscCommand = BuildOnlineCopyCommandsWithLocale(schema, table, filtered, meta, loc)
	}

	return res, nil
}

// PrecheckMySQLOnlineDDL inspects live metadata for the target table and runs AnalyzeMySQLAlterDDL.
func PrecheckMySQLOnlineDDL(ctx context.Context, drv driver.DBDriver, schema, sqlText string) (*OnlineDDLPrecheck, error) {
	if drv.Dialect() != driver.DialectMySQL && drv.Dialect() != driver.DialectMariaDB {
		return nil, driver.ErrNotSupported{Feature: driver.FeatBackupOnlineCopy, Reason: i18n.T(ctx, "dba.mysql_ddl_engine"), Locale: i18n.FromContext(ctx)}
	}
	if schema == "" {
		schema = drv.Profile().Database
	}
	targetSchema, targetTable, _, ok := parseMySQLAlterHeader(sqlText)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mysql_alter_invalid"))
	}
	if targetSchema == "" {
		targetSchema = schema
	}

	info, err := drv.ServerInfo(ctx)
	if err != nil {
		return nil, err
	}
	meta := AlterTableMetadata{
		ServerVersion: info.Version,
		Env:           drv.Profile().Env,
		Host:          drv.Profile().Host,
		Port:          drv.Profile().Port,
		User:          drv.Profile().User,
		Columns:       map[string]driver.ColumnMeta{},
	}
	if meta.Port <= 0 {
		meta.Port = 3306
	}

	db := drv.RawDB()
	var dataLen, idxLen, estRows sql.NullInt64
	_ = db.QueryRowContext(ctx, `
		SELECT COALESCE(DATA_LENGTH, 0), COALESCE(INDEX_LENGTH, 0), COALESCE(TABLE_ROWS, 0)
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
	`, targetSchema, targetTable).Scan(&dataLen, &idxLen, &estRows)
	meta.TableBytes = dataLen.Int64 + idxLen.Int64
	meta.EstimatedRows = estRows.Int64

	var rowVersions sql.NullInt64
	_ = db.QueryRowContext(ctx, `
		SELECT TOTAL_ROW_VERSIONS FROM information_schema.INNODB_TABLES WHERE NAME = ?
	`, targetSchema+"/"+targetTable).Scan(&rowVersions)
	if rowVersions.Valid {
		meta.TotalRowVersions = int(rowVersions.Int64)
	}

	var binlogFmt sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.binlog_format").Scan(&binlogFmt); err == nil && binlogFmt.Valid {
		meta.BinlogFormat = strings.ToUpper(strings.TrimSpace(binlogFmt.String))
	}

	if det, derr := drv.DescribeTable(ctx, targetSchema, targetTable); derr == nil && det != nil {
		meta.HasPrimaryKey = len(det.PrimaryKeys) > 0
		colMap := make(map[string]driver.ColumnMeta, len(det.Columns))
		for _, c := range det.Columns {
			colMap[strings.ToLower(c.Name)] = c
		}
		meta.Columns = colMap
		for _, uk := range det.UniqueKeys {
			allNotNull := len(uk) > 0
			for _, colName := range uk {
				if cm, ok := colMap[strings.ToLower(colName)]; !ok || cm.Nullable {
					allNotNull = false
					break
				}
			}
			if allNotNull {
				meta.HasNonNullUnique = true
				break
			}
		}
	}

	return AnalyzeMySQLAlterDDLWithLocale(schema, sqlText, meta, i18n.FromContext(ctx))
}

// PrecheckMySQLScriptDDL checks every ALTER TABLE statement inside a multi-statement SQL script.
func PrecheckMySQLScriptDDL(ctx context.Context, drv driver.DBDriver, defaultSchema, script string) ([]*OnlineDDLPrecheck, error) {
	var out []*OnlineDDLPrecheck
	for _, stmt := range splitMySQLStatements(script) {
		if _, _, _, ok := parseMySQLAlterHeader(stmt); ok {
			p, err := PrecheckMySQLOnlineDDL(ctx, drv, defaultSchema, stmt)
			if err == nil && p != nil {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func splitMySQLStatements(script string) []string {
	var res []string
	n := len(script)
	start := 0
	i := 0
	for i < n {
		c := script[i]
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < n {
				if q != '`' && script[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if script[i] == q {
					if i+1 < n && script[i+1] == q {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '-' && i+1 < n && script[i+1] == '-' && (i+2 == n || script[i+2] == ' ' || script[i+2] == '\t' || script[i+2] == '\r' || script[i+2] == '\n') {
			nl := strings.IndexByte(script[i:], '\n')
			if nl < 0 {
				i = n
			} else {
				i += nl + 1
			}
			continue
		}
		if c == '#' {
			nl := strings.IndexByte(script[i:], '\n')
			if nl < 0 {
				i = n
			} else {
				i += nl + 1
			}
			continue
		}
		if c == '/' && i+1 < n && script[i+1] == '*' {
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
			continue
		}
		if c == ';' {
			if seg := strings.TrimSpace(script[start:i]); seg != "" {
				res = append(res, seg)
			}
			start = i + 1
		}
		i++
	}
	if seg := strings.TrimSpace(script[start:]); seg != "" {
		res = append(res, seg)
	}
	return res
}

func classifyMySQLAlterClause(clause string, ver [3]int, meta AlterTableMetadata, loc i18n.Locale) OnlineDDLClauseResult {
	upper := strings.ToUpper(strings.TrimSpace(clause))

	switch {
	case strings.HasPrefix(upper, "ADD FULLTEXT") || strings.HasPrefix(upper, "ADD SPATIAL"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "SHARED", Reason: i18n.TLocale(loc, "dba.mysql_ddl_fulltext")}

	case strings.HasPrefix(upper, "ADD PRIMARY KEY") || strings.HasPrefix(upper, "DROP PRIMARY KEY"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_pk")}

	case strings.HasPrefix(upper, "ADD INDEX") || strings.HasPrefix(upper, "ADD KEY") ||
		strings.HasPrefix(upper, "ADD UNIQUE") || strings.HasPrefix(upper, "CREATE INDEX"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_sec_idx")}

	case strings.HasPrefix(upper, "DROP INDEX") || strings.HasPrefix(upper, "DROP KEY") ||
		strings.HasPrefix(upper, "RENAME INDEX") || strings.HasPrefix(upper, "RENAME KEY") ||
		strings.HasPrefix(upper, "ALTER INDEX"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_idx_meta")}

	case strings.HasPrefix(upper, "RENAME COLUMN"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INSTANT", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_rename_col")}

	case strings.HasPrefix(upper, "ALTER COLUMN") || (strings.HasPrefix(upper, "ALTER ") && (strings.Contains(upper, "SET DEFAULT") || strings.Contains(upper, "DROP DEFAULT"))):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INSTANT", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_default_val")}

	case strings.HasPrefix(upper, "CONVERT TO CHARACTER SET") || strings.HasPrefix(upper, "DEFAULT CHARACTER SET") || strings.HasPrefix(upper, "CHARACTER SET"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_charset_table")}

	case strings.HasPrefix(upper, "ADD ") && !strings.HasPrefix(upper, "ADD CONSTRAINT") && !strings.HasPrefix(upper, "ADD FOREIGN") && !strings.HasPrefix(upper, "ADD CHECK"):
		hasPos := containsKeyword(upper, "FIRST") || containsKeyword(upper, "AFTER")
		switch {
		case verAtLeast(ver, 8, 0, 29):
			if meta.TotalRowVersions >= 64 {
				return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_add_col_rv")}
			}
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "INSTANT", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_add_col_8029")}
		case verAtLeast(ver, 8, 0, 12) && !hasPos:
			if meta.TotalRowVersions >= 64 {
				return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_add_col_rv_tail")}
			}
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "INSTANT", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_add_col_8012")}
		default:
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_add_col_inplace")}
		}

	case strings.HasPrefix(upper, "DROP COLUMN") || (strings.HasPrefix(upper, "DROP ") && !strings.Contains(upper, "FOREIGN KEY") && !strings.Contains(upper, "CONSTRAINT") && !strings.Contains(upper, "PARTITION") && !strings.Contains(upper, "CHECK")):
		if verAtLeast(ver, 8, 0, 29) {
			if meta.TotalRowVersions >= 64 {
				return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_drop_col_rv")}
			}
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "INSTANT", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_drop_col_8029")}
		}
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_drop_col_old")}

	case strings.HasPrefix(upper, "MODIFY") || strings.HasPrefix(upper, "CHANGE"):
		return classifyMySQLModifyColumn(clause, meta, loc)

	case strings.HasPrefix(upper, "ADD CONSTRAINT") || strings.HasPrefix(upper, "ADD FOREIGN KEY") || strings.HasPrefix(upper, "DROP FOREIGN KEY"):
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_fk")}

	default:
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_default")}
	}
}

func extractMySQLColumnAfterCmd(clause string) string {
	i := skipMySQLNoise(clause, 0, nil)
	kw, next, ok := readMySQLKeyword(clause, i)
	if !ok {
		return ""
	}
	switch kw {
	case "ADD", "DROP", "MODIFY", "CHANGE", "ALTER", "RENAME":
		i = skipMySQLNoise(clause, next, nil)
		kw2, next2, ok2 := readMySQLKeyword(clause, i)
		if ok2 && kw2 == "COLUMN" {
			i = skipMySQLNoise(clause, next2, nil)
		}
		ident, _, okID := readMySQLIdentifier(clause, i)
		if okID {
			return ident
		}
	}
	return ""
}

func classifyMySQLModifyColumn(clause string, meta AlterTableMetadata, loc i18n.Locale) OnlineDDLClauseResult {
	colName := strings.ToLower(extractMySQLColumnAfterCmd(clause))
	oldCol, hasOld := meta.Columns[colName]
	newVarcharM := reVarcharLen.FindStringSubmatch(clause)

	if hasOld {
		oldUpper := strings.ToUpper(oldCol.Type)
		newUpper := strings.ToUpper(clause)
		// Check VARCHAR expansion/shrink rule.
		oldVarcharM := reVarcharLen.FindStringSubmatch(oldUpper)
		if len(oldVarcharM) >= 2 && len(newVarcharM) >= 2 {
			oldChars, _ := strconv.Atoi(oldVarcharM[1])
			newChars, _ := strconv.Atoi(newVarcharM[1])
			bpc := 4 // conservative default utf8mb4
			if cm := reCharsetHint.FindStringSubmatch(newUpper); len(cm) >= 2 {
				bpc = bytesPerChar(cm[1])
			} else if strings.Contains(newUpper, "LATIN1") || strings.Contains(newUpper, "ASCII") {
				bpc = 1
			} else if strings.Contains(newUpper, "UTF8MB3") {
				bpc = 3
			}
			oldBytes := oldChars * bpc
			newBytes := newChars * bpc
			if newChars < oldChars {
				return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_varchar_shrink", oldChars, newChars)}
			}
			if (oldBytes <= 255 && newBytes <= 255) || (oldBytes > 255 && newBytes > 255) {
				return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_varchar_same_prefix", oldChars, newChars, oldBytes, newBytes)}
			}
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_varchar_cross_prefix", oldChars, newChars, oldBytes, newBytes)}
		}

		// Compare normalized base SQL type (ignore NULL / NOT NULL / COMMENT / DEFAULT differences).
		oldBase := extractBaseMySQLType(oldUpper)
		newBase := extractClauseMySQLType(newUpper)
		if oldBase != "" && newBase != "" && oldBase != newBase {
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_type_change", oldBase, newBase)}
		}
		if strings.Contains(newUpper, "CHARACTER SET") || strings.Contains(newUpper, "CHARSET") {
			return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_col_charset")}
		}
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_col_null_note")}
	}

	// Fallback when column metadata wasn't provided: inspect clause keywords.
	upper := strings.ToUpper(clause)
	if strings.Contains(upper, "CHARACTER SET") || strings.Contains(upper, "CHARSET") {
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_col_charset")}
	}
	if strings.Contains(upper, "BIGINT") || strings.Contains(upper, "DECIMAL") || strings.Contains(upper, "TEXT") || strings.Contains(upper, "BLOB") {
		return OnlineDDLClauseResult{Clause: clause, Algorithm: "COPY", Lock: "SHARED", RebuildsTable: true, Reason: i18n.TLocale(loc, "dba.mysql_ddl_fallback_type")}
	}
	return OnlineDDLClauseResult{Clause: clause, Algorithm: "INPLACE", Lock: "NONE", Reason: i18n.TLocale(loc, "dba.mysql_ddl_fallback_default")}
}

func extractBaseMySQLType(colType string) string {
	fields := strings.Fields(strings.ToUpper(strings.TrimSpace(colType)))
	if len(fields) == 0 {
		return ""
	}
	t := fields[0]
	for i := 1; i < len(fields); i++ {
		if fields[i] == "UNSIGNED" || fields[i] == "ZEROFILL" {
			t += " " + fields[i]
		}
	}
	return t
}

func extractClauseMySQLType(upperClause string) string {
	// Skip MODIFY [COLUMN] col [new_col] -> look for first known type token.
	reType := regexp.MustCompile(`\b(TINYINT|SMALLINT|MEDIUMINT|INT|INTEGER|BIGINT|DECIMAL|NUMERIC|FLOAT|DOUBLE|VARCHAR|CHAR|VARBINARY|BINARY|TEXT|MEDIUMTEXT|LONGTEXT|TINYTEXT|BLOB|MEDIUMBLOB|LONGBLOB|DATETIME|TIMESTAMP|DATE|TIME|JSON|ENUM|SET)\s*(\([^)]+\))?(?:\s+(UNSIGNED|ZEROFILL))?`)
	if m := reType.FindStringSubmatch(upperClause); len(m) >= 1 {
		base := m[1]
		if base == "INTEGER" {
			base = "INT"
		}
		if len(m) >= 3 && m[2] != "" {
			base += strings.ReplaceAll(m[2], " ", "")
		}
		if len(m) >= 4 && m[3] != "" {
			base += " " + m[3]
		}
		return base
	}
	return ""
}

func bytesPerChar(charset string) int {
	switch strings.ToLower(charset) {
	case "latin1", "ascii", "binary":
		return 1
	case "utf8", "utf8mb3":
		return 3
	default:
		return 4
	}
}

func parseSemverTuple(ver string) [3]int {
	var out [3]int
	clean := strings.SplitN(strings.TrimSpace(ver), "-", 2)[0]
	parts := strings.Split(clean, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		out[i], _ = strconv.Atoi(parts[i])
	}
	return out
}

func verAtLeast(v [3]int, maj, min, pat int) bool {
	if v[0] != maj {
		return v[0] > maj
	}
	if v[1] != min {
		return v[1] > min
	}
	return v[2] >= pat
}

func worseAlgo(a, b string) string {
	rank := map[string]int{"INSTANT": 1, "INPLACE": 2, "COPY": 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func worseLock(a, b string) string {
	rank := map[string]int{"NONE": 1, "SHARED": 2, "EXCLUSIVE": 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func containsKeyword(upper, kw string) bool {
	re := regexp.MustCompile(`\b` + kw + `\b`)
	return re.MatchString(upper)
}

func splitTopLevelCommas(s string) []string {
	var out []string
	n := len(s)
	start := 0
	depth := 0
	i := 0
	for i < n {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < n {
				if q != '`' && s[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if s[i] == q {
					if i+1 < n && s[i+1] == q {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' && (i+2 == n || s[i+2] == ' ' || s[i+2] == '\t' || s[i+2] == '\r' || s[i+2] == '\n') {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				i = n
			} else {
				i += nl + 1
			}
			continue
		}
		if c == '#' {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				i = n
			} else {
				i += nl + 1
			}
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
		i++
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

// BuildOnlineCopyCommands produces sanitized (zero plaintext password) gh-ost and pt-online-schema-change CLI commands (English locale).
func BuildOnlineCopyCommands(schema, table string, alterClauses []string, meta AlterTableMetadata) (ghostCmd, ghostReason, ptOscCmd string) {
	return BuildOnlineCopyCommandsWithLocale(schema, table, alterClauses, meta, i18n.LocaleEN)
}

// BuildOnlineCopyCommandsWithLocale produces sanitized gh-ost and pt-osc CLI commands with localized skip reason.
func BuildOnlineCopyCommandsWithLocale(schema, table string, alterClauses []string, meta AlterTableMetadata, loc i18n.Locale) (ghostCmd, ghostReason, ptOscCmd string) {
	host := meta.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := meta.Port
	if port <= 0 {
		port = 3306
	}
	user := meta.User
	if user == "" {
		user = "dba_user"
	}
	alterJoined := strings.ReplaceAll(strings.Join(alterClauses, ", "), `"`, `\"`)

	// Always provide sanitized pt-online-schema-change command (--ask-pass, never password literal).
	ptOscCmd = fmt.Sprintf(
		`pt-online-schema-change --alter "%s" D=%s,t=%s,h=%s,P=%d,u=%s --ask-pass --max-load="Threads_running=25" --critical-load="Threads_running=50" --chunk-size=1000 --execute`,
		alterJoined, schema, table, host, port, user,
	)

	if meta.BinlogFormat != "" && meta.BinlogFormat != "ROW" {
		ghostReason = i18n.TLocale(loc, "dba.mysql_ghost_binlog_row", meta.BinlogFormat)
		return "", ghostReason, ptOscCmd
	}
	if !meta.HasPrimaryKey && !meta.HasNonNullUnique {
		ghostReason = i18n.TLocale(loc, "dba.mysql_ghost_no_pk", table)
		return "", ghostReason, ptOscCmd
	}

	ghostCmd = fmt.Sprintf(
		`gh-ost --host=%s --port=%d --user=%s --ask-pass --database=%s --table=%s --alter="%s" --max-load="Threads_running=25" --critical-load="Threads_running=50" --allow-on-master --cut-over=default --execute`,
		host, port, user, schema, table, alterJoined,
	)
	return ghostCmd, "", ptOscCmd
}

// ---------- MySQL Replication & GTID (D24) ----------

// MySQLReplicaWorker models one worker row from performance_schema.replication_applier_status_by_worker.
type MySQLReplicaWorker struct {
	ChannelName     string `json:"channelName"`
	WorkerID        int64  `json:"workerId"`
	ThreadID        int64  `json:"threadId,omitempty"`
	ServiceState    string `json:"serviceState"`
	LastAppliedGtid string `json:"lastAppliedGtid,omitempty"`
	LastErrorNumber int    `json:"lastErrorNumber,omitempty"`
	LastErrorMsg    string `json:"lastErrorMsg,omitempty"`
}

// MySQLConnectedReplica represents a downstream replica visible on primary via SHOW REPLICAS.
type MySQLConnectedReplica struct {
	ServerID int64  `json:"serverId"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	UUID     string `json:"uuid,omitempty"`
}

// MySQLReplInfo carries complete MySQL/MariaDB replica & GTID diagnostics.
type MySQLReplInfo struct {
	IsReplica        bool                    `json:"isReplica"`
	ChannelName      string                  `json:"channelName,omitempty"`
	SourceHost       string                  `json:"sourceHost,omitempty"`
	SourcePort       int                     `json:"sourcePort,omitempty"`
	SourceUser       string                  `json:"sourceUser,omitempty"`
	IORunning        string                  `json:"ioRunning,omitempty"`
	SQLRunning       string                  `json:"sqlRunning,omitempty"`
	SecondsBehind    *int64                  `json:"secondsBehind,omitempty"`
	LagStatus        string                  `json:"lagStatus"`
	SourceLogFile    string                  `json:"sourceLogFile,omitempty"`
	ReadSourceLogPos int64                   `json:"readSourceLogPos,omitempty"`
	RelayLogFile     string                  `json:"relayLogFile,omitempty"`
	ExecSourceLogPos int64                   `json:"execSourceLogPos,omitempty"`
	RetrievedGtidSet string                  `json:"retrievedGtidSet,omitempty"`
	ExecutedGtidSet  string                  `json:"executedGtidSet,omitempty"`
	GtidGap          string                  `json:"gtidGap,omitempty"` // GTID_SUBTRACT(Retrieved, Executed)
	LastErrno        int                     `json:"lastErrno,omitempty"`
	LastError        string                  `json:"lastError,omitempty"`
	Workers          []MySQLReplicaWorker    `json:"workers,omitempty"`
	ConnectedReplicas []MySQLConnectedReplica `json:"connectedReplicas,omitempty"`
}

// CollectMySQLReplication inspects SHOW REPLICA STATUS / SLAVE STATUS, GTID_SUBTRACT, and parallel workers.
func CollectMySQLReplication(ctx context.Context, drv driver.DBDriver) (*ReplicationReport, error) {
	db := drv.RawDB()
	rep := &ReplicationReport{
		ConnID: drv.Profile().ID,
		Engine: drv.Dialect(),
		Role:   "standalone",
		MySQL:  &MySQLReplInfo{LagStatus: i18n.T(ctx, "dba.mysql_repl_not_replica"), Workers: []MySQLReplicaWorker{}, ConnectedReplicas: []MySQLConnectedReplica{}},
	}

	rowMap, err := queryFirstRowAsStringMap(ctx, db, "SHOW REPLICA STATUS")
	if err != nil {
		// Fallback for MySQL 5.7 / MariaDB or check privilege error.
		rowMap, err = queryFirstRowAsStringMap(ctx, db, "SHOW SLAVE STATUS")
		if err != nil {
			rep.Degraded = true
			rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.mysql_repl_no_priv", err))
			rep.FixSQL = fmt.Sprintf("GRANT REPLICATION CLIENT ON *.* TO '%s'@'%%';", drv.Profile().User)
			return rep, nil
		}
	}

	if len(rowMap) > 0 {
		rep.Role = "replica"
		m := rep.MySQL
		m.IsReplica = true
		m.ChannelName = firstNonEmpty(rowMap["Channel_Name"], "default")
		m.SourceHost = firstNonEmpty(rowMap["Source_Host"], rowMap["Master_Host"])
		m.SourceUser = firstNonEmpty(rowMap["Source_User"], rowMap["Master_User"])
		if p, perr := strconv.Atoi(firstNonEmpty(rowMap["Source_Port"], rowMap["Master_Port"])); perr == nil {
			m.SourcePort = p
		}
		m.IORunning = firstNonEmpty(rowMap["Replica_IO_Running"], rowMap["Slave_IO_Running"])
		m.SQLRunning = firstNonEmpty(rowMap["Replica_SQL_Running"], rowMap["Slave_SQL_Running"])
		m.SourceLogFile = firstNonEmpty(rowMap["Source_Log_File"], rowMap["Master_Log_File"])
		m.ReadSourceLogPos, _ = strconv.ParseInt(firstNonEmpty(rowMap["Read_Source_Log_Pos"], rowMap["Read_Master_Log_Pos"]), 10, 64)
		m.RelayLogFile = rowMap["Relay_Master_Log_File"]
		m.ExecSourceLogPos, _ = strconv.ParseInt(firstNonEmpty(rowMap["Exec_Source_Log_Pos"], rowMap["Exec_Master_Log_Pos"]), 10, 64)
		m.RetrievedGtidSet = rowMap["Retrieved_Gtid_Set"]
		m.ExecutedGtidSet = rowMap["Executed_Gtid_Set"]
		m.LastErrno, _ = strconv.Atoi(rowMap["Last_Errno"])
		m.LastError = firstNonEmpty(rowMap["Last_SQL_Error"], rowMap["Last_IO_Error"], rowMap["Last_Error"])

		secStr := firstNonEmpty(rowMap["Seconds_Behind_Source"], rowMap["Seconds_Behind_Master"])
		if secStr == "" || strings.EqualFold(secStr, "NULL") {
			m.LagStatus = i18n.T(ctx, "dba.mysql_repl_stopped")
		} else if sec, serr := strconv.ParseInt(secStr, 10, 64); serr == nil {
			m.SecondsBehind = &sec
			if sec == 0 {
				m.LagStatus = i18n.T(ctx, "dba.mysql_repl_ok")
			} else {
				m.LagStatus = i18n.T(ctx, "dba.mysql_repl_lag", sec)
			}
		}

		// Server-computed GTID difference (avoid client-side GTID range arithmetic).
		if m.RetrievedGtidSet != "" || m.ExecutedGtidSet != "" {
			var diff sql.NullString
			if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(?, ?)", m.RetrievedGtidSet, m.ExecutedGtidSet).Scan(&diff); err == nil {
				m.GtidGap = strings.TrimSpace(diff.String)
			}
		}

		// Parallel applier worker table (MySQL 5.7+ / 8.0+).
		if wRows, werr := db.QueryContext(ctx, `
			SELECT
				COALESCE(CHANNEL_NAME, ''),
				WORKER_ID,
				COALESCE(THREAD_ID, 0),
				COALESCE(SERVICE_STATE, ''),
				COALESCE(LAST_APPLIED_TRANSACTION, ''),
				COALESCE(LAST_ERROR_NUMBER, 0),
				COALESCE(LAST_ERROR_MESSAGE, '')
			FROM performance_schema.replication_applier_status_by_worker
			ORDER BY WORKER_ID ASC
			LIMIT 64
		`); werr == nil {
			for wRows.Next() {
				var w MySQLReplicaWorker
				if wRows.Scan(&w.ChannelName, &w.WorkerID, &w.ThreadID, &w.ServiceState, &w.LastAppliedGtid, &w.LastErrorNumber, &w.LastErrorMsg) == nil {
					m.Workers = append(m.Workers, w)
				}
			}
			wRows.Close()
		}

		rep.ControlTemplates = []ControlScript{
			{
				Title:       i18n.T(ctx, "dba.mysql_repl_ctrl_toggle_title"),
				Description: i18n.T(ctx, "dba.mysql_repl_ctrl_toggle_desc"),
				SQL:         i18n.T(ctx, "dba.mysql_repl_ctrl_toggle_sql"),
			},
			{
				Title:       i18n.T(ctx, "dba.mysql_repl_ctrl_gtid_title"),
				Description: i18n.T(ctx, "dba.mysql_repl_ctrl_gtid_desc"),
				DangerNote:  i18n.T(ctx, "dba.mysql_repl_ctrl_gtid_danger"),
				SQL:         i18n.T(ctx, "dba.mysql_repl_ctrl_gtid_sql"),
			},
		}
		return rep, nil
	}

	// Primary / standalone: check downstream connected replicas.
	replicasQuery := "SHOW REPLICAS"
	rRows, rErr := db.QueryContext(ctx, replicasQuery)
	if rErr != nil {
		rRows, rErr = db.QueryContext(ctx, "SHOW SLAVE HOSTS")
	}
	if rErr == nil {
		cols, _ := rRows.Columns()
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rRows.Next() {
			if rRows.Scan(ptrs...) == nil {
				row := map[string]string{}
				for i, c := range cols {
					row[c] = vals[i].String
				}
				var item MySQLConnectedReplica
				item.ServerID, _ = strconv.ParseInt(row["Server_id"], 10, 64)
				item.Host = row["Host"]
				item.Port, _ = strconv.Atoi(row["Port"])
				item.UUID = firstNonEmpty(row["Replica_UUID"], row["Slave_UUID"])
				rep.MySQL.ConnectedReplicas = append(rep.MySQL.ConnectedReplicas, item)
			}
		}
		rRows.Close()
		if len(rep.MySQL.ConnectedReplicas) > 0 {
			rep.Role = "primary"
			rep.MySQL.LagStatus = i18n.T(ctx, "dba.mysql_repl_primary_lag", len(rep.MySQL.ConnectedReplicas))
		}
	}
	return rep, nil
}

func queryFirstRowAsStringMap(ctx context.Context, db *sql.DB, query string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(cols))
	for i, c := range cols {
		if vals[i].Valid {
			out[c] = vals[i].String
		}
	}
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ---------- MySQL Privilege Matrix (D19) ----------

// CollectMySQLPrivileges inspects mysql.user (never returning hash values) with fallback to SHOW GRANTS.
func CollectMySQLPrivileges(ctx context.Context, drv driver.DBDriver) (*PrivilegeMatrix, error) {
	db := drv.RawDB()
	mat := &PrivilegeMatrix{
		ConnID:   drv.Profile().ID,
		Engine:   drv.Dialect(),
		Accounts: []PrivilegeAccount{},
		Risks:    []PrivilegeRiskItem{},
	}

	rows, err := db.QueryContext(ctx, `
		SELECT
			User,
			Host,
			COALESCE(plugin, ''),
			COALESCE(LENGTH(authentication_string) = 0, 1) AS empty_pwd,
			COALESCE(account_locked, 'N'),
			COALESCE(Super_priv, 'N'),
			COALESCE(Insert_priv, 'N'),
			COALESCE(Update_priv, 'N'),
			COALESCE(Delete_priv, 'N'),
			COALESCE(Grant_priv, 'N'),
			COALESCE(Repl_slave_priv, 'N')
		FROM mysql.user
		ORDER BY User ASC, Host ASC
		LIMIT 300
	`)
	if err != nil {
		mat.Degraded = true
		mat.Warnings = append(mat.Warnings, i18n.T(ctx, "dba.mysql_priv_no_user_tbl", err))
		mat.FixSQL = fmt.Sprintf("GRANT SELECT ON mysql.* TO '%s'@'%%';", drv.Profile().User)

		var currUser string
		_ = db.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&currUser)
		var grants []string
		if gRows, gerr := db.QueryContext(ctx, "SHOW GRANTS FOR CURRENT_USER()"); gerr == nil {
			for gRows.Next() {
				var g string
				if gRows.Scan(&g) == nil {
					grants = append(grants, g)
				}
			}
			gRows.Close()
		}
		mat.Accounts = append(mat.Accounts, PrivilegeAccount{
			Name:     currUser,
			CanLogin: true,
			Summary:  strings.Join(grants, " ; "),
		})
		return mat, nil
	}
	defer rows.Close()

	for rows.Next() {
		var u, h, plugin, locked, superP, insP, updP, delP, grantP, replP string
		var emptyPwd int
		if err := rows.Scan(&u, &h, &plugin, &emptyPwd, &locked, &superP, &insP, &updP, &delP, &grantP, &replP); err != nil {
			continue
		}
		isInternal := strings.HasPrefix(u, "mysql.") || u == "debian-sys-maint"
		isLocked := strings.EqualFold(locked, "Y")
		isSuper := strings.EqualFold(superP, "Y")
		canWrite := strings.EqualFold(insP, "Y") || strings.EqualFold(updP, "Y") || strings.EqualFold(delP, "Y") || isSuper
		hasGrant := strings.EqualFold(grantP, "Y")
		isRepl := strings.EqualFold(replP, "Y")
		isEmptyPwd := emptyPwd == 1 && !isInternal && !isLocked && plugin != "auth_socket"

		subj := fmt.Sprintf("'%s'@'%s'", u, h)
		var accRisks []string
		if h == "%" && canWrite && !isLocked {
			accRisks = append(accRisks, i18n.T(ctx, "dba.mysql_priv_wildcard_tag"))
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "high",
				Subject:  subj,
				Title:    i18n.T(ctx, "dba.mysql_priv_wildcard_title", subj),
				Detail:   i18n.T(ctx, "dba.mysql_priv_wildcard_detail"),
				FixSQL:   i18n.T(ctx, "dba.mysql_priv_wildcard_fix", subj),
			})
		}
		if isEmptyPwd {
			accRisks = append(accRisks, i18n.T(ctx, "dba.mysql_priv_empty_pwd_tag"))
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "high",
				Subject:  subj,
				Title:    i18n.T(ctx, "dba.mysql_priv_empty_pwd_title", subj),
				Detail:   i18n.T(ctx, "dba.mysql_priv_empty_pwd_detail"),
				FixSQL:   fmt.Sprintf("ALTER USER %s ACCOUNT LOCK;", subj),
			})
		}
		if plugin == "mysql_native_password" && !isLocked {
			accRisks = append(accRisks, i18n.T(ctx, "dba.mysql_priv_native_pwd_tag"))
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "warn",
				Subject:  subj,
				Title:    i18n.T(ctx, "dba.mysql_priv_native_pwd_title", subj),
				Detail:   i18n.T(ctx, "dba.mysql_priv_native_pwd_detail"),
				FixSQL:   fmt.Sprintf("ALTER USER %s IDENTIFIED WITH caching_sha2_password BY '<new_strong_password>';", subj),
			})
		}
		if (isSuper || hasGrant) && !isInternal {
			accRisks = append(accRisks, "SUPER / GRANT OPTION")
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "warn",
				Subject:  subj,
				Title:    i18n.T(ctx, "dba.mysql_priv_super_title", subj),
				Detail:   i18n.T(ctx, "dba.mysql_priv_super_detail"),
			})
		}

		var capTags []string
		if isSuper {
			capTags = append(capTags, "SUPER")
		}
		if canWrite {
			capTags = append(capTags, "GLOBAL_WRITE")
		} else {
			capTags = append(capTags, "READ/SCOPED")
		}
		if hasGrant {
			capTags = append(capTags, "GRANT_OPTION")
		}
		if isRepl {
			capTags = append(capTags, "REPLICATION")
		}

		mat.Accounts = append(mat.Accounts, PrivilegeAccount{
			Name:          u,
			Host:          h,
			AuthPlugin:    plugin,
			EmptyPassword: isEmptyPwd,
			Locked:        isLocked,
			SuperOrAdmin:  isSuper,
			CanWrite:      canWrite,
			CanLogin:      !isLocked,
			Replication:   isRepl,
			GrantOption:   hasGrant,
			Summary:       strings.Join(capTags, " · "),
			Risks:         accRisks,
		})
	}
	return mat, rows.Err()
}
