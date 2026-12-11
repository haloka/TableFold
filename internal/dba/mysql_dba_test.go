package dba

import (
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestParseInnoDBDeadlock_MySQL80_FiveSamples(t *testing.T) {
	samples := []struct {
		name         string
		raw          string
		wantVictim   int
		wantTx1Holds int
		wantTx2Holds int
		wantWait1    string
		wantWait2    string
		wantTable    string
	}{
		{
			name: "8.0-classic-reverse-update-rec-not-gap",
			wantVictim: 2, wantTx1Holds: 1, wantTx2Holds: 1,
			wantWait1: "X,REC_NOT_GAP", wantWait2: "X,REC_NOT_GAP", wantTable: "orders_0094",
			raw: `=====================================
2026-12-08 09:42:17 0x7f312c100700 INNODB MONITOR OUTPUT
=====================================
------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 09:42:17 0x7f312c100700
*** (1) TRANSACTION:
TRANSACTION 18492014, ACTIVE 2 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1136, 2 row lock(s), undo log entries 1
MySQL thread id 41289, OS thread handle 139848520001280, query id 99124810 192.0.2.44 app_order updating
UPDATE orders_0094 SET status = 3 WHERE id = 900102
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 48 page no 192 n bits 88 index PRIMARY of table ` + "`prod_orders`.`orders_0094`" + ` trx id 18492014 lock_mode X locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 48 page no 192 n bits 88 index PRIMARY of table ` + "`prod_orders`.`orders_0094`" + ` trx id 18492014 lock_mode X locks rec but not gap waiting
*** (2) TRANSACTION:
TRANSACTION 18492019, ACTIVE 1 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1136, 2 row lock(s), undo log entries 1
MySQL thread id 41302, OS thread handle 139848519739136, query id 99124899 192.0.2.51 app_pay updating
UPDATE orders_0094 SET status = 5 WHERE id = 900101
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 48 page no 192 n bits 88 index PRIMARY of table ` + "`prod_orders`.`orders_0094`" + ` trx id 18492019 lock_mode X locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 48 page no 192 n bits 88 index PRIMARY of table ` + "`prod_orders`.`orders_0094`" + ` trx id 18492019 lock_mode X locks rec but not gap waiting
*** WE ROLL BACK TRANSACTION (2)
------------
TRANSACTIONS
------------
Trx id counter 18492050
`,
		},
		{
			name: "8.0-gap-and-insert-intention",
			wantVictim: 1, wantTx1Holds: 1, wantTx2Holds: 1,
			wantWait1: "X,GAP,INSERT_INTENTION", wantWait2: "X,GAP,INSERT_INTENTION", wantTable: "tx_ledger",
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 08:11:03 0x7f1100221700
*** (1) TRANSACTION:
TRANSACTION 90012, ACTIVE 4 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 2 lock struct(s), heap size 1136, 1 row lock(s)
MySQL thread id 101, OS thread handle 139711100022, query id 55101 192.0.2.4 svc_ledger update
INSERT INTO tx_ledger(biz_no, amount) VALUES ('B991', 120)
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 12 page no 8 index uk_biz of table ` + "`fin`.`tx_ledger`" + ` trx id 90012 lock_mode X locks gap before rec
Record lock, heap no 4 PHYSICAL RECORD: n_fields 2; compact format; info bits 0
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 12 page no 8 index uk_biz of table ` + "`fin`.`tx_ledger`" + ` trx id 90012 lock_mode X locks gap before rec insert intention waiting
*** (2) TRANSACTION:
TRANSACTION 90013, ACTIVE 3 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 2 lock struct(s), heap size 1136, 1 row lock(s)
MySQL thread id 102, OS thread handle 139711100088, query id 55109 192.0.2.5 svc_ledger update
INSERT INTO tx_ledger(biz_no, amount) VALUES ('B992', 240)
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 12 page no 8 index uk_biz of table ` + "`fin`.`tx_ledger`" + ` trx id 90013 lock_mode X locks gap before rec
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 12 page no 8 index uk_biz of table ` + "`fin`.`tx_ledger`" + ` trx id 90013 lock_mode X locks gap before rec insert intention waiting
*** WE ROLL BACK TRANSACTION (1)
------------
TRANSACTIONS
`,
		},
		{
			name: "8.0-unique-duplicate-s-lock-escalation",
			wantVictim: 2, wantTx1Holds: 1, wantTx2Holds: 1,
			wantWait1: "X,GAP,INSERT_INTENTION", wantWait2: "S (Next-Key)", wantTable: "users",
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 07:05:44 0x7f99100
*** (1) TRANSACTION:
TRANSACTION 441100, ACTIVE 1 sec fetching rows
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1136, 2 row lock(s)
MySQL thread id 811, OS thread handle 140111, query id 7112 localhost root update
INSERT INTO users(id, email) VALUES (10, 'a@b.com')
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 9 page no 4 index uniq_email of table ` + "`auth`.`users`" + ` trx id 441100 lock_mode X
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 9 page no 4 index uniq_email of table ` + "`auth`.`users`" + ` trx id 441100 lock_mode X locks gap before rec insert intention waiting
*** (2) TRANSACTION:
TRANSACTION 441101, ACTIVE 1 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1136, 1 row lock(s)
MySQL thread id 812, OS thread handle 140112, query id 7115 127.0.0.1 root update
INSERT IGNORE INTO users(id, email) VALUES (11, 'a@b.com')
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 9 page no 4 index uniq_email of table ` + "`auth`.`users`" + ` trx id 441101 lock_mode S locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 9 page no 4 index uniq_email of table ` + "`auth`.`users`" + ` trx id 441101 lock_mode S waiting
*** WE ROLL BACK TRANSACTION (2)
------------
FILE I/O
`,
		},
		{
			name: "8.0-fk-shared-parent-lock-multiline-sql",
			wantVictim: 1, wantTx1Holds: 1, wantTx2Holds: 1,
			wantWait1: "S,REC_NOT_GAP", wantWait2: "X,REC_NOT_GAP", wantTable: "accounts",
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 06:15:10 0x7f1122
*** (1) TRANSACTION:
TRANSACTION 778801, ACTIVE 5 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 4 lock struct(s), heap size 1136, 3 row lock(s), undo log entries 2
MySQL thread id 501, OS thread handle 9911, query id 12345 203.0.113.9 billing_svc update
INSERT INTO invoice_items (account_id, amount)
VALUES (42, 9900)
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 31 page no 7 index PRIMARY of table ` + "`billing`.`accounts`" + ` trx id 778801 lock_mode S locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 31 page no 7 index PRIMARY of table ` + "`billing`.`accounts`" + ` trx id 778801 lock_mode S locks rec but not gap waiting
*** (2) TRANSACTION:
TRANSACTION 778802, ACTIVE 4 sec updating or deleting
mysql tables in use 1, locked 1
LOCK WAIT 2 lock struct(s), heap size 1136, 1 row lock(s)
MySQL thread id 502, OS thread handle 9912, query id 12346 203.0.113.10 admin updating
UPDATE accounts SET status = 'CLOSED' WHERE id = 42
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 31 page no 7 index PRIMARY of table ` + "`billing`.`accounts`" + ` trx id 778802 lock_mode S locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 31 page no 7 index PRIMARY of table ` + "`billing`.`accounts`" + ` trx id 778802 lock_mode X locks rec but not gap waiting
*** WE ROLL BACK TRANSACTION (1)
------------
TRANSACTIONS
`,
		},
		{
			name: "8.0-partitioned-table-next-key",
			wantVictim: 2, wantTx1Holds: 0, wantTx2Holds: 1,
			wantWait1: "X (Next-Key)", wantWait2: "X (Next-Key)", wantTable: "events",
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 05:00:01 0x7f1133
*** (1) TRANSACTION:
TRANSACTION 881001, ACTIVE 0 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 2 lock struct(s), heap size 1136, 1 row lock(s)
MySQL thread id 601, OS thread handle 8811, query id 20001 198.51.100.8 worker updating
DELETE FROM events WHERE tenant_id = 7 AND created_at = '2026-12-01'
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 80 page no 55 n bits 72 index idx_tenant of table ` + "`log`.`events`" + ` /* Partition ` + "`p202612`" + ` */ trx id 881001 lock_mode X waiting
*** (2) TRANSACTION:
TRANSACTION 881002, ACTIVE 0 sec updating or deleting
mysql tables in use 1, locked 1
3 lock struct(s), heap size 1136, 2 row lock(s)
MySQL thread id 602, OS thread handle 8812, query id 20002 198.51.100.9 worker updating
DELETE FROM events WHERE tenant_id = 8 AND created_at = '2026-12-01'
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 80 page no 55 n bits 72 index idx_tenant of table ` + "`log`.`events`" + ` /* Partition ` + "`p202612`" + ` */ trx id 881002 lock_mode X
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 80 page no 55 n bits 72 index idx_tenant of table ` + "`log`.`events`" + ` /* Partition ` + "`p202612`" + ` */ trx id 881002 lock_mode X waiting
*** WE ROLL BACK TRANSACTION (2)
------------
BUFFER POOL AND MEMORY
`,
		},
	}

	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := ParseInnoDBDeadlock(tc.raw)
			if err != nil {
				t.Fatalf("ParseInnoDBDeadlock err: %v", err)
			}
			if !rep.HasDeadlock {
				t.Fatalf("expected HasDeadlock=true")
			}
			if rep.VictimTx != tc.wantVictim {
				t.Fatalf("victim=%d, want %d", rep.VictimTx, tc.wantVictim)
			}
			if len(rep.Transactions) != 2 {
				t.Fatalf("tx len=%d, want 2", len(rep.Transactions))
			}
			tx1, tx2 := rep.Transactions[0], rep.Transactions[1]
			if len(tx1.Holds) != tc.wantTx1Holds || len(tx2.Holds) != tc.wantTx2Holds {
				t.Fatalf("holds counts=(%d,%d), want (%d,%d)", len(tx1.Holds), len(tx2.Holds), tc.wantTx1Holds, tc.wantTx2Holds)
			}
			if tx1.Waits == nil || tx1.Waits.LockMode != tc.wantWait1 {
				t.Fatalf("tx1 waits=%v, want %q", tx1.Waits, tc.wantWait1)
			}
			if tx2.Waits == nil || tx2.Waits.LockMode != tc.wantWait2 {
				t.Fatalf("tx2 waits=%v, want %q", tx2.Waits, tc.wantWait2)
			}
			if tx2.Waits.Table != tc.wantTable {
				t.Fatalf("table=%q, want %q", tx2.Waits.Table, tc.wantTable)
			}
			if tc.name == "8.0-partitioned-table-next-key" && tx2.Waits.Partition != "p202612" {
				t.Fatalf("expected partition p202612, got %q", tx2.Waits.Partition)
			}
		})
	}
}

func TestParseInnoDBDeadlock_MySQL84_FiveSamples(t *testing.T) {
	samples := []struct {
		name         string
		raw          string
		wantVictim   int
		wantTx1Holds int
		wantTx2Holds int
	}{
		{
			name: "8.4-both-tx-holds-table-ix-and-record",
			wantVictim: 2, wantTx1Holds: 2, wantTx2Holds: 1,
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 10:01:22 140318229112576
*** (1) TRANSACTION:
TRANSACTION 209911, ACTIVE 3 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 4 lock struct(s), heap size 1128, 3 row lock(s), undo log entries 1
MySQL thread id 91, OS thread handle 140318229112576, query id 8801 198.51.100.10 svc_a updating
UPDATE inventory SET qty = qty - 1 WHERE sku_id = 5002
*** (1) HOLDS THE LOCK(S):
TABLE LOCK table ` + "`shop`.`inventory`" + ` trx id 209911 lock mode IX
RECORD LOCKS space id 55 page no 14 n bits 80 index PRIMARY of table ` + "`shop`.`inventory`" + ` trx id 209911 lock_mode X locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 55 page no 14 n bits 80 index PRIMARY of table ` + "`shop`.`inventory`" + ` trx id 209911 lock_mode X locks rec but not gap waiting
*** (2) TRANSACTION:
TRANSACTION 209912, ACTIVE 2 sec updating or deleting
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1128, 2 row lock(s), undo log entries 1
MySQL thread id 92, OS thread handle 140318229374720, query id 8802 198.51.100.11 svc_b updating
UPDATE inventory SET qty = qty - 2 WHERE sku_id = 5001
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 55 page no 14 n bits 80 index PRIMARY of table ` + "`shop`.`inventory`" + ` trx id 209912 lock_mode X locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 55 page no 14 n bits 80 index PRIMARY of table ` + "`shop`.`inventory`" + ` trx id 209912 lock_mode X locks rec but not gap waiting
*** WE ROLL BACK TRANSACTION (2)
------------
TRANSACTIONS
`,
		},
		{
			name: "8.4-secondary-idx-to-pk-cross",
			wantVictim: 1, wantTx1Holds: 1, wantTx2Holds: 1,
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 10:12:40 140318230001
*** (1) TRANSACTION:
TRANSACTION 33001, ACTIVE 1 sec fetching rows
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1128, 4 row lock(s)
MySQL thread id 301, OS thread handle 140318230001, query id 4412 203.0.113.5 app updating
UPDATE coupons SET state = 2 WHERE code = 'VIP50'
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 19 page no 6 n bits 96 index idx_code of table ` + "`promo`.`coupons`" + ` trx id 33001 lock_mode X locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 19 page no 4 n bits 96 index PRIMARY of table ` + "`promo`.`coupons`" + ` trx id 33001 lock_mode X locks rec but not gap waiting
*** (2) TRANSACTION:
TRANSACTION 33002, ACTIVE 1 sec updating or deleting
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1128, 2 row lock(s)
MySQL thread id 302, OS thread handle 140318230099, query id 4419 203.0.113.6 app updating
UPDATE coupons SET code = 'VIP51' WHERE id = 8801
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 19 page no 4 n bits 96 index PRIMARY of table ` + "`promo`.`coupons`" + ` trx id 33002 lock_mode X locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 19 page no 6 n bits 96 index idx_code of table ` + "`promo`.`coupons`" + ` trx id 33002 lock_mode X locks rec but not gap waiting
*** WE ROLL BACK TRANSACTION (1)
------------
TRANSACTIONS
`,
		},
		{
			name: "8.4-gap-insert-dual-delete-range",
			wantVictim: 2, wantTx1Holds: 1, wantTx2Holds: 1,
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 10:20:11 1404111122
*** (1) TRANSACTION:
TRANSACTION 512001, ACTIVE 0 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 2 lock struct(s), heap size 1128, 1 row lock(s)
MySQL thread id 701, OS thread handle 1404111122, query id 9011 app-pod-1 app_rw update
INSERT INTO jobs_queue (shard, seq) VALUES (4, 1005)
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 21 page no 9 n bits 72 index idx_shard_seq of table ` + "`worker`.`jobs_queue`" + ` trx id 512001 lock_mode X locks gap before rec
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 21 page no 9 n bits 72 index idx_shard_seq of table ` + "`worker`.`jobs_queue`" + ` trx id 512001 lock_mode X locks gap before rec insert intention waiting
*** (2) TRANSACTION:
TRANSACTION 512002, ACTIVE 0 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 2 lock struct(s), heap size 1128, 1 row lock(s)
MySQL thread id 702, OS thread handle 1404111250, query id 9014 app-pod-2 app_rw update
INSERT INTO jobs_queue (shard, seq) VALUES (4, 1006)
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 21 page no 9 n bits 72 index idx_shard_seq of table ` + "`worker`.`jobs_queue`" + ` trx id 512002 lock_mode X locks gap before rec
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 21 page no 9 n bits 72 index idx_shard_seq of table ` + "`worker`.`jobs_queue`" + ` trx id 512002 lock_mode X locks gap before rec insert intention waiting
*** WE ROLL BACK TRANSACTION (2)
------------
TRANSACTIONS
`,
		},
		{
			name: "8.4-on-duplicate-key-update",
			wantVictim: 1, wantTx1Holds: 1, wantTx2Holds: 1,
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 10:33:09 140998811
*** (1) TRANSACTION:
TRANSACTION 61881, ACTIVE 1 sec fetching rows
mysql tables in use 1, locked 1
LOCK WAIT 4 lock struct(s), heap size 1128, 3 row lock(s)
MySQL thread id 1201, OS thread handle 140998811, query id 6101 198.51.100.2 api update
INSERT INTO counters(k, v) VALUES ('k1', 1) ON DUPLICATE KEY UPDATE v = v + 1
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 44 page no 11 n bits 72 index PRIMARY of table ` + "`metrics`.`counters`" + ` trx id 61881 lock_mode S locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 44 page no 11 n bits 72 index PRIMARY of table ` + "`metrics`.`counters`" + ` trx id 61881 lock_mode X waiting
*** (2) TRANSACTION:
TRANSACTION 61882, ACTIVE 1 sec inserting
mysql tables in use 1, locked 1
LOCK WAIT 4 lock struct(s), heap size 1128, 2 row lock(s)
MySQL thread id 1202, OS thread handle 140998822, query id 6105 198.51.100.3 api update
INSERT INTO counters(k, v) VALUES ('k1', 2) ON DUPLICATE KEY UPDATE v = v + 2
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 44 page no 11 n bits 72 index PRIMARY of table ` + "`metrics`.`counters`" + ` trx id 61882 lock_mode S locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 44 page no 11 n bits 72 index PRIMARY of table ` + "`metrics`.`counters`" + ` trx id 61882 lock_mode X waiting
*** WE ROLL BACK TRANSACTION (1)
------------
TRANSACTIONS
`,
		},
		{
			name: "8.4-batch-select-for-update-sorted-vs-unsorted",
			wantVictim: 2, wantTx1Holds: 2, wantTx2Holds: 1,
			raw: `------------------------
LATEST DETECTED DEADLOCK
------------------------
2026-12-08 10:45:55 140778899
*** (1) TRANSACTION:
TRANSACTION 990011, ACTIVE 6 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 5 lock struct(s), heap size 1128, 12 row lock(s), undo log entries 4
MySQL thread id 4001, OS thread handle 140778899, query id 81001 198.51.100.20 batch executing
SELECT id, balance FROM wallets WHERE id IN (101, 205) FOR UPDATE
*** (1) HOLDS THE LOCK(S):
TABLE LOCK table ` + "`pay`.`wallets`" + ` trx id 990011 lock mode IX
RECORD LOCKS space id 77 page no 301 n bits 104 index PRIMARY of table ` + "`pay`.`wallets`" + ` trx id 990011 lock_mode X locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 77 page no 302 n bits 104 index PRIMARY of table ` + "`pay`.`wallets`" + ` trx id 990011 lock_mode X locks rec but not gap waiting
*** (2) TRANSACTION:
TRANSACTION 990012, ACTIVE 5 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 4 lock struct(s), heap size 1128, 5 row lock(s)
MySQL thread id 4002, OS thread handle 140778905, query id 81009 198.51.100.21 batch executing
SELECT id, balance FROM wallets WHERE id IN (205, 101) FOR UPDATE
*** (2) HOLDS THE LOCK(S):
RECORD LOCKS space id 77 page no 302 n bits 104 index PRIMARY of table ` + "`pay`.`wallets`" + ` trx id 990012 lock_mode X locks rec but not gap
*** (2) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS space id 77 page no 301 n bits 104 index PRIMARY of table ` + "`pay`.`wallets`" + ` trx id 990012 lock_mode X locks rec but not gap waiting
*** WE ROLL BACK TRANSACTION (2)
------------
TRANSACTIONS
`,
		},
	}

	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := ParseInnoDBDeadlock(tc.raw)
			if err != nil {
				t.Fatalf("err: %v", err)
			}
			if !rep.HasDeadlock || len(rep.Transactions) != 2 {
				t.Fatalf("unexpected parse result: %+v", rep)
			}
			if rep.VictimTx != tc.wantVictim {
				t.Fatalf("victim=%d, want %d", rep.VictimTx, tc.wantVictim)
			}
			if len(rep.Transactions[0].Holds) != tc.wantTx1Holds || len(rep.Transactions[1].Holds) != tc.wantTx2Holds {
				t.Fatalf("holds=(%d,%d), want (%d,%d)", len(rep.Transactions[0].Holds), len(rep.Transactions[1].Holds), tc.wantTx1Holds, tc.wantTx2Holds)
			}
			if !rep.Transactions[tc.wantVictim-1].IsVictim {
				t.Fatalf("victim tx %d IsVictim not set", tc.wantVictim)
			}
		})
	}
}

func TestParseInnoDBDeadlock_NoDeadlockAndMetrics(t *testing.T) {
	status := `
------------
TRANSACTIONS
------------
Trx id counter 100
History list length 1450200
---
LOG
---
Log sequence number          9821040000
Last checkpoint at           9100000000
`
	rep, err := ParseInnoDBDeadlock(status)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HasDeadlock {
		t.Fatalf("expected HasDeadlock=false")
	}
	hll, lsn, ckpt := ParseInnoDBMetrics(status)
	if hll == nil || *hll != 1450200 {
		t.Fatalf("expected HLL=1450200, got %v", hll)
	}
	if lsn == nil || *lsn != 9821040000 || ckpt == nil || *ckpt != 9100000000 {
		t.Fatalf("unexpected LSN/ckpt: %v / %v", lsn, ckpt)
	}
}

func TestAnalyzeMySQLAlterDDL_AllRules(t *testing.T) {
	baseMeta := AlterTableMetadata{
		ServerVersion:    "8.0.36",
		TotalRowVersions: 4,
		TableBytes:       2 * (1 << 30), // 2 GB
		EstimatedRows:    12_000_000,
		BinlogFormat:     "ROW",
		HasPrimaryKey:    true,
		Env:              driver.EnvProd,
		Host:             "192.0.2.15",
		Port:             3306,
		User:             "dba_ro",
		Columns: map[string]driver.ColumnMeta{
			"title":   {Name: "title", Type: "varchar(50)", Nullable: false},
			"summary": {Name: "summary", Type: "varchar(100)", Nullable: true},
			"amount":  {Name: "amount", Type: "int", Nullable: false},
		},
	}

	cases := []struct {
		name        string
		sql         string
		meta        AlterTableMetadata
		wantAlgo    string
		wantLock    string
		wantBlocked bool
		wantGhost   bool
	}{
		{
			name:     "8.0.36 add trailing column -> INSTANT",
			sql:      "ALTER TABLE prod_orders.orders ADD COLUMN trace_id VARCHAR(64) NULL;",
			meta:     baseMeta,
			wantAlgo: "INSTANT", wantLock: "NONE",
		},
		{
			name:     "8.0.36 add column FIRST -> INSTANT (>=8.0.29)",
			sql:      "ALTER TABLE orders ADD COLUMN seq BIGINT NOT NULL DEFAULT 0 FIRST;",
			meta:     baseMeta,
			wantAlgo: "INSTANT", wantLock: "NONE",
		},
		{
			name:     "8.0.25 add column AFTER -> INPLACE (<8.0.29)",
			sql:      "ALTER TABLE orders ADD COLUMN seq BIGINT NOT NULL DEFAULT 0 AFTER id;",
			meta:     func() AlterTableMetadata { m := baseMeta; m.ServerVersion = "8.0.25"; return m }(),
			wantAlgo: "INPLACE", wantLock: "NONE",
		},
		{
			name:     "row versions >= 64 -> INSTANT falls back to INPLACE",
			sql:      "ALTER TABLE orders ADD COLUMN note VARCHAR(32) NULL;",
			meta:     func() AlterTableMetadata { m := baseMeta; m.TotalRowVersions = 64; return m }(),
			wantAlgo: "INPLACE", wantLock: "NONE",
		},
		{
			name:     "8.0.36 drop column -> INSTANT",
			sql:      "ALTER TABLE orders DROP COLUMN legacy_flag;",
			meta:     baseMeta,
			wantAlgo: "INSTANT", wantLock: "NONE",
		},
		{
			name:     "8.0.25 drop column -> INPLACE",
			sql:      "ALTER TABLE orders DROP COLUMN legacy_flag;",
			meta:     func() AlterTableMetadata { m := baseMeta; m.ServerVersion = "8.0.25"; return m }(),
			wantAlgo: "INPLACE", wantLock: "NONE",
		},
		{
			name:     "rename column -> INSTANT",
			sql:      "ALTER TABLE orders RENAME COLUMN old_c TO new_c;",
			meta:     baseMeta,
			wantAlgo: "INSTANT", wantLock: "NONE",
		},
		{
			name:     "set default -> INSTANT",
			sql:      "ALTER TABLE orders ALTER COLUMN amount SET DEFAULT 100;",
			meta:     baseMeta,
			wantAlgo: "INSTANT", wantLock: "NONE",
		},
		{
			name:     "add secondary index -> INPLACE NONE",
			sql:      "ALTER TABLE orders ADD INDEX idx_created (created_at, status);",
			meta:     baseMeta,
			wantAlgo: "INPLACE", wantLock: "NONE",
		},
		{
			name:     "add fulltext index -> INPLACE SHARED",
			sql:      "ALTER TABLE orders ADD FULLTEXT INDEX ft_note (note);",
			meta:     baseMeta,
			wantAlgo: "INPLACE", wantLock: "SHARED",
		},
		{
			name:     "varchar(50)->varchar(60) within 255B -> INPLACE NONE",
			sql:      "ALTER TABLE orders MODIFY COLUMN title VARCHAR(60) NOT NULL;",
			meta:     baseMeta,
			wantAlgo: "INPLACE", wantLock: "NONE",
		},
		{
			name:        "varchar(50)->varchar(100) crosses 255B in utf8mb4 -> COPY SHARED + PROD block + gh-ost",
			sql:         "ALTER TABLE orders MODIFY COLUMN title VARCHAR(100) NOT NULL;",
			meta:        baseMeta,
			wantAlgo:    "COPY", wantLock: "SHARED", wantBlocked: true, wantGhost: true,
		},
		{
			name:        "varchar(100)->varchar(200) stays >255B -> INPLACE NONE",
			sql:         "ALTER TABLE orders MODIFY COLUMN summary VARCHAR(200) NULL;",
			meta:        baseMeta,
			wantAlgo:    "INPLACE", wantLock: "NONE",
		},
		{
			name:        "int -> bigint -> COPY SHARED + PROD block",
			sql:         "ALTER TABLE orders MODIFY COLUMN amount BIGINT NOT NULL;",
			meta:        baseMeta,
			wantAlgo:    "COPY", wantLock: "SHARED", wantBlocked: true, wantGhost: true,
		},
		{
			name:        "CONVERT TO CHARACTER SET -> COPY SHARED + binlog STATEMENT suppresses gh-ost",
			sql:         "ALTER TABLE orders CONVERT TO CHARACTER SET utf8mb4;",
			meta:        func() AlterTableMetadata { m := baseMeta; m.BinlogFormat = "STATEMENT"; return m }(),
			wantAlgo:    "COPY", wantLock: "SHARED", wantBlocked: true, wantGhost: false,
		},
		{
			name:        "int -> bigint without PK suppresses gh-ost",
			sql:         "ALTER TABLE orders MODIFY COLUMN amount BIGINT NOT NULL;",
			meta:        func() AlterTableMetadata { m := baseMeta; m.HasPrimaryKey = false; return m }(),
			wantAlgo:    "COPY", wantLock: "SHARED", wantBlocked: true, wantGhost: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := AnalyzeMySQLAlterDDL("prod_orders", tc.sql, tc.meta)
			if err != nil {
				t.Fatalf("AnalyzeMySQLAlterDDL err: %v", err)
			}
			if res.OverallAlgorithm != tc.wantAlgo || res.OverallLock != tc.wantLock {
				t.Fatalf("got (%s, %s), want (%s, %s); clauses=%+v", res.OverallAlgorithm, res.OverallLock, tc.wantAlgo, tc.wantLock, res.Clauses)
			}
			if res.ProdBlocked != tc.wantBlocked {
				t.Fatalf("ProdBlocked=%v, want %v", res.ProdBlocked, tc.wantBlocked)
			}
			if res.OverallAlgorithm == "COPY" {
				if !strings.Contains(res.PtOscCommand, "--ask-pass") || strings.Contains(res.PtOscCommand, "--password=") {
					t.Fatalf("pt-osc command not sanitized: %q", res.PtOscCommand)
				}
				if tc.wantGhost && !strings.Contains(res.GhostCommand, "gh-ost") {
					t.Fatalf("expected gh-ost command, got %q (reason=%q)", res.GhostCommand, res.GhostUnavailableReason)
				}
				if !tc.wantGhost && (res.GhostCommand != "" || res.GhostUnavailableReason == "") {
					t.Fatalf("expected gh-ost disabled with reason, got cmd=%q reason=%q", res.GhostCommand, res.GhostUnavailableReason)
				}
			}
		})
	}
}

func TestMySQLAlterDDLInterceptor_ResistsCommentsEscapesAndQuotedNames(t *testing.T) {
	baseMeta := AlterTableMetadata{
		ServerVersion:    "8.0.36",
		TableBytes:       2 * (1 << 30), // 2 GB -> triggers PROD block on COPY
		EstimatedRows:    5_000_000,
		BinlogFormat:     "ROW",
		HasPrimaryKey:    true,
		HasNonNullUnique: true,
		Env:              driver.EnvProd,
		Host:             "192.0.2.15",
		Port:             3306,
		User:             "dba",
		Columns: map[string]driver.ColumnMeta{
			"user-name": {Name: "user-name", Type: "varchar(40)", Nullable: false},
		},
	}

	bypassScripts := []struct {
		name      string
		script    string
		wantTable string
		wantAlgo  string
	}{
		{
			name: "leading dash comment and escaped quote in prior SELECT",
			script: `SELECT 'it\'s; fine' AS ok;
-- Step 1: risky alter
ALTER TABLE orders DROP PRIMARY KEY;`,
			wantTable: "orders",
			wantAlgo:  "COPY",
		},
		{
			name: "hash comment and block comment with semicolons",
			script: `# header comment; ignore me
/* block ; comment ; */
ALTER /* inline */ IGNORE /* c */ TABLE ` + "`my-db`" + ` . ` + "`order-items`" + ` DROP PRIMARY KEY;`,
			wantTable: "order-items",
			wantAlgo:  "COPY",
		},
		{
			name:      "ANSI_QUOTES double-quoted schema and table",
			script:    `ALTER TABLE "my_db"."big_orders" ADD PRIMARY KEY ("id");`,
			wantTable: "big_orders",
			wantAlgo:  "COPY",
		},
		{
			name:      "MySQL conditional version comment",
			script:    `/*!80000 ALTER TABLE big_orders DROP PRIMARY KEY */;`,
			wantTable: "big_orders",
			wantAlgo:  "COPY",
		},
		{
			name:      "quoted hyphenated column name VARCHAR cross-255B COPY",
			script:    "ALTER TABLE `orders` MODIFY COLUMN `user-name` VARCHAR(200) NOT NULL;",
			wantTable: "orders",
			wantAlgo:  "COPY",
		},
	}

	for _, tc := range bypassScripts {
		t.Run(tc.name, func(t *testing.T) {
			stmts := splitMySQLStatements(tc.script)
			var blocked bool
			var foundTable string
			for _, st := range stmts {
				if _, _, _, ok := parseMySQLAlterHeader(st); !ok {
					continue
				}
				res, err := AnalyzeMySQLAlterDDL("prod_orders", st, baseMeta)
				if err != nil {
					t.Fatalf("AnalyzeMySQLAlterDDL(%q) err: %v", st, err)
				}
				foundTable = res.Table
				if res.OverallAlgorithm != tc.wantAlgo {
					t.Fatalf("expected algorithm %s, got %s (clauses=%+v)", tc.wantAlgo, res.OverallAlgorithm, res.Clauses)
				}
				if res.ProdBlocked {
					blocked = true
				}
			}
			if !blocked || foundTable != tc.wantTable {
				t.Fatalf("expected ProdBlocked=true on table %q, got blocked=%v table=%q (stmts=%q)", tc.wantTable, blocked, foundTable, stmts)
			}
		})
	}
}
