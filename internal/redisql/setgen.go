package redisql

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/internal/i18n"
)

// GenerateMutationRequest describes a double-click edit, collection item add/remove, key create, rename, or TTL mutation.
type GenerateMutationRequest struct {
	Key           string      `json:"key"`
	KeyBase64     string      `json:"keyBase64,omitempty"`
	RedisType     string      `json:"redisType"` // "string" | "hash" | "list" | "set" | "zset" | "stream" | "ReJSON-RL" | "key"
	Action        string      `json:"action,omitempty"` // "update" | "add" | "delete" | "delete_key" | "rename" | "create" | "ttl" | "persist"
	Field         string      `json:"field,omitempty"`
	FieldBase64   string      `json:"fieldBase64,omitempty"`
	Index         *int64      `json:"index,omitempty"`
	OldValue      string      `json:"oldValue,omitempty"`
	OldBase64     string      `json:"oldBase64,omitempty"`
	NewValue      string      `json:"newValue"`
	NewBase64     string      `json:"newBase64,omitempty"`
	Score         *float64    `json:"score,omitempty"`
	JSONPath      string      `json:"jsonPath,omitempty"`
	TTLSeconds    *int64      `json:"ttlSeconds,omitempty"`
	PTTLms        int64       `json:"pttlMs,omitempty"`
	ServerVersion string      `json:"serverVersion,omitempty"`
	Locale        i18n.Locale `json:"-"`
}

// GenerateMutationResult carries the generated safe redis-cli command(s) and advisory notes.
type GenerateMutationResult struct {
	Statement string `json:"statement"`
	Notes     string `json:"notes,omitempty"`
	Risk      string `json:"risk"` // "low" | "high" | "destructive"
}

func resolveBytes(text, b64 string) []byte {
	if strings.TrimSpace(b64) != "" {
		if dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64)); err == nil {
			return dec
		}
	}
	return []byte(text)
}

func supportsKeepTTL(serverVersion string) bool {
	// Default true when version is unknown or >= 6.0.
	v := strings.TrimSpace(serverVersion)
	if v == "" {
		return true
	}
	for _, f := range strings.Fields(v) {
		if len(f) > 0 && f[0] >= '0' && f[0] <= '9' {
			majorStr, _, _ := strings.Cut(f, ".")
			if major, err := strconv.Atoi(majorStr); err == nil {
				return major >= 6
			}
		}
	}
	return true
}

// GenerateMutation compiles a safe, TTL-preserving redis-cli command for double-click edits.
func GenerateMutation(req GenerateMutationRequest) (GenerateMutationResult, error) {
	keyBytes := resolveBytes(req.Key, req.KeyBase64)
	if len(keyBytes) == 0 {
		return GenerateMutationResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "redisql.setgen_missing_key"))
	}
	qKey := EscapeRedisArg(keyBytes)
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = "update"
	}
	rtype := strings.ToLower(strings.TrimSpace(req.RedisType))

	if action == "ttl" && req.TTLSeconds != nil {
		if *req.TTLSeconds < 0 {
			return GenerateMutationResult{Statement: fmt.Sprintf("PERSIST %s", qKey), Risk: "low"}, nil
		}
		return GenerateMutationResult{Statement: fmt.Sprintf("EXPIRE %s %d", qKey, *req.TTLSeconds), Risk: "low"}, nil
	}
	if action == "persist" {
		return GenerateMutationResult{Statement: fmt.Sprintf("PERSIST %s", qKey), Risk: "low"}, nil
	}
	if action == "delete_key" || (action == "delete" && (rtype == "" || rtype == "key" || rtype == "string" || rtype == "rejson-rl")) {
		return GenerateMutationResult{
			Statement: fmt.Sprintf("UNLINK %s", qKey),
			Risk:      "destructive",
		}, nil
	}

	fieldBytes := resolveBytes(req.Field, req.FieldBase64)
	newBytes := resolveBytes(req.NewValue, req.NewBase64)
	oldBytes := resolveBytes(req.OldValue, req.OldBase64)

	if action == "rename" {
		if len(newBytes) == 0 {
			return GenerateMutationResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "redisql.setgen_missing_key"))
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("RENAMENX %s %s", qKey, EscapeRedisArg(newBytes)),
			Notes:     i18n.TLocale(req.Locale, "redisql.setgen_rename_note"),
			Risk:      "high",
		}, nil
	}

	if action == "create" {
		return generateCreateKeyMutation(qKey, rtype, fieldBytes, newBytes, req.Score, req.TTLSeconds, req.Locale)
	}

	switch rtype {
	case "string":
		if supportsKeepTTL(req.ServerVersion) {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("SET %s %s KEEPTTL", qKey, EscapeRedisArg(newBytes)),
				Risk:      "low",
			}, nil
		}
		if req.PTTLms > 0 {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("SET %s %s PX %d", qKey, EscapeRedisArg(newBytes), req.PTTLms),
				Risk:      "low",
			}, nil
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("SET %s %s", qKey, EscapeRedisArg(newBytes)),
			Risk:      "low",
		}, nil

	case "hash":
		if action == "delete" {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("HDEL %s %s", qKey, EscapeRedisArg(fieldBytes)),
				Risk:      "high",
			}, nil
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("HSET %s %s %s", qKey, EscapeRedisArg(fieldBytes), EscapeRedisArg(newBytes)),
			Risk:      "low",
		}, nil

	case "list":
		if action == "add" {
			op := "RPUSH"
			if strings.EqualFold(strings.TrimSpace(req.Field), "head") || strings.EqualFold(strings.TrimSpace(req.Field), "lpush") {
				op = "LPUSH"
			}
			return GenerateMutationResult{
				Statement: fmt.Sprintf("%s %s %s", op, qKey, EscapeRedisArg(newBytes)),
				Risk:      "low",
			}, nil
		}
		idx := int64(0)
		if req.Index != nil {
			idx = *req.Index
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("LSET %s %d %s", qKey, idx, EscapeRedisArg(newBytes)),
			Notes:     i18n.TLocale(req.Locale, "redisql.setgen_list_note"),
			Risk:      "low",
		}, nil

	case "set":
		if action == "delete" {
			target := oldBytes
			if len(target) == 0 {
				target = fieldBytes
			}
			return GenerateMutationResult{
				Statement: fmt.Sprintf("SREM %s %s", qKey, EscapeRedisArg(target)),
				Risk:      "high",
			}, nil
		}
		if action == "add" {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("SADD %s %s", qKey, EscapeRedisArg(newBytes)),
				Risk:      "low",
			}, nil
		}
		stmt := fmt.Sprintf("MULTI\nSREM %s %s\nSADD %s %s\nEXEC", qKey, EscapeRedisArg(oldBytes), qKey, EscapeRedisArg(newBytes))
		return GenerateMutationResult{Statement: stmt, Risk: "low"}, nil

	case "zset":
		memberBytes := fieldBytes
		if len(memberBytes) == 0 {
			memberBytes = newBytes
		}
		if action == "delete" {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("ZREM %s %s", qKey, EscapeRedisArg(memberBytes)),
				Risk:      "high",
			}, nil
		}
		score := float64(0)
		if req.Score != nil {
			score = *req.Score
		} else if len(fieldBytes) > 0 {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(req.NewValue), 64); err == nil {
				score = parsed
			}
		}
		scoreStr := strconv.FormatFloat(score, 'f', -1, 64)
		if action == "update" && len(fieldBytes) == 0 && len(oldBytes) > 0 && string(oldBytes) != string(newBytes) {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("MULTI\nZREM %s %s\nZADD %s %s %s\nEXEC", qKey, EscapeRedisArg(oldBytes), qKey, scoreStr, EscapeRedisArg(newBytes)),
				Risk:      "low",
			}, nil
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("ZADD %s %s %s", qKey, scoreStr, EscapeRedisArg(memberBytes)),
			Risk:      "low",
		}, nil

	case "stream":
		idStr := strings.TrimSpace(req.Field)
		if action == "delete" && idStr != "" {
			return GenerateMutationResult{
				Statement: fmt.Sprintf("XDEL %s %s", qKey, EscapeRedisArg([]byte(idStr))),
				Risk:      "high",
			}, nil
		}
		if idStr == "" {
			idStr = "*"
		}
		return GenerateMutationResult{
			Statement: buildStreamXAdd(qKey, idStr, newBytes),
			Risk:      "low",
		}, nil

	case "rejson-rl":
		jp := strings.TrimSpace(req.JSONPath)
		if jp == "" {
			jp = "$"
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("JSON.SET %s %s %s", qKey, EscapeRedisArg([]byte(jp)), EscapeRedisArg(newBytes)),
			Risk:      "low",
		}, nil

	default:
		return GenerateMutationResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "redisql.setgen_unsupported_type", req.RedisType))
	}
}

func buildStreamXAdd(qKey, idStr string, raw []byte) string {
	var fields map[string]any
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") && json.Unmarshal([]byte(trimmed), &fields) == nil && len(fields) > 0 {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys)*2)
		for _, k := range keys {
			vStr := ""
			switch v := fields[k].(type) {
			case string:
				vStr = v
			default:
				if b, err := json.Marshal(v); err == nil {
					vStr = string(b)
				} else {
					vStr = fmt.Sprint(v)
				}
			}
			parts = append(parts, EscapeRedisArg([]byte(k)), EscapeRedisArg([]byte(vStr)))
		}
		return fmt.Sprintf("XADD %s %s %s", qKey, EscapeRedisArg([]byte(idStr)), strings.Join(parts, " "))
	}
	return fmt.Sprintf("XADD %s %s %s %s", qKey, EscapeRedisArg([]byte(idStr)), EscapeRedisArg([]byte("payload")), EscapeRedisArg(raw))
}

func generateCreateKeyMutation(qKey, rtype string, fieldBytes, newBytes []byte, scorePtr *float64, ttlSec *int64, loc i18n.Locale) (GenerateMutationResult, error) {
	ttlSuffix := ""
	if ttlSec != nil && *ttlSec > 0 {
		ttlSuffix = fmt.Sprintf("\nEXPIRE %s %d", qKey, *ttlSec)
	}
	switch rtype {
	case "", "string":
		stmt := fmt.Sprintf("SET %s %s", qKey, EscapeRedisArg(newBytes))
		if ttlSec != nil && *ttlSec > 0 {
			stmt += fmt.Sprintf(" EX %d", *ttlSec)
		}
		return GenerateMutationResult{Statement: stmt, Risk: "low"}, nil
	case "rejson-rl":
		stmt := fmt.Sprintf("JSON.SET %s %s %s", qKey, EscapeRedisArg([]byte("$")), EscapeRedisArg(newBytes)) + ttlSuffix
		return GenerateMutationResult{Statement: stmt, Risk: "low"}, nil
	case "hash":
		var pairs []struct {
			Field string `json:"field"`
			Value string `json:"value"`
		}
		if json.Unmarshal(newBytes, &pairs) == nil && len(pairs) > 0 {
			args := make([]string, 0, len(pairs)*2)
			for _, p := range pairs {
				if p.Field == "" {
					continue
				}
				args = append(args, EscapeRedisArg([]byte(p.Field)), EscapeRedisArg([]byte(p.Value)))
			}
			if len(args) > 0 {
				return GenerateMutationResult{Statement: fmt.Sprintf("HSET %s %s", qKey, strings.Join(args, " ")) + ttlSuffix, Risk: "low"}, nil
			}
		}
		f := fieldBytes
		if len(f) == 0 {
			f = []byte("field1")
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("HSET %s %s %s", qKey, EscapeRedisArg(f), EscapeRedisArg(newBytes)) + ttlSuffix,
			Risk:      "low",
		}, nil
	case "list", "set":
		op := "RPUSH"
		if rtype == "set" {
			op = "SADD"
		}
		var items []string
		if json.Unmarshal(newBytes, &items) == nil && len(items) > 0 {
			args := make([]string, 0, len(items))
			for _, it := range items {
				args = append(args, EscapeRedisArg([]byte(it)))
			}
			return GenerateMutationResult{Statement: fmt.Sprintf("%s %s %s", op, qKey, strings.Join(args, " ")) + ttlSuffix, Risk: "low"}, nil
		}
		return GenerateMutationResult{Statement: fmt.Sprintf("%s %s %s", op, qKey, EscapeRedisArg(newBytes)) + ttlSuffix, Risk: "low"}, nil
	case "zset":
		var items []struct {
			Score  float64 `json:"score"`
			Member string  `json:"member"`
		}
		if json.Unmarshal(newBytes, &items) == nil && len(items) > 0 {
			args := make([]string, 0, len(items)*2)
			for _, it := range items {
				args = append(args, strconv.FormatFloat(it.Score, 'f', -1, 64), EscapeRedisArg([]byte(it.Member)))
			}
			return GenerateMutationResult{Statement: fmt.Sprintf("ZADD %s %s", qKey, strings.Join(args, " ")) + ttlSuffix, Risk: "low"}, nil
		}
		score := float64(0)
		if scorePtr != nil {
			score = *scorePtr
		}
		return GenerateMutationResult{
			Statement: fmt.Sprintf("ZADD %s %s %s", qKey, strconv.FormatFloat(score, 'f', -1, 64), EscapeRedisArg(newBytes)) + ttlSuffix,
			Risk:      "low",
		}, nil
	case "stream":
		idStr := strings.TrimSpace(string(fieldBytes))
		if idStr == "" {
			idStr = "*"
		}
		return GenerateMutationResult{Statement: buildStreamXAdd(qKey, idStr, newBytes) + ttlSuffix, Risk: "low"}, nil
	default:
		return GenerateMutationResult{}, fmt.Errorf("%s", i18n.TLocale(loc, "redisql.setgen_unsupported_type", rtype))
	}
}
