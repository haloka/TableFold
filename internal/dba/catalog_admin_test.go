package dba

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

type stubCatalogDriver struct {
	profile driver.ConnectionProfile
}

func (s *stubCatalogDriver) Dialect() driver.Dialect           { return s.profile.Dialect }
func (s *stubCatalogDriver) Profile() driver.ConnectionProfile { return s.profile }
func (s *stubCatalogDriver) RawDB() *sql.DB                    { return nil }
func (s *stubCatalogDriver) Ping(context.Context) (string, error) {
	return "", nil
}
func (s *stubCatalogDriver) ServerInfo(context.Context) (driver.ServerInfo, error) {
	return driver.ServerInfo{}, nil
}
func (s *stubCatalogDriver) Capabilities(context.Context) (driver.CapabilityManifest, error) {
	return driver.CapabilityManifest{}, nil
}
func (s *stubCatalogDriver) ListDatabases(context.Context) ([]string, error) { return nil, nil }
func (s *stubCatalogDriver) ListChildren(context.Context, driver.CatalogPath) ([]driver.CatalogNode, error) {
	return nil, nil
}
func (s *stubCatalogDriver) ListTables(context.Context, string) ([]driver.TableMeta, error) {
	return nil, nil
}
func (s *stubCatalogDriver) CatalogFingerprint(context.Context, string) (driver.CatalogFingerprint, error) {
	return driver.CatalogFingerprint{}, nil
}
func (s *stubCatalogDriver) DescribeTable(context.Context, string, string) (*driver.TableDetail, error) {
	return nil, nil
}
func (s *stubCatalogDriver) AcquireConn(context.Context, string) (*sql.Conn, int64, error) {
	return nil, 0, nil
}
func (s *stubCatalogDriver) CancelQuery(context.Context, int64) error    { return nil }
func (s *stubCatalogDriver) KillConnection(context.Context, int64) error { return nil }
func (s *stubCatalogDriver) Close() error                                { return nil }

func TestInspectCatalogContainerSQLite(t *testing.T) {
	ctx := context.Background()
	_, drv, _ := openTestSQLiteEnv(t, `
		CREATE TABLE t1 (id INTEGER PRIMARY KEY, val TEXT);
		CREATE TABLE t2 (id INTEGER PRIMARY KEY, ref_id INTEGER);
		CREATE INDEX idx_t2_ref ON t2(ref_id);
		CREATE VIEW v1 AS SELECT id, val FROM t1;
		INSERT INTO t1 VALUES (1, 'a'), (2, 'b');
	`)

	det, err := InspectCatalogContainer(ctx, drv, driver.CatalogPath{
		Catalog: "main",
		Kind:    driver.NodeDatabase,
		Name:    "main",
	})
	if err != nil {
		t.Fatalf("InspectCatalogContainer(sqlite) error: %v", err)
	}
	if det.Engine != driver.DialectSQLite || det.Kind != "database" {
		t.Fatalf("unexpected engine/kind: %s/%s", det.Engine, det.Kind)
	}
	if det.TableCount != 2 {
		t.Fatalf("expected TableCount=2, got %d", det.TableCount)
	}
	if det.ViewCount != 1 {
		t.Fatalf("expected ViewCount=1, got %d", det.ViewCount)
	}
	if det.IndexCount < 1 {
		t.Fatalf("expected IndexCount>=1, got %d", det.IndexCount)
	}
	if det.Encoding == "" {
		t.Fatalf("expected non-empty Encoding")
	}
	if det.SizeBytes == nil || *det.SizeBytes <= 0 {
		t.Fatalf("expected positive SizeBytes, got %v", det.SizeBytes)
	}
	if len(det.Properties) < 5 {
		t.Fatalf("expected at least 5 properties, got %d", len(det.Properties))
	}
}

func TestPlanCreateCatalogContainerPostgres(t *testing.T) {
	ctx := context.Background()

	t.Run("create database on PROD requires conn_name and omits IF NOT EXISTS", func(t *testing.T) {
		drv := &stubCatalogDriver{
			profile: driver.ConnectionProfile{
				ID:       "pg-prod",
				Name:     "PG-PROD-01",
				Dialect:  driver.DialectPostgres,
				Env:      driver.EnvProd,
				Database: "postgres",
			},
		}
		plan, err := PlanCreateCatalogContainer(ctx, drv, CreateCatalogContainerRequest{
			ConnID:      "pg-prod",
			Kind:        "database",
			Name:        "analytics_db",
			IfNotExists: true,
			Owner:       "app_owner",
			Encoding:    "UTF8",
			LcCollate:   "en_US.UTF-8",
			Template:    "template0",
			Comment:     "Analytics database",
		})
		if err != nil {
			t.Fatalf("PlanCreateCatalogContainer error: %v", err)
		}
		if plan.Schema != "" {
			t.Fatalf("expected empty plan.Schema for CREATE DATABASE, got %q", plan.Schema)
		}
		if plan.ConfirmMode != "conn_name" {
			t.Fatalf("expected PROD confirmMode=conn_name, got %q", plan.ConfirmMode)
		}
		if len(plan.Steps) != 2 || !plan.Steps[0].OutsideTx {
			t.Fatalf("expected 2 steps with step 1 OutsideTx=true, got %+v", plan.Steps)
		}
		if strings.Contains(strings.ToUpper(plan.Steps[0].Statement), "IF NOT EXISTS") {
			t.Fatalf("PostgreSQL CREATE DATABASE must not contain IF NOT EXISTS: %s", plan.Steps[0].Statement)
		}
		if !strings.Contains(plan.Steps[0].Statement, `CREATE DATABASE "analytics_db"`) {
			t.Fatalf("unexpected CREATE DATABASE SQL: %s", plan.Steps[0].Statement)
		}
	})

	t.Run("create schema targets non-default sub-database on DEV", func(t *testing.T) {
		drv := &stubCatalogDriver{
			profile: driver.ConnectionProfile{
				ID:       "pg-dev",
				Name:     "PG-DEV",
				Dialect:  driver.DialectPostgres,
				Env:      driver.EnvDev,
				Database: "buildplay",
			},
		}
		plan, err := PlanCreateCatalogContainer(ctx, drv, CreateCatalogContainerRequest{
			ConnID:      "pg-dev",
			Kind:        "schema",
			Catalog:     "test",
			Name:        "reporting",
			IfNotExists: true,
			Owner:       "rep_user",
		})
		if err != nil {
			t.Fatalf("PlanCreateCatalogContainer(schema) error: %v", err)
		}
		if plan.Schema != "test/public" {
			t.Fatalf("expected plan.Schema='test/public', got %q", plan.Schema)
		}
		if plan.ConfirmMode != "click" {
			t.Fatalf("expected DEV confirmMode=click, got %q", plan.ConfirmMode)
		}
		if !strings.Contains(plan.Steps[0].Statement, `CREATE SCHEMA IF NOT EXISTS "reporting" AUTHORIZATION "rep_user";`) {
			t.Fatalf("unexpected CREATE SCHEMA SQL: %s", plan.Steps[0].Statement)
		}
	})
}

func TestPlanCreateCatalogContainerMySQLAndMongo(t *testing.T) {
	ctx := context.Background()

	t.Run("MySQL create database clears plan.Schema and validates charset tokens", func(t *testing.T) {
		drv := &stubCatalogDriver{
			profile: driver.ConnectionProfile{
				ID:      "my-dev",
				Name:    "MySQL-DEV",
				Dialect: driver.DialectMySQL,
				Env:     driver.EnvDev,
			},
		}
		plan, err := PlanCreateCatalogContainer(ctx, drv, CreateCatalogContainerRequest{
			ConnID:      "my-dev",
			Kind:        "database",
			Name:        "orders_v2",
			IfNotExists: true,
			Charset:     "utf8mb4",
			Collation:   "utf8mb4_unicode_ci",
		})
		if err != nil {
			t.Fatalf("MySQL PlanCreateCatalogContainer error: %v", err)
		}
		if plan.Schema != "" {
			t.Fatalf("expected empty plan.Schema so AcquireConn avoids USE <new_db>, got %q", plan.Schema)
		}
		want := "CREATE DATABASE IF NOT EXISTS `orders_v2` DEFAULT CHARACTER SET utf8mb4 DEFAULT COLLATE utf8mb4_unicode_ci;"
		if plan.Steps[0].Statement != want {
			t.Fatalf("got %q, want %q", plan.Steps[0].Statement, want)
		}

		// Injection rejection
		if _, err := PlanCreateCatalogContainer(ctx, drv, CreateCatalogContainerRequest{
			ConnID:  "my-dev",
			Kind:    "database",
			Name:    "bad",
			Charset: "utf8mb4; DROP DATABASE prod",
		}); err == nil {
			t.Fatalf("expected invalid charset token to fail")
		}
	})

	t.Run("MongoDB create database and collection", func(t *testing.T) {
		drv := &stubCatalogDriver{
			profile: driver.ConnectionProfile{
				ID:       "mg-dev",
				Name:     "Mongo-DEV",
				Dialect:  driver.DialectMongoDB,
				Env:      driver.EnvDev,
				Database: "app_mongo",
			},
		}
		plan, err := PlanCreateCatalogContainer(ctx, drv, CreateCatalogContainerRequest{
			ConnID: "mg-dev",
			Kind:   "database",
			Name:   "metrics_db",
		})
		if err != nil {
			t.Fatalf("Mongo PlanCreateCatalogContainer(database) error: %v", err)
		}
		if plan.Schema != "metrics_db" {
			t.Fatalf("expected plan.Schema='metrics_db', got %q", plan.Schema)
		}
		if !strings.Contains(plan.Steps[0].Statement, `db.createCollection("init")`) {
			t.Fatalf("unexpected Mongo statement: %s", plan.Steps[0].Statement)
		}

		planColl, err := PlanCreateCatalogContainer(ctx, drv, CreateCatalogContainerRequest{
			ConnID:       "mg-dev",
			Kind:         "collection",
			Catalog:      "metrics_db",
			Name:         "events_capped",
			Capped:       true,
			MaxBytes:     1048576,
			MaxDocuments: 5000,
		})
		if err != nil {
			t.Fatalf("Mongo PlanCreateCatalogContainer(collection) error: %v", err)
		}
		if planColl.Schema != "metrics_db" {
			t.Fatalf("expected planColl.Schema='metrics_db', got %q", planColl.Schema)
		}
		if !strings.Contains(planColl.Steps[0].Statement, `capped: true, size: 1048576, max: 5000`) {
			t.Fatalf("unexpected capped collection statement: %s", planColl.Steps[0].Statement)
		}
	})
}
