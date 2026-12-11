package sharding

import (
	"context"
	"strings"
	"testing"
)

func TestRedisKeyPackAndHashTagSlot(t *testing.T) {
	yml := `
version: 2
name: prod-redis-keypack
keys:
  user_profile: "user:{user_id}:profile"
  cart_items: "cart:{{user_id}}:items"
  rate_limit: "rl:{api}:{ts:yyyyMMdd}"
`
	pack, err := ImportYAML([]byte(yml))
	if err != nil {
		t.Fatalf("ImportYAML failed: %v", err)
	}
	if len(pack.Rules) != 3 {
		t.Fatalf("expected 3 rules, got %d", len(pack.Rules))
	}

	byID := map[string]Rule{}
	for _, r := range pack.Rules {
		byID[r.ID] = r
		if !r.IsKeyRule {
			t.Fatalf("rule %s should have IsKeyRule=true", r.ID)
		}
	}

	up := byID["user_profile"]
	if up.GroupPattern != `^user:[^:]+:profile$` {
		t.Fatalf("unexpected user_profile regex: %q", up.GroupPattern)
	}
	if got := up.ToRedisMatchGlob(); got != "user:*:profile" {
		t.Fatalf("unexpected glob: %q", got)
	}

	cart := byID["cart_items"]
	if cart.GroupPattern != `^cart:\{[^:]+\}:items$` {
		t.Fatalf("unexpected cart_items regex: %q", cart.GroupPattern)
	}
	if got := cart.ToRedisMatchGlob(); got != "cart:{*}:items" {
		t.Fatalf("unexpected cart glob: %q", got)
	}

	res, err := ResolveRoute(context.Background(), cart, map[string]string{"user_id": "10086"}, nil)
	if err != nil {
		t.Fatalf("Route cart_items failed: %v", err)
	}
	if len(res.Tables) != 1 || res.Tables[0] != "cart:{10086}:items" {
		t.Fatalf("unexpected routed key: %+v", res.Tables)
	}
	if CRC16Slot("cart:{10086}:items") != CRC16Slot("10086") {
		t.Fatalf("hash tag slot mismatch")
	}
	if CRC16Slot("foo") != 12182 {
		t.Fatalf("CRC16Slot(foo) = %d, want 12182", CRC16Slot("foo"))
	}

	outYAML, err := ExportYAML(pack)
	if err != nil {
		t.Fatalf("ExportYAML failed: %v", err)
	}
	if !strings.Contains(string(outYAML), "keys:") {
		t.Fatalf("expected exported YAML to retain keys: section:\n%s", string(outYAML))
	}
}

func TestRedisKeysUIHintMappingAndScriptGroupPattern(t *testing.T) {
	yml := `
version: 2
name: ui-hint-pack
keys:
  cart_items:
    key_separators: ":."
    template: "cart:{{uid}}:items"
  session:
    key_separators: ":"
    params: [uid]
    script: "return 'session:' + uid"
`
	pack, err := ImportYAML([]byte(yml))
	if err != nil {
		t.Fatalf("ImportYAML UI hint mapping failed: %v", err)
	}
	if len(pack.Rules) != 2 {
		t.Fatalf("expected 2 rules, got %d", len(pack.Rules))
	}
	cart := pack.Rules[0]
	if cart.KeySeparators != ":." || !cart.IsKeyRule {
		t.Fatalf("expected KeySeparators=':.', IsKeyRule=true; got %+v", cart)
	}
	if got := cart.ToRedisMatchGlob(); got != "cart:{*}:items" {
		t.Fatalf("unexpected glob: %q", got)
	}
	sess := pack.Rules[1]
	if sess.GroupPattern != `^session:.+$` {
		t.Fatalf("expected colon-based key script group_pattern ^session:.+$, got %q", sess.GroupPattern)
	}

	reExport, err := ExportYAML(pack)
	if err != nil {
		t.Fatalf("ExportYAML failed: %v", err)
	}
	reImported, err := ImportYAML(reExport)
	if err != nil {
		t.Fatalf("re-ImportYAML failed: %v\nYAML:\n%s", err, string(reExport))
	}
	if reImported.Rules[0].KeySeparators != ":." {
		t.Fatalf("KeySeparators lost across ExportYAML->ImportYAML roundtrip: %+v", reImported.Rules[0])
	}
}
