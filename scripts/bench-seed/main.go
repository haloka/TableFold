// Command bench-seed creates thousands of sharded tables (up to 60,000+) in a local MySQL or PostgreSQL
// database to benchmark TableFold's catalog sync, prefix folding, FTS5 search, and cross-shard fan-out.
//
// Example:
//
//	go run ./scripts/bench-seed --dialect mysql --dsn "root:tablefold_dev@tcp(127.0.0.1:13306)/app_core" --tables 5000
//	go run ./scripts/bench-seed --dialect postgres --dsn "postgres://tablefold:tablefold_dev@127.0.0.1:15432/app_core?sslmode=disable" --tables 5000
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	dialect := flag.String("dialect", "mysql", "Target database dialect: mysql | postgres")
	dsn := flag.String("dsn", "", "Database connection string")
	totalTables := flag.Int("tables", 2000, "Total sharded tables to create (e.g. 60000)")
	workers := flag.Int("workers", 8, "Concurrent DDL workers")
	seedRows := flag.Int("rows", 5, "Sample rows to insert per wallet_transactions shard")
	dryRun := flag.Bool("dry-run", false, "Print planned table counts without connecting")
	flag.Parse()

	plan := buildTablePlan(*totalTables)
	if *dryRun {
		fmt.Printf("Dry-run plan (%s): %d tables (128 wallet_transactions, 365 daily_events, %d metric_shards)\n",
			*dialect, len(plan), max(0, len(plan)-128-365))
		return
	}
	if *dsn == "" {
		log.Fatal("--dsn is required (or pass --dry-run)")
	}

	driverName := "mysql"
	if *dialect == "postgres" {
		driverName = "pgx"
	}
	db, err := sql.Open(driverName, *dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(*workers + 2)

	ctx := context.Background()
	if err := db.PingContext(ctx); err != nil {
		log.Fatalf("ping db: %v", err)
	}

	start := time.Now()
	jobs := make(chan string, 256)
	var created atomic.Int64
	var wg sync.WaitGroup

	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tbl := range jobs {
				if err := createTable(ctx, db, *dialect, tbl, *seedRows); err != nil {
					log.Printf("create %s: %v", tbl, err)
					continue
				}
				n := created.Add(1)
				if n%500 == 0 || int(n) == len(plan) {
					log.Printf("created %d / %d tables (%.1fs)", n, len(plan), time.Since(start).Seconds())
				}
			}
		}()
	}

	for _, tbl := range plan {
		jobs <- tbl
	}
	close(jobs)
	wg.Wait()

	log.Printf("done: %d tables ready in %s", created.Load(), time.Since(start).Round(time.Millisecond))
}

func buildTablePlan(total int) []string {
	out := make([]string, 0, total)
	// 1) 128 hash-mod wallet tables
	for i := 0; i < 128 && len(out) < total; i++ {
		out = append(out, fmt.Sprintf("wallet_transactions_%03d", i))
	}
	// 2) 365 daily event log tables
	baseDate := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 365 && len(out) < total; d++ {
		out = append(out, fmt.Sprintf("daily_events_%s", baseDate.AddDate(0, 0, d).Format("20060102")))
	}
	// 3) Remaining tables as period/metric shards across multiple logical prefixes
	prefixes := []string{"metric_rollup_1m", "metric_rollup_5m", "order_ledger", "sensor_telemetry", "audit_snapshot"}
	for idx := 0; len(out) < total; idx++ {
		p := prefixes[idx%len(prefixes)]
		seq := idx / len(prefixes)
		out = append(out, fmt.Sprintf("%s_%05d", p, seq))
	}
	return out
}

func createTable(ctx context.Context, db *sql.DB, dialect, tbl string, seedRows int) error {
	var ddl string
	if dialect == "postgres" {
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS "%s" (
			id BIGINT PRIMARY KEY,
			user_id BIGINT NOT NULL,
			status VARCHAR(24) NOT NULL DEFAULT 'SETTLED',
			amount NUMERIC(18,4) NOT NULL DEFAULT 0,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`, tbl)
	} else {
		ddl = fmt.Sprintf("CREATE TABLE IF NOT EXISTS `%s` ("+
			"id BIGINT NOT NULL PRIMARY KEY, "+
			"user_id BIGINT NOT NULL, "+
			"status VARCHAR(24) NOT NULL DEFAULT 'SETTLED', "+
			"amount DECIMAL(18,4) NOT NULL DEFAULT 0, "+
			"created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, "+
			"KEY idx_user (user_id)"+
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4", tbl)
	}
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return err
	}
	if seedRows > 0 && len(tbl) > 19 && tbl[:19] == "wallet_transactions" {
		for r := 0; r < seedRows; r++ {
			id := int64(9007199254740993000) + int64(r)*17
			uid := int64(1000000 + r)
			var ins string
			if dialect == "postgres" {
				ins = fmt.Sprintf(`INSERT INTO "%s" (id, user_id, status, amount) VALUES (%d, %d, 'SETTLED', 12.3450) ON CONFLICT DO NOTHING`, tbl, id, uid)
			} else {
				ins = fmt.Sprintf("INSERT IGNORE INTO `%s` (id, user_id, status, amount) VALUES (%d, %d, 'SETTLED', 12.3450)", tbl, id, uid)
			}
			_, _ = db.ExecContext(ctx, ins)
		}
	}
	return nil
}
