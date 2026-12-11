package driver

import (
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
	"github.com/redis/go-redis/v9"
)

func TestNormalizedRedisConfig(t *testing.T) {
	p := ConnectionProfile{
		Dialect:  DialectRedis,
		Env:      EnvProd,
		Host:     "198.51.100.5",
		Port:     6379,
		ReadOnly: true,
	}
	cfg, err := p.NormalizedRedisConfigWithLocale(i18n.LocaleEN)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Mode != "standalone" || cfg.RESPProtocol != 3 || cfg.KeySeparators != ":" || cfg.ScanSampleBudget != 10000 || !cfg.ReadFromReplica {
		t.Fatalf("unexpected normalized defaults: %+v", cfg)
	}

	bad := ConnectionProfile{
		Dialect: DialectRedis,
		Redis:   &RedisConfig{Mode: "sentinel"},
	}
	if _, err := bad.NormalizedRedisConfigWithLocale(i18n.LocaleEN); err == nil {
		t.Fatal("expected sentinel without masterName to fail")
	}

	cl := ConnectionProfile{
		Dialect: DialectRedis,
		Redis:   &RedisConfig{Mode: "cluster", DB: 5},
	}
	clCfg, err := cl.NormalizedRedisConfigWithLocale(i18n.LocaleEN)
	if err != nil || clCfg.DB != 0 {
		t.Fatalf("expected cluster mode DB forced to 0, got %+v err=%v", clCfg, err)
	}
}

func TestResolveRedisDBScope(t *testing.T) {
	p := ConnectionProfile{Dialect: DialectRedis, Database: "db2"}
	if name, idx := ResolveRedisDBScope("", p); name != "db2" || idx != 2 {
		t.Fatalf("got (%q, %d), want (db2, 2)", name, idx)
	}
	if name, idx := ResolveRedisDBScope("db11", p); name != "db11" || idx != 11 {
		t.Fatalf("got (%q, %d), want (db11, 11)", name, idx)
	}
	if name, idx := ResolveRedisDBScope("7", p); name != "db7" || idx != 7 {
		t.Fatalf("got (%q, %d), want (db7, 7)", name, idx)
	}
	cl := ConnectionProfile{Dialect: DialectRedis, Redis: &RedisConfig{Mode: "cluster"}}
	if name, idx := ResolveRedisDBScope("db4", cl); name != "db0" || idx != 0 {
		t.Fatalf("expected cluster scope db0, got (%q, %d)", name, idx)
	}
}

func TestDriverPoolKeyRedisSubPools(t *testing.T) {
	k0 := driverPoolKey("c1", DialectRedis, "db0")
	k3 := driverPoolKey("c1", DialectRedis, "db3")
	if k0 == k3 || k0 != "c1\x00db0" || k3 != "c1\x00db3" {
		t.Fatalf("unexpected sub-pool keys: %q vs %q", k0, k3)
	}
}

func TestParseRedisInfoKV(t *testing.T) {
	raw := "# Server\r\nredis_version:7.4.1\r\nvalkey_version:8.0.1\r\n# Keyspace\r\ndb0:keys=18400,expires=12000\r\n"
	kv := ParseRedisInfoKV(raw)
	if kv["redis_version"] != "7.4.1" || kv["valkey_version"] != "8.0.1" || kv["db0"] != "keys=18400,expires=12000" {
		t.Fatalf("unexpected parsed INFO map: %#v", kv)
	}
}

func TestRedisModeIsolationAndSingleSeedCluster(t *testing.T) {
	// Stale MasterName on standalone / cluster must be cleared by normalization.
	stProf := ConnectionProfile{
		Dialect: DialectRedis,
		Host:    "127.0.0.1:6379,127.0.0.1:6380",
		Port:    6379,
		Redis: &RedisConfig{
			Mode:         "standalone",
			MasterName:   "mymaster",
			SentinelUser: "sentinel-u",
		},
	}
	stCfg, err := stProf.NormalizedRedisConfigWithLocale(i18n.LocaleEN)
	if err != nil {
		t.Fatalf("standalone normalize failed: %v", err)
	}
	if stCfg.MasterName != "" || stCfg.SentinelUser != "" {
		t.Fatalf("expected stale sentinel fields cleared, got %+v", stCfg)
	}
	stDrv, err := OpenRedisWithOptions(stProf, Secrets{SentinelPassword: "spw"}, nil, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("OpenRedisWithOptions standalone failed: %v", err)
	}
	defer stDrv.Close()
	if _, ok := stDrv.(*RedisDriver).Client().(*redis.Client); !ok {
		t.Fatalf("expected *redis.Client for standalone mode even with comma host/stale masterName, got %T", stDrv.(*RedisDriver).Client())
	}

	// Single-seed cluster endpoint must instantiate *redis.ClusterClient.
	clProf := ConnectionProfile{
		Dialect: DialectRedis,
		Host:    "127.0.0.1",
		Port:    7000,
		Redis: &RedisConfig{
			Mode:       "cluster",
			MasterName: "stale-master",
		},
	}
	clDrv, err := OpenRedisWithOptions(clProf, Secrets{}, nil, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("OpenRedisWithOptions single-seed cluster failed: %v", err)
	}
	defer clDrv.Close()
	if _, ok := clDrv.(*RedisDriver).Client().(*redis.ClusterClient); !ok {
		t.Fatalf("expected *redis.ClusterClient for single-seed cluster mode, got %T", clDrv.(*RedisDriver).Client())
	}
}

func TestRedisPTTLToMillis(t *testing.T) {
	if got := RedisPTTLToMillis(time.Duration(-1)); got != -1 {
		t.Fatalf("expected -1, got %d", got)
	}
	if got := RedisPTTLToMillis(time.Duration(-2)); got != -2 {
		t.Fatalf("expected -2, got %d", got)
	}
	if got := RedisPTTLToMillis(1500 * time.Millisecond); got != 1500 {
		t.Fatalf("expected 1500, got %d", got)
	}
}
