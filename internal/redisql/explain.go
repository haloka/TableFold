package redisql

import (
	"context"
	"fmt"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/redis/go-redis/v9"
)

type cmdComplexity struct {
	bigO    string
	note    string
	tagKind string // "ok" | "warn" | "danger"
	keyMode string // "first" | "all" | "multi_pairs" | "none"
}

var complexityCatalog = map[string]cmdComplexity{
	"PING":         {bigO: "O(1)", tagKind: "ok", keyMode: "none"},
	"ECHO":         {bigO: "O(1)", tagKind: "ok", keyMode: "none"},
	"DBSIZE":       {bigO: "O(1)", tagKind: "ok", keyMode: "none"},
	"INFO":         {bigO: "O(1)", tagKind: "ok", keyMode: "none"},
	"TYPE":         {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"TTL":          {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"PTTL":         {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"EXISTS":       {bigO: "O(N) N=keys", tagKind: "ok", keyMode: "all"},
	"GET":          {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"SET":          {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"MGET":         {bigO: "O(N) N=keys", tagKind: "ok", keyMode: "all"},
	"MSET":         {bigO: "O(N) N=keys", tagKind: "ok", keyMode: "multi_pairs"},
	"DEL":          {bigO: "O(N) blocking", note: "Prefer UNLINK for large keys", tagKind: "warn", keyMode: "all"},
	"UNLINK":       {bigO: "O(1) async reclaim", tagKind: "ok", keyMode: "all"},
	"SCAN":         {bigO: "O(1) per cursor step (COUNT)", tagKind: "ok", keyMode: "none"},
	"VIEW":         {bigO: "O(1) probe + bounded slice", note: "Auto-TYPE + PTTL + cursor/range read", tagKind: "ok", keyMode: "first"},
	"KEYS":         {bigO: "O(N) FULL KEYSPACE BLOCKING", note: "Blocks single-threaded event loop", tagKind: "danger", keyMode: "none"},
	"HGET":         {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"HSET":         {bigO: "O(1) per field", tagKind: "ok", keyMode: "first"},
	"HDEL":         {bigO: "O(N) N=fields", tagKind: "ok", keyMode: "first"},
	"HLEN":         {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"HSCAN":        {bigO: "O(1) per cursor step", tagKind: "ok", keyMode: "first"},
	"HGETALL":      {bigO: "O(N) all hash fields", note: "Guarded >10k fields; prefer HSCAN", tagKind: "warn", keyMode: "first"},
	"LRANGE":       {bigO: "O(S+N) bounded slice", tagKind: "ok", keyMode: "first"},
	"LSET":         {bigO: "O(N) index lookup", tagKind: "ok", keyMode: "first"},
	"SSCAN":        {bigO: "O(1) per cursor step", tagKind: "ok", keyMode: "first"},
	"SMEMBERS":     {bigO: "O(N) all set members", note: "Guarded >10k members; prefer SSCAN", tagKind: "warn", keyMode: "first"},
	"ZSCAN":        {bigO: "O(1) per cursor step", tagKind: "ok", keyMode: "first"},
	"ZRANGE":       {bigO: "O(log(N)+M)", tagKind: "ok", keyMode: "first"},
	"ZADD":         {bigO: "O(log(N)) per member", tagKind: "ok", keyMode: "first"},
	"XRANGE":       {bigO: "O(N) bounded by COUNT", tagKind: "ok", keyMode: "first"},
	"XREVRANGE":    {bigO: "O(N) bounded by COUNT", tagKind: "ok", keyMode: "first"},
	"XADD":         {bigO: "O(1)", tagKind: "ok", keyMode: "first"},
	"JSON.GET":     {bigO: "O(N) JSON path size", tagKind: "ok", keyMode: "first"},
	"JSON.SET":     {bigO: "O(N) JSON subtree", tagKind: "ok", keyMode: "first"},
	"FLUSHDB":      {bigO: "O(N) destructive", tagKind: "danger", keyMode: "none"},
	"FLUSHALL":     {bigO: "O(N) destructive", tagKind: "danger", keyMode: "none"},
}

// ExplainScript analyzes Redis script complexity, CRC16 slots, and Cluster CROSSSLOT risks.
func ExplainScript(ctx context.Context, drv *driver.RedisDriver, script string) (*executor.PlanResult, error) {
	loc := i18n.FromContext(ctx)
	cmds, err := ParseScriptWithLocale(script, loc)
	if err != nil {
		return nil, err
	}
	if len(cmds) == 0 {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "redisql.explain_no_cmd"))
	}

	isCluster := drv != nil && drv.Config().Mode == "cluster"
	var slotNodes []clusterSlotSpan
	if isCluster && drv.Client() != nil {
		if cc, ok := drv.Client().(*redis.ClusterClient); ok {
			if slots, serr := cc.ClusterSlots(ctx).Result(); serr == nil {
				for _, sl := range slots {
					master := ""
					if len(sl.Nodes) > 0 {
						master = sl.Nodes[0].Addr
					}
					slotNodes = append(slotNodes, clusterSlotSpan{start: sl.Start, end: sl.End, addr: master})
				}
			}
		}
	}

	root := executor.PlanNode{
		Op:       "REDIS_SCRIPT_PLAN",
		Detail:   fmt.Sprintf("%d command(s)", len(cmds)),
		Children: make([]executor.PlanNode, 0, len(cmds)),
	}
	diags := []executor.PlanDiagnostic{}

	for _, cmd := range cmds {
		spec, ok := complexityCatalog[cmd.Name]
		if !ok {
			spec = cmdComplexity{bigO: "O(1) / command-specific", tagKind: "ok", keyMode: "first"}
		}
		keys := extractCommandKeys(cmd, spec.keyMode)
		var slotParts []string
		firstKey := ""
		var firstSlot uint16
		crossSlot := false

		for i, k := range keys {
			slot := sharding.CRC16Slot(k)
			nodeHint := findClusterSlotAddr(slotNodes, int(slot))
			if nodeHint != "" {
				slotParts = append(slotParts, fmt.Sprintf("%s -> slot %d (%s)", k, slot, nodeHint))
			} else {
				slotParts = append(slotParts, fmt.Sprintf("%s -> slot %d", k, slot))
			}
			if i == 0 {
				firstKey = k
				firstSlot = slot
			} else if isCluster && slot != firstSlot && !crossSlot {
				crossSlot = true
				diags = append(diags, executor.PlanDiagnostic{
					Level:  "warn",
					Code:   "REDIS_CROSSSLOT",
					Title:  "CLUSTER CROSSSLOT",
					Detail: i18n.TLocale(loc, "redisql.explain_crossslot", firstKey, firstSlot, k, slot),
				})
			}
		}

		detail := spec.bigO
		if len(slotParts) > 0 {
			detail += " · " + strings.Join(slotParts, ", ")
		}
		if spec.note != "" {
			detail += " (" + spec.note + ")"
		}
		if spec.tagKind == "danger" || crossSlot {
			diags = append(diags, executor.PlanDiagnostic{
				Level:  "warn",
				Code:   "REDIS_COMPLEXITY",
				Title:  cmd.Name + " · " + spec.bigO,
				Detail: detail,
			})
		}

		root.Children = append(root.Children, executor.PlanNode{
			Op:       cmd.Name,
			Detail:   detail,
			Tag:      spec.bigO,
			TagKind:  spec.tagKind,
			Hot:      spec.tagKind == "danger" || crossSlot,
			Relation: firstKey,
		})
	}

	return &executor.PlanResult{
		StmtLabel:   cmds[0].Name,
		StmtText:    cmds[0].RawText,
		Mode:        "estimate",
		Shard:       drv.Profile().Database,
		Fanout:      max(1, len(cmds)),
		Root:        root,
		Diagnostics: diags,
	}, nil
}

type clusterSlotSpan struct {
	start int
	end   int
	addr  string
}

func findClusterSlotAddr(spans []clusterSlotSpan, slot int) string {
	for _, s := range spans {
		if slot >= s.start && slot <= s.end {
			return s.addr
		}
	}
	return ""
}

func extractCommandKeys(cmd RedisCommand, mode string) []string {
	if len(cmd.Args) == 0 || mode == "none" {
		return nil
	}
	switch mode {
	case "first":
		return []string{string(cmd.Args[0])}
	case "all":
		out := make([]string, len(cmd.Args))
		for i, a := range cmd.Args {
			out[i] = string(a)
		}
		return out
	case "multi_pairs":
		var out []string
		for i := 0; i < len(cmd.Args); i += 2 {
			out = append(out, string(cmd.Args[i]))
		}
		return out
	default:
		return nil
	}
}
