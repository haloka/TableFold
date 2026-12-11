package redisql

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/redis/go-redis/v9"
)

var (
	// ErrReadOnlyViolation is returned when a read-only Redis connection attempts a mutating command.
	ErrReadOnlyViolation = errors.New("read-only connection violation")
	// ErrGuardRejected is returned when a Redis command is blocked by PROD or blocking-event-loop guardrails.
	ErrGuardRejected = errors.New("redis guard rejected")
)

const largeCollectionThreshold = 10000

var streamingCommands = map[string]bool{
	"SUBSCRIBE":  true,
	"PSUBSCRIBE": true,
	"SSUBSCRIBE": true,
	"MONITOR":    true,
}

var prodDestructiveCommands = map[string]bool{
	"FLUSHDB":  true,
	"FLUSHALL": true,
	"SHUTDOWN": true,
	"DEBUG":    true,
	"SWAPDB":   true,
	"RESTORE":  true,
}

var readOnlyCommandWhitelist = map[string]bool{
	"PING": true, "ECHO": true, "DBSIZE": true, "INFO": true,
	"SCAN": true, "VIEW": true, "TYPE": true, "TTL": true, "PTTL": true, "EXISTS": true,
	"GET": true, "MGET": true, "STRLEN": true, "GETRANGE": true, "GETBIT": true, "BITCOUNT": true, "BITPOS": true,
	"HGET": true, "HMGET": true, "HGETALL": true, "HKEYS": true, "HVALS": true, "HLEN": true, "HEXISTS": true, "HSCAN": true, "HSTRLEN": true, "HRANDFIELD": true,
	"LLEN": true, "LRANGE": true, "LINDEX": true, "LPOS": true,
	"SCARD": true, "SMEMBERS": true, "SISMEMBER": true, "SMISMEMBER": true, "SSCAN": true, "SRANDMEMBER": true,
	"ZCARD": true, "ZSCORE": true, "ZMSCORE": true, "ZRANK": true, "ZREVRANK": true, "ZRANGE": true, "ZREVRANGE": true, "ZRANGEBYSCORE": true, "ZREVRANGEBYSCORE": true, "ZCOUNT": true, "ZLEXCOUNT": true, "ZSCAN": true,
	"XLEN": true, "XRANGE": true, "XREVRANGE": true, "XINFO": true, "XPENDING": true,
	"GEOPOS": true, "GEODIST": true, "GEOHASH": true, "GEOSEARCH": true, "GEORADIUS_RO": true,
	"PFCOUNT": true,
	"OBJECT": true, "MEMORY": true, "SLOWLOG": true, "LATENCY": true, "COMMAND": true, "CLIENT": true, "CONFIG": true, "CLUSTER": true, "ACL": true, "ROLE": true,
	"EVAL_RO": true, "EVALSHA_RO": true, "FCALL_RO": true,
	// Redis Stack read-only module commands
	"JSON.GET": true, "JSON.MGET": true, "JSON.TYPE": true, "JSON.STRLEN": true, "JSON.OBJLEN": true, "JSON.OBJKEYS": true, "JSON.ARRLEN": true,
	"FT.SEARCH": true, "FT.AGGREGATE": true, "FT.INFO": true, "FT._LIST": true, "FT.EXPLAIN": true,
	"TS.GET": true, "TS.MGET": true, "TS.RANGE": true, "TS.REVRANGE": true, "TS.INFO": true,
	"BF.EXISTS": true, "BF.MEXISTS": true, "BF.INFO": true, "CF.EXISTS": true, "CF.INFO": true,
}

// ValidateCommand checks safety rules for a single RedisCommand.
func ValidateCommand(cmd RedisCommand, profile driver.ConnectionProfile) error {
	return ValidateCommandWithLocale(cmd, profile, i18n.LocaleEN)
}

// ValidateCommandWithLocale checks streaming interception, PROD guardrails, and read-only whitelist.
func ValidateCommandWithLocale(cmd RedisCommand, profile driver.ConnectionProfile, loc i18n.Locale) error {
	name := strings.ToUpper(cmd.Name)
	if name == "SELECT" {
		return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_select_db", cmd.Line))
	}
	if streamingCommands[name] {
		return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_stream_cmd", cmd.Line, name))
	}

	if isInfiniteBlockWait(name, cmd.Args) {
		return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_block_zero", cmd.Line))
	}

	if profile.Env == driver.EnvProd {
		if name == "KEYS" {
			pat := "*"
			if len(cmd.Args) > 0 && len(cmd.Args[0]) > 0 {
				pat = string(cmd.Args[0])
			}
			return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_prod_keys", pat))
		}
		if prodDestructiveCommands[name] {
			return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_prod_destructive", name))
		}
	}

	if profile.ReadOnly {
		if !isReadOnlyCommandAllowed(name, cmd.Args) {
			return fmt.Errorf("%w: %s", ErrReadOnlyViolation, i18n.TLocale(loc, "redisql.guard_ro_cmd", cmd.Line, name))
		}
	}
	return nil
}

func isReadOnlyCommandAllowed(name string, args [][]byte) bool {
	if !readOnlyCommandWhitelist[name] {
		return false
	}
	switch name {
	case "CONFIG":
		return len(args) > 0 && strings.EqualFold(string(args[0]), "GET")
	case "CLIENT":
		if len(args) == 0 {
			return false
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "LIST" || sub == "INFO" || sub == "ID" || sub == "GETNAME"
	case "SLOWLOG":
		if len(args) == 0 {
			return true
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "GET" || sub == "LEN"
	case "ACL":
		if len(args) == 0 {
			return false
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "LIST" || sub == "WHOAMI" || sub == "GETUSER" || sub == "USERS" || sub == "CAT"
	case "CLUSTER":
		if len(args) == 0 {
			return false
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "INFO" || sub == "NODES" || sub == "SLOTS" || sub == "SHARDS" || sub == "KEYSLOT" || sub == "COUNTKEYSINSLOT"
	case "MEMORY":
		if len(args) == 0 {
			return false
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "USAGE" || sub == "STATS" || sub == "DOCTOR" || sub == "MALLOC-STATS"
	case "OBJECT":
		if len(args) == 0 {
			return false
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "ENCODING" || sub == "IDLETIME" || sub == "FREQ" || sub == "REFCOUNT"
	case "XINFO":
		return true
	case "LATENCY":
		if len(args) == 0 {
			return false
		}
		sub := strings.ToUpper(string(args[0]))
		return sub == "LATEST" || sub == "HISTORY" || sub == "GRAPH" || sub == "DOCTOR"
	}
	return true
}

func isInfiniteBlockWait(name string, args [][]byte) bool {
	switch name {
	case "BLPOP", "BRPOP", "BRPOPLPUSH", "BLMOVE", "BZPOPMIN", "BZPOPMAX":
		if len(args) >= 2 {
			timeoutStr := strings.TrimSpace(string(args[len(args)-1]))
			if v, err := strconv.ParseFloat(timeoutStr, 64); err == nil && (v <= 0 || v > 5) {
				return v <= 0
			}
		}
	case "XREAD", "XREADGROUP":
		for i := 0; i+1 < len(args); i++ {
			if strings.EqualFold(string(args[i]), "BLOCK") {
				if v, err := strconv.ParseInt(strings.TrimSpace(string(args[i+1])), 10, 64); err == nil && v <= 0 {
					return true
				}
			}
		}
	}
	return false
}

// PreflightLargeCollection checks HLEN / SCARD / ZCARD before unbounded HGETALL / SMEMBERS / ZRANGE 0 -1.
func PreflightLargeCollection(ctx context.Context, client redis.UniversalClient, cmd RedisCommand, loc i18n.Locale) error {
	if len(cmd.Args) == 0 {
		return nil
	}
	key := string(cmd.Args[0])
	switch cmd.Name {
	case "HGETALL", "HKEYS", "HVALS":
		if n, err := client.HLen(ctx, key).Result(); err == nil && n > largeCollectionThreshold {
			return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_large_collection", key, n, largeCollectionThreshold, fmt.Sprintf("HSCAN %s 0 COUNT 200", EscapeRedisArg(cmd.Args[0]))))
		}
	case "SMEMBERS":
		if n, err := client.SCard(ctx, key).Result(); err == nil && n > largeCollectionThreshold {
			return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_large_collection", key, n, largeCollectionThreshold, fmt.Sprintf("SSCAN %s 0 COUNT 200", EscapeRedisArg(cmd.Args[0]))))
		}
	case "ZRANGE", "ZREVRANGE":
		if len(cmd.Args) >= 3 && string(cmd.Args[1]) == "0" && string(cmd.Args[2]) == "-1" {
			if n, err := client.ZCard(ctx, key).Result(); err == nil && n > largeCollectionThreshold {
				return fmt.Errorf("%w: %s", ErrGuardRejected, i18n.TLocale(loc, "redisql.guard_large_collection", key, n, largeCollectionThreshold, fmt.Sprintf("ZSCAN %s 0 COUNT 200", EscapeRedisArg(cmd.Args[0]))))
			}
		}
	}
	return nil
}
