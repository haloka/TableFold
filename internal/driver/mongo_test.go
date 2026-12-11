package driver

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizedMongoConfigDefaultsAndValidation(t *testing.T) {
	// PROD + ReadOnly defaults to secondaryPreferred
	prodRO := ConnectionProfile{
		Dialect:  DialectMongoDB,
		Env:      EnvProd,
		ReadOnly: true,
	}
	cfg, err := prodRO.NormalizedMongoConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ReadPreference != "secondaryPreferred" || cfg.AuthSource != "admin" {
		t.Fatalf("unexpected PROD RO defaults: %+v", cfg)
	}

	// maxStalenessSeconds < 90 must be rejected
	badStale := ConnectionProfile{
		Dialect: DialectMongoDB,
		Mongo: &MongoConfig{
			ReadPreference:      "secondaryPreferred",
			MaxStalenessSeconds: 60,
		},
	}
	if _, err := badStale.NormalizedMongoConfig(); err == nil {
		t.Fatal("expected error for maxStalenessSeconds < 90")
	}

	// maxStalenessSeconds with primary must be rejected
	badPrimaryStale := ConnectionProfile{
		Dialect: DialectMongoDB,
		Mongo: &MongoConfig{
			ReadPreference:      "primary",
			MaxStalenessSeconds: 120,
		},
	}
	if _, err := badPrimaryStale.NormalizedMongoConfig(); err == nil {
		t.Fatal("expected error for maxStalenessSeconds with primary")
	}

	// mongodb+srv + SSH flags SRVWarning and error wrapping includes guidance
	srvSSH := ConnectionProfile{
		Dialect: DialectMongoDB,
		SSH:     SSHTunnelConfig{Enabled: true},
		Mongo:   &MongoConfig{URI: "mongodb+srv://cluster0.internal/app"},
	}
	cfg, err = srvSSH.NormalizedMongoConfig()
	if err != nil || !cfg.SRVWarning {
		t.Fatalf("expected SRVWarning=true, got %+v err=%v", cfg, err)
	}
	wrapped := wrapMongoSRVTunnelErr(cfg, errors.New("lookup SRV failed"))
	if !strings.Contains(wrapped.Error(), "host1:27017") {
		t.Fatalf("expected SRV SSH guidance in error: %v", wrapped)
	}
}

func TestParseMongoHostsAndReadPref(t *testing.T) {
	hosts := parseMongoHosts("192.0.2.1, 192.0.2.2:27018", 27017)
	if len(hosts) != 2 || hosts[0] != "192.0.2.1:27017" || hosts[1] != "192.0.2.2:27018" {
		t.Fatalf("unexpected hosts: %+v", hosts)
	}
	if _, err := ReadPrefFromString("secondaryPreferred", 90); err != nil {
		t.Fatalf("ReadPrefFromString(90) failed: %v", err)
	}
	if _, err := ReadPrefFromString("secondaryPreferred", 89); err == nil {
		t.Fatal("expected ReadPrefFromString(89) to fail")
	}
}
