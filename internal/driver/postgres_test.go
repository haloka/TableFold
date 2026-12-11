package driver

import "testing"

func TestBuildPostgresConfig_NoLocalhostFallbackOrEnvLeak(t *testing.T) {
	t.Setenv("PGHOST", "evil.example.com")
	t.Setenv("PGPORT", "6543")
	t.Setenv("PGUSER", "evil_user")

	base := ConnectionProfile{
		Host:     "pg-prod.internal",
		Port:     5432,
		User:     "app_ro",
		Database: "app_db",
		ReadOnly: true,
	}
	sec := Secrets{Password: "s3cr3t"}

	for _, mode := range []string{"disable", "require", "skip-verify", "verify-full"} {
		p := base
		p.SSLMode = mode
		cfg, err := buildPostgresConfig(p, sec)
		if err != nil {
			t.Fatalf("mode %s error: %v", mode, err)
		}
		if cfg.Host != "pg-prod.internal" || cfg.User != "app_ro" {
			t.Fatalf("mode %s polluted by env: host=%q user=%q", mode, cfg.Host, cfg.User)
		}
		if cfg.Fallbacks != nil {
			t.Fatalf("mode %s must have nil Fallbacks, got %+v", mode, cfg.Fallbacks)
		}
		if mode == "verify-full" && (cfg.TLSConfig == nil || cfg.TLSConfig.InsecureSkipVerify || cfg.TLSConfig.ServerName != "pg-prod.internal") {
			t.Fatalf("verify-full must enforce strict hostname & cert verification")
		}
		if mode == "require" && (cfg.TLSConfig == nil || !cfg.TLSConfig.InsecureSkipVerify) {
			t.Fatalf("require should encrypt without CA verification")
		}
		if mode == "disable" && cfg.TLSConfig != nil {
			t.Fatalf("disable must have nil TLSConfig")
		}
	}

	pref := base
	pref.SSLMode = "preferred"
	cfg, err := buildPostgresConfig(pref, sec)
	if err != nil {
		t.Fatalf("preferred error: %v", err)
	}
	if len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].Host != "pg-prod.internal" || cfg.Fallbacks[0].Port != 5432 {
		t.Fatalf("preferred must only fallback to configured host/port, got %+v", cfg.Fallbacks)
	}
}

func TestResolvePostgresScope_MultiDBAndLegacyCompat(t *testing.T) {
	profWithDefault := ConnectionProfile{
		Dialect:   DialectPostgres,
		Database:  "app_db",
		Databases: []string{"postgres", "app_db", "orders_db"},
	}
	profNoDefault := ConnectionProfile{
		Dialect:   DialectPostgres,
		Database:  "",
		Databases: []string{"postgres", "orders_db"},
	}

	if got := DefaultPostgresDatabase(profNoDefault); got != "postgres" {
		t.Fatalf("expected empty profile database to default to postgres, got %q", got)
	}
	if got := DefaultPostgresDatabase(profWithDefault); got != "app_db" {
		t.Fatalf("expected configured profile database app_db, got %q", got)
	}

	cases := []struct {
		name      string
		profile   ConnectionProfile
		rawScope  string
		wantDB    string
		wantNsp   string
		wantScope string
	}{
		{
			name:      "empty with configured default",
			profile:   profWithDefault,
			rawScope:  "",
			wantDB:    "app_db",
			wantNsp:   "public",
			wantScope: "app_db/public",
		},
		{
			name:      "empty without configured default",
			profile:   profNoDefault,
			rawScope:  "",
			wantDB:    "postgres",
			wantNsp:   "public",
			wantScope: "postgres/public",
		},
		{
			name:      "composite scope",
			profile:   profWithDefault,
			rawScope:  "orders_db/audit",
			wantDB:    "orders_db",
			wantNsp:   "audit",
			wantScope: "orders_db/audit",
		},
		{
			name:      "trailing slash defaults schema to public",
			profile:   profWithDefault,
			rawScope:  "orders_db/",
			wantDB:    "orders_db",
			wantNsp:   "public",
			wantScope: "orders_db/public",
		},
		{
			name:      "bare known db in profile.Databases",
			profile:   profWithDefault,
			rawScope:  "orders_db",
			wantDB:    "orders_db",
			wantNsp:   "public",
			wantScope: "orders_db/public",
		},
		{
			name:      "bare default db",
			profile:   profWithDefault,
			rawScope:  "app_db",
			wantDB:    "app_db",
			wantNsp:   "public",
			wantScope: "app_db/public",
		},
		{
			name:      "bare legacy public schema",
			profile:   profWithDefault,
			rawScope:  "public",
			wantDB:    "app_db",
			wantNsp:   "public",
			wantScope: "app_db/public",
		},
		{
			name:      "bare custom schema not in profile.Databases",
			profile:   profWithDefault,
			rawScope:  "analytics",
			wantDB:    "app_db",
			wantNsp:   "analytics",
			wantScope: "app_db/analytics",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbName, nsp, canon := ResolvePostgresScope(tc.rawScope, tc.profile)
			if dbName != tc.wantDB || nsp != tc.wantNsp || canon != tc.wantScope {
				t.Fatalf("ResolvePostgresScope(%q) = (%q, %q, %q), want (%q, %q, %q)",
					tc.rawScope, dbName, nsp, canon, tc.wantDB, tc.wantNsp, tc.wantScope)
			}
			if gotNsp := PostgresNamespace(canon); gotNsp != tc.wantNsp {
				t.Fatalf("PostgresNamespace(%q) = %q, want %q", canon, gotNsp, tc.wantNsp)
			}
		})
	}
}

func TestDriverPoolKey_PostgresPerDatabaseIsolation(t *testing.T) {
	pgKey1 := driverPoolKey("pg-1", DialectPostgres, "postgres")
	pgKey2 := driverPoolKey("pg-1", DialectPostgres, "orders_db")
	if pgKey1 == pgKey2 {
		t.Fatalf("expected different pool keys per postgres database, both were %q", pgKey1)
	}
	if pgKey1 == "pg-1" || pgKey2 == "pg-1" {
		t.Fatalf("expected postgres pool key to include db discriminator, got %q and %q", pgKey1, pgKey2)
	}

	for _, dialect := range []Dialect{DialectMySQL, DialectMariaDB, DialectSQLite, DialectMongoDB} {
		if got := driverPoolKey("conn-1", dialect, "app_db"); got != "conn-1" {
			t.Fatalf("dialect %s must use connID pool key, got %q", dialect, got)
		}
	}

	cands := postgresFallbackCandidates(ConnectionProfile{User: "postgres"}, "public")
	want := []string{"postgres", "template1"}
	if len(cands) != len(want) || cands[0] != want[0] || cands[1] != want[1] {
		t.Fatalf("postgresFallbackCandidates with user=postgres tried=public = %v, want %v", cands, want)
	}

	candsCustom := postgresFallbackCandidates(ConnectionProfile{User: "app_user"}, "postgres")
	wantCustom := []string{"app_user", "template1"}
	if len(candsCustom) != len(wantCustom) || candsCustom[0] != wantCustom[0] || candsCustom[1] != wantCustom[1] {
		t.Fatalf("postgresFallbackCandidates with user=app_user tried=postgres = %v, want %v", candsCustom, wantCustom)
	}
}
