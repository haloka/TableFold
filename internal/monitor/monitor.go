package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// SessionInfo represents one live database connection/query for read-only troubleshooting.
type SessionInfo struct {
	ID             int64   `json:"id"`
	OpID           string  `json:"opId,omitempty"`
	User           string  `json:"user"`
	Host           string  `json:"host"`
	AppName        string  `json:"appName,omitempty"`
	DB             string  `json:"db"`
	Command        string  `json:"command"`
	State          string  `json:"state"`
	DurationSec    float64 `json:"durationSec"`
	TxAgeSec       float64 `json:"txAgeSec,omitempty"`
	SQL            string  `json:"sql"`
	PlanSummary    string  `json:"planSummary,omitempty"`
	WaitingForLock bool    `json:"waitingForLock,omitempty"`
	ProgressDone   int64   `json:"progressDone,omitempty"`
	ProgressTotal  int64   `json:"progressTotal,omitempty"`
	BlockedBy      []int64 `json:"blockedBy,omitempty"`
}

// LockWaitInfo represents a blocking relationship between two live sessions.
type LockWaitInfo struct {
	WaiterPID   int64   `json:"waiterPid"`
	WaiterUser  string  `json:"waiterUser"`
	WaiterSQL   string  `json:"waiterSql"`
	WaitSec     float64 `json:"waitSec"`
	BlockerPID  int64   `json:"blockerPid"`
	BlockerUser string  `json:"blockerUser"`
	BlockerSQL  string  `json:"blockerSql"`
	LockObject  string  `json:"lockObject"`
	LockType    string  `json:"lockType"`
}

// MongoLiveMetrics carries best-effort real-time WiredTiger & ticket metrics collected alongside $currentOp.
type MongoLiveMetrics struct {
	ActiveOps         int     `json:"activeOps"`
	DirtyPct          float64 `json:"dirtyPct"`
	CacheUsedPct      float64 `json:"cacheUsedPct"`
	ReadTicketsAvail  int64   `json:"readTicketsAvail"`
	ReadTicketsTotal  int64   `json:"readTicketsTotal"`
	WriteTicketsAvail int64   `json:"writeTicketsAvail"`
	WriteTicketsTotal int64   `json:"writeTicketsTotal"`
	TicketSource      string  `json:"ticketSource,omitempty"`
}

// Snapshot bundles live sessions and lock waits for MonitorView.
type Snapshot struct {
	Sessions     []SessionInfo     `json:"sessions"`
	Locks        []LockWaitInfo    `json:"locks"`
	Warnings     []string          `json:"warnings,omitempty"`
	MongoMetrics *MongoLiveMetrics `json:"mongoMetrics,omitempty"`
}

// Collect inspects live sessions, long transactions, and lock blocking chains read-only.
func Collect(ctx context.Context, drv driver.DBDriver) (*Snapshot, error) {
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		return collectMySQL(ctx, drv)
	case driver.DialectPostgres:
		return collectPostgres(ctx, drv)
	case driver.DialectSQLite:
		return &Snapshot{
			Sessions: []SessionInfo{},
			Locks:    []LockWaitInfo{},
			Warnings: []string{i18n.T(ctx, "monitor.sessions_sqlite_notice")},
		}, nil
	case driver.DialectMongoDB:
		return collectMongoCurrentOp(ctx, drv)
	case driver.DialectRedis:
		return collectRedisClients(ctx, drv)
	default:
		return nil, fmt.Errorf("unsupported dialect %q", drv.Dialect())
	}
}

func collectMySQL(ctx context.Context, drv driver.DBDriver) (*Snapshot, error) {
	db := drv.RawDB()
	snap := &Snapshot{Sessions: []SessionInfo{}, Locks: []LockWaitInfo{}}

	trxAge := map[int64]float64{}
	trxRows, err := db.QueryContext(ctx, `
		SELECT trx_mysql_thread_id, TIMESTAMPDIFF(SECOND, trx_started, NOW())
		FROM information_schema.INNODB_TRX
	`)
	if err == nil {
		for trxRows.Next() {
			var pid int64
			var age float64
			if trxRows.Scan(&pid, &age) == nil {
				trxAge[pid] = age
			}
		}
		trxRows.Close()
	}

	rows, err := db.QueryContext(ctx, `
		SELECT ID, COALESCE(USER,''), COALESCE(HOST,''), COALESCE(DB,''), COALESCE(COMMAND,''), COALESCE(STATE,''), COALESCE(TIME,0), COALESCE(LEFT(INFO, 2000),'')
		FROM information_schema.PROCESSLIST
		WHERE COMMAND <> 'Daemon'
		ORDER BY CASE WHEN COMMAND = 'Sleep' THEN 1 ELSE 0 END, TIME DESC
		LIMIT 300
	`)
	if err != nil {
		return nil, fmt.Errorf("query mysql processlist: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s SessionInfo
		if err := rows.Scan(&s.ID, &s.User, &s.Host, &s.DB, &s.Command, &s.State, &s.DurationSec, &s.SQL); err != nil {
			return nil, err
		}
		if age, ok := trxAge[s.ID]; ok {
			s.TxAgeSec = age
		}
		snap.Sessions = append(snap.Sessions, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Row lock waits via sys.innodb_lock_waits (optional privilege).
	lwRows, err := db.QueryContext(ctx, `
		SELECT
			waiting_pid, COALESCE(LEFT(waiting_query, 1000),''), COALESCE(wait_age_secs, 0),
			blocking_pid, COALESCE(LEFT(blocking_query, 1000),''), COALESCE(locked_table,''), COALESCE(locked_type,'ROW')
		FROM sys.innodb_lock_waits
		ORDER BY wait_age_secs DESC
		LIMIT 100
	`)
	if err == nil {
		for lwRows.Next() {
			var lw LockWaitInfo
			if lwRows.Scan(&lw.WaiterPID, &lw.WaiterSQL, &lw.WaitSec, &lw.BlockerPID, &lw.BlockerSQL, &lw.LockObject, &lw.LockType) == nil {
				snap.Locks = append(snap.Locks, lw)
			}
		}
		lwRows.Close()
	} else {
		snap.Warnings = append(snap.Warnings, i18n.T(ctx, "monitor.sessions_mysql_innodb_no_perm"))
	}

	// Metadata lock waits via sys.schema_table_lock_waits (optional privilege).
	mdlRows, err := db.QueryContext(ctx, `
		SELECT
			waiting_pid, COALESCE(waiting_account,''), COALESCE(LEFT(waiting_query, 1000),''), COALESCE(waiting_query_secs, 0),
			blocking_pid, COALESCE(blocking_account,''), CONCAT(COALESCE(object_schema,''), '.', COALESCE(object_name,'')), COALESCE(waiting_lock_type,'MDL')
		FROM sys.schema_table_lock_waits
		LIMIT 100
	`)
	if err == nil {
		for mdlRows.Next() {
			var lw LockWaitInfo
			if mdlRows.Scan(&lw.WaiterPID, &lw.WaiterUser, &lw.WaiterSQL, &lw.WaitSec, &lw.BlockerPID, &lw.BlockerUser, &lw.LockObject, &lw.LockType) == nil {
				snap.Locks = append(snap.Locks, lw)
			}
		}
		mdlRows.Close()
	}

	return snap, nil
}

func collectPostgres(ctx context.Context, drv driver.DBDriver) (*Snapshot, error) {
	db := drv.RawDB()
	snap := &Snapshot{Sessions: []SessionInfo{}, Locks: []LockWaitInfo{}}

	rows, err := db.QueryContext(ctx, `
		SELECT
			pid,
			COALESCE(usename, ''),
			COALESCE(host(client_addr), 'local'),
			COALESCE(datname, ''),
			COALESCE(state, ''),
			COALESCE(wait_event_type || ':' || wait_event, ''),
			COALESCE(EXTRACT(EPOCH FROM (NOW() - query_start)), 0),
			COALESCE(EXTRACT(EPOCH FROM (NOW() - xact_start)), 0),
			COALESCE(LEFT(query, 2000), '')
		FROM pg_catalog.pg_stat_activity
		WHERE pid <> pg_backend_pid()
		ORDER BY CASE WHEN state = 'active' THEN 0 ELSE 1 END, query_start ASC NULLS LAST
		LIMIT 300
	`)
	if err != nil {
		return nil, fmt.Errorf("query pg_stat_activity: %w", err)
	}
	defer rows.Close()

	byPID := map[int64]SessionInfo{}
	for rows.Next() {
		var s SessionInfo
		var waitEvent string
		if err := rows.Scan(&s.ID, &s.User, &s.Host, &s.DB, &s.Command, &waitEvent, &s.DurationSec, &s.TxAgeSec, &s.SQL); err != nil {
			return nil, err
		}
		s.State = waitEvent
		snap.Sessions = append(snap.Sessions, s)
		byPID[s.ID] = s
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	lwRows, err := db.QueryContext(ctx, `
		SELECT
			a.pid,
			COALESCE(a.usename, ''),
			COALESCE(LEFT(a.query, 1000), ''),
			COALESCE(EXTRACT(EPOCH FROM (NOW() - a.query_start)), 0),
			b.pid,
			COALESCE(b.usename, ''),
			COALESCE(LEFT(b.query, 1000), ''),
			COALESCE(a.wait_event, 'Lock')
		FROM pg_catalog.pg_stat_activity a
		JOIN LATERAL unnest(pg_blocking_pids(a.pid)) AS blocker_pid ON true
		JOIN pg_catalog.pg_stat_activity b ON b.pid = blocker_pid
		LIMIT 100
	`)
	if err == nil {
		for lwRows.Next() {
			var lw LockWaitInfo
			var lockType sql.NullString
			if lwRows.Scan(&lw.WaiterPID, &lw.WaiterUser, &lw.WaiterSQL, &lw.WaitSec, &lw.BlockerPID, &lw.BlockerUser, &lw.BlockerSQL, &lockType) == nil {
				lw.LockType = strings.TrimSpace(lockType.String)
				if lw.LockType == "" {
					lw.LockType = "Lock"
				}
				snap.Locks = append(snap.Locks, lw)
			}
		}
		lwRows.Close()
	} else {
		snap.Warnings = append(snap.Warnings, i18n.T(ctx, "monitor.sessions_pg_locks_failed", err))
	}

	return snap, nil
}

func collectMongoCurrentOp(ctx context.Context, drv driver.DBDriver) (*Snapshot, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "monitor.not_mongo_driver"))
	}
	snap := &Snapshot{Sessions: []SessionInfo{}, Locks: []LockWaitInfo{}}

	runAgg := func(allUsers bool) error {
		cur, err := md.Client().Database("admin").Aggregate(ctx, bson.A{
			bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: allUsers}, {Key: "idleConnections", Value: false}}}},
			bson.D{{Key: "$match", Value: bson.D{{Key: "active", Value: true}}}},
			bson.D{{Key: "$limit", Value: 300}},
		})
		if err != nil {
			return err
		}
		defer cur.Close(ctx)
		for cur.Next(ctx) {
			var raw bson.Raw
			if cur.Decode(&raw) != nil {
				continue
			}
			opIDStr := ""
			var opNum int64
			if rv, err := raw.LookupErr("opid"); err == nil {
				switch rv.Type {
				case bson.TypeString:
					opIDStr = rv.StringValue()
				case bson.TypeInt32, bson.TypeInt64:
					opNum, _ = rv.AsInt64OK()
					opIDStr = fmt.Sprintf("%d", opNum)
				}
			}
			secRun, _ := raw.Lookup("secs_running").AsFloat64OK()
			clientAddr, _ := raw.Lookup("client").StringValueOK()
			appName, _ := raw.Lookup("appName").StringValueOK()
			ns, _ := raw.Lookup("ns").StringValueOK()
			opType, _ := raw.Lookup("op").StringValueOK()
			planSum, _ := raw.Lookup("planSummary").StringValueOK()
			waitingLock, _ := raw.Lookup("waitingForLock").BooleanOK()
			desc, _ := raw.Lookup("desc").StringValueOK()
			cmdStr := ""
			if cmdRV, err := raw.LookupErr("command"); err == nil && cmdRV.Type == bson.TypeEmbeddedDocument {
				if ej, merr := driver.BSONValueToCanonicalEJSON(cmdRV); merr == nil {
					if len(ej) > 1200 {
						ej = ej[:1197] + "..."
					}
					cmdStr = ej
				}
			}
			var pDone, pTotal int64
			if pRV, err := raw.LookupErr("progress"); err == nil && pRV.Type == bson.TypeEmbeddedDocument {
				pDone, _ = pRV.Document().Lookup("done").AsInt64OK()
				pTotal, _ = pRV.Document().Lookup("total").AsInt64OK()
			}
			stateStr := opType
			if waitingLock {
				stateStr = "WaitingForLock"
			} else if desc != "" && stateStr == "" {
				stateStr = desc
			}
			snap.Sessions = append(snap.Sessions, SessionInfo{
				ID:             opNum,
				OpID:           opIDStr,
				User:           appName,
				Host:           clientAddr,
				AppName:        appName,
				DB:             ns,
				Command:        opType,
				State:          stateStr,
				DurationSec:    secRun,
				SQL:            cmdStr,
				PlanSummary:    planSum,
				WaitingForLock: waitingLock,
				ProgressDone:   pDone,
				ProgressTotal:  pTotal,
			})
		}
		return cur.Err()
	}

	if err := runAgg(true); err != nil {
		snap.Warnings = append(snap.Warnings, i18n.T(ctx, "monitor.mongo_currentop_degraded"))
		if err2 := runAgg(false); err2 != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "monitor.mongo_currentop_failed"), err)
		}
	}

	metrics := &MongoLiveMetrics{ActiveOps: len(snap.Sessions)}
	ssCtx, ssCancel := context.WithTimeout(ctx, 2*time.Second)
	var ss bson.Raw
	if err := md.Client().Database("admin").RunCommand(ssCtx, bson.D{{Key: "serverStatus", Value: 1}}).Decode(&ss); err == nil {
		if wtRV, err := ss.LookupErr("wiredTiger"); err == nil && wtRV.Type == bson.TypeEmbeddedDocument {
			wtDoc := wtRV.Document()
			if cacheRV, err := wtDoc.LookupErr("cache"); err == nil && cacheRV.Type == bson.TypeEmbeddedDocument {
				cDoc := cacheRV.Document()
				maxBytes, _ := cDoc.Lookup("maximum bytes configured").AsFloat64OK()
				usedBytes, _ := cDoc.Lookup("bytes currently in the cache").AsFloat64OK()
				dirtyBytes, _ := cDoc.Lookup("tracked dirty bytes in the cache").AsFloat64OK()
				if maxBytes > 0 {
					metrics.DirtyPct = (dirtyBytes / maxBytes) * 100
					metrics.CacheUsedPct = (usedBytes / maxBytes) * 100
				}
			}
			if ctRV, err := wtDoc.LookupErr("concurrentTransactions"); err == nil && ctRV.Type == bson.TypeEmbeddedDocument {
				ctDoc := ctRV.Document()
				if rRV, err := ctDoc.LookupErr("read"); err == nil && rRV.Type == bson.TypeEmbeddedDocument {
					metrics.ReadTicketsAvail, _ = rRV.Document().Lookup("available").AsInt64OK()
					metrics.ReadTicketsTotal, _ = rRV.Document().Lookup("totalTickets").AsInt64OK()
				}
				if wRV, err := ctDoc.LookupErr("write"); err == nil && wRV.Type == bson.TypeEmbeddedDocument {
					metrics.WriteTicketsAvail, _ = wRV.Document().Lookup("available").AsInt64OK()
					metrics.WriteTicketsTotal, _ = wRV.Document().Lookup("totalTickets").AsInt64OK()
				}
				metrics.TicketSource = "wiredTiger.concurrentTransactions"
			}
		}
		if qRV, err := ss.LookupErr("queues"); err == nil && qRV.Type == bson.TypeEmbeddedDocument {
			if exRV, err := qRV.Document().LookupErr("execution"); err == nil && exRV.Type == bson.TypeEmbeddedDocument {
				exDoc := exRV.Document()
				if rRV, err := exDoc.LookupErr("read"); err == nil && rRV.Type == bson.TypeEmbeddedDocument {
					metrics.ReadTicketsAvail, _ = rRV.Document().Lookup("available").AsInt64OK()
					metrics.ReadTicketsTotal, _ = rRV.Document().Lookup("totalTickets").AsInt64OK()
				}
				if wRV, err := exDoc.LookupErr("write"); err == nil && wRV.Type == bson.TypeEmbeddedDocument {
					metrics.WriteTicketsAvail, _ = wRV.Document().Lookup("available").AsInt64OK()
					metrics.WriteTicketsTotal, _ = wRV.Document().Lookup("totalTickets").AsInt64OK()
				}
				metrics.TicketSource = "queues.execution"
			}
		}
	}
	ssCancel()
	snap.MongoMetrics = metrics
	return snap, nil
}

func collectRedisClients(ctx context.Context, drv driver.DBDriver) (*Snapshot, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "monitor.not_redis_driver"))
	}
	raw, err := rd.Client().ClientList(ctx).Result()
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Sessions: []SessionInfo{}, Locks: []LockWaitInfo{}}
	obufCount := 0
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		kv := map[string]string{}
		for _, tok := range strings.Fields(line) {
			k, v, ok := strings.Cut(tok, "=")
			if ok {
				kv[k] = v
			}
		}
		id, _ := strconv.ParseInt(kv["id"], 10, 64)
		idleSec, _ := strconv.ParseFloat(kv["idle"], 64)
		omem, _ := strconv.ParseInt(kv["omem"], 10, 64)
		if omem > 0 {
			obufCount++
		}
		flags := kv["flags"]
		state := flags
		if kv["sub"] != "" && kv["sub"] != "0" {
			state += " sub=" + kv["sub"]
		}
		if kv["multi"] != "" && kv["multi"] != "-1" {
			state += " multi=" + kv["multi"]
		}
		snap.Sessions = append(snap.Sessions, SessionInfo{
			ID:          id,
			User:        kv["user"],
			Host:        kv["addr"],
			AppName:     kv["name"],
			DB:          "db" + kv["db"],
			Command:     kv["cmd"],
			State:       strings.TrimSpace(state),
			DurationSec: idleSec,
			SQL:         line,
		})
	}
	if obufCount > 0 {
		snap.Warnings = append(snap.Warnings, i18n.T(ctx, "monitor.redis_obuf_warn", obufCount))
	}
	return snap, nil
}
