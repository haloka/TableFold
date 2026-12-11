package sharding

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/haloka/TableFold/internal/i18n"
	"gopkg.in/yaml.v3"
)

// StrategyType enumerates supported sharding routing strategies.
type StrategyType string

const (
	StrategyMod          StrategyType = "mod"
	StrategyCompositeMod StrategyType = "composite_mod"
	StrategyDateOrPeriod StrategyType = "date_or_period"
	StrategyScript       StrategyType = "script"
	StrategyTemplate     StrategyType = "template"
)

// BranchRule defines one conditional branch in a v1 composite_mod strategy.
type BranchRule struct {
	Divisor  int    `yaml:"divisor" json:"divisor"`
	Template string `yaml:"template" json:"template"`
}

// SwitchCase defines one ordered conditional branch in a v2 switch/cases template strategy.
type SwitchCase struct {
	Keys      []string `yaml:"keys,omitempty" json:"keys,omitempty"`
	IsDefault bool     `yaml:"is_default,omitempty" json:"isDefault,omitempty"`
	Template  string   `yaml:"template" json:"template"`
}

// Strategy defines how a logical table routes to physical shard tables.
type Strategy struct {
	Type      StrategyType          `yaml:"type" json:"type"`
	Params    []string              `yaml:"params,omitempty" json:"params,omitempty"`
	Divisor   int                   `yaml:"divisor,omitempty" json:"divisor,omitempty"`
	Format    string                `yaml:"format,omitempty" json:"format,omitempty"`
	Fallback  string                `yaml:"fallback,omitempty" json:"fallback,omitempty"`
	Branches  map[string]BranchRule `yaml:"branches,omitempty" json:"branches,omitempty"`
	Code      string                `yaml:"code,omitempty" json:"code,omitempty"`
	Templates []string              `yaml:"templates,omitempty" json:"templates,omitempty"`
	Switch    string                `yaml:"switch,omitempty" json:"switch,omitempty"`
	Cases     []SwitchCase          `yaml:"cases,omitempty" json:"cases,omitempty"`
}

// WhereBinding maps a routing parameter to a physical column condition for template generation and WHERE extraction.
type WhereBinding struct {
	Param       string `yaml:"param" json:"param"`
	Column      string `yaml:"column,omitempty" json:"column,omitempty"`
	Op          string `yaml:"op,omitempty" json:"op,omitempty"`
	ValueType   string `yaml:"type,omitempty" json:"type,omitempty"`
	DefaultVal  string `yaml:"default,omitempty" json:"default,omitempty"`
	Placeholder string `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
	Optional    bool   `yaml:"optional,omitempty" json:"optional,omitempty"`
	hintKey     string
	hintArg     any
}

// Rule maps a logical table name and group pattern to a sharding strategy.
type Rule struct {
	ID            string         `yaml:"id" json:"id"`
	LogicalTable  string         `yaml:"logical_table" json:"logicalTable"`
	DisplayName   string         `yaml:"display_name,omitempty" json:"displayName,omitempty"`
	GroupPattern  string         `yaml:"group_pattern,omitempty" json:"groupPattern,omitempty"`
	Strategy      Strategy       `yaml:"strategy" json:"strategy"`
	WhereBindings []WhereBinding `yaml:"where_bindings,omitempty" json:"whereBindings,omitempty"`
	IsKeyRule     bool           `yaml:"is_key_rule,omitempty" json:"isKeyRule,omitempty"`
	KeySeparators string         `yaml:"key_separators,omitempty" json:"keySeparators,omitempty"`
}

// OrderedBranches returns UI-selectable dimension branch values in deterministic order.
func (r Rule) OrderedBranches() []string {
	if len(r.Strategy.Cases) > 0 {
		var out []string
		seen := map[string]bool{}
		for _, sc := range r.Strategy.Cases {
			if sc.IsDefault {
				continue
			}
			for _, k := range sc.Keys {
				if !seen[k] {
					seen[k] = true
					out = append(out, k)
				}
			}
		}
		return out
	}
	if len(r.Strategy.Branches) > 0 {
		out := make([]string, 0, len(r.Strategy.Branches))
		for k := range r.Strategy.Branches {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return nil
}

// EffectiveWhereBindings returns explicit where_bindings or auto-derived defaults from strategy.params.
func (r Rule) EffectiveWhereBindings() []WhereBinding {
	return r.EffectiveWhereBindingsWithLocale(i18n.LocaleEN)
}

// EffectiveWhereBindingsWithLocale returns effective where_bindings with auto-generated placeholder hints in loc.
func (r Rule) EffectiveWhereBindingsWithLocale(loc i18n.Locale) []WhereBinding {
	if len(r.WhereBindings) > 0 {
		out := make([]WhereBinding, len(r.WhereBindings))
		for i, b := range r.WhereBindings {
			if b.Column == "" {
				b.Column = b.Param
			}
			if b.Op == "" {
				b.Op = "="
			}
			if b.ValueType == "" {
				b.ValueType = "string"
			}
			if b.hintKey != "" {
				b.Placeholder = i18n.TLocale(loc, b.hintKey, b.hintArg)
			}
			out[i] = b
		}
		return out
	}
	out := make([]WhereBinding, 0, len(r.Strategy.Params))
	for _, p := range r.Strategy.Params {
		if p == "start_date" || p == "end_date" {
			continue
		}
		vtype := "string"
		if p == "id" || p == "user_id" || p == "agent_id" || p == "tenant_id" {
			vtype = "number"
		}
		out = append(out, WhereBinding{
			Param:     p,
			Column:    p,
			Op:        "=",
			ValueType: vtype,
		})
	}
	return out
}

// RulePack is a portable, team-shareable YAML bundle of sharding rules (supports v1 and v2).
type RulePack struct {
	Version int    `yaml:"version" json:"version"`
	Name    string `yaml:"name,omitempty" json:"name"`
	Rules   []Rule `yaml:"rules" json:"rules"`
}

// ImportYAML parses and validates a shareable YAML rule pack (auto-detecting v2 `tables:` or v1 `rules:`).
func ImportYAML(data []byte) (RulePack, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return RulePack{}, fmt.Errorf("parse rule pack yaml: %w", err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return RulePack{}, errors.New("rule pack yaml is empty")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return RulePack{}, errors.New("rule pack yaml root must be a mapping")
	}

	hasTables := false
	hasCollections := false
	hasKeys := false
	hasVersion := false
	explicitVersion := 0
	for i := 0; i+1 < len(root.Content); i += 2 {
		k := root.Content[i].Value
		v := root.Content[i+1]
		switch k {
		case "tables":
			hasTables = true
		case "collections":
			hasCollections = true
		case "keys":
			hasKeys = true
		case "version":
			hasVersion = true
			if err := v.Decode(&explicitVersion); err != nil {
				return RulePack{}, fmt.Errorf("invalid version: %w", err)
			}
		}
	}

	if hasTables || hasCollections || hasKeys {
		if hasVersion && explicitVersion != 2 {
			return RulePack{}, fmt.Errorf("v2 tables/collections/keys rule pack requires version: 2 (or omit version), got %d", explicitVersion)
		}
		pack, err := parseV2RulePack(root)
		if err != nil {
			return RulePack{}, err
		}
		if err := pack.Validate(); err != nil {
			return RulePack{}, err
		}
		return pack, nil
	}

	if hasVersion && explicitVersion == 2 {
		pack, err := parseV2RulePack(root)
		if err != nil {
			return RulePack{}, err
		}
		if err := pack.Validate(); err != nil {
			return RulePack{}, err
		}
		return pack, nil
	}

	var pack RulePack
	if err := root.Decode(&pack); err != nil {
		return RulePack{}, fmt.Errorf("parse rule pack yaml: %w", err)
	}
	if err := pack.Validate(); err != nil {
		return RulePack{}, err
	}
	return pack, nil
}

// ImportYAMLWithLocale parses and validates a YAML rule pack and formats auto-derived placeholder hints in loc.
func ImportYAMLWithLocale(data []byte, loc i18n.Locale) (RulePack, error) {
	pack, err := ImportYAML(data)
	if err != nil {
		return RulePack{}, err
	}
	for i := range pack.Rules {
		if len(pack.Rules[i].WhereBindings) > 0 {
			pack.Rules[i].WhereBindings = pack.Rules[i].EffectiveWhereBindingsWithLocale(loc)
		}
	}
	return pack, nil
}

func parseV2RulePack(root *yaml.Node) (RulePack, error) {
	pack := RulePack{
		Version: 2,
		Rules:   []Rule{},
	}
	var tablesNode *yaml.Node
	var collectionsNode *yaml.Node
	var keysNode *yaml.Node

	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		val := root.Content[i+1]
		switch key {
		case "version":
			// validated by caller
		case "name":
			if err := val.Decode(&pack.Name); err != nil {
				return RulePack{}, fmt.Errorf("invalid pack name: %w", err)
			}
		case "tables":
			tablesNode = val
		case "collections":
			collectionsNode = val
		case "keys":
			keysNode = val
		default:
			return RulePack{}, fmt.Errorf("unknown top-level field %q in v2 rule pack", key)
		}
	}

	seen := map[string]bool{}
	appendSection := func(secName string, secNode *yaml.Node, isKey bool) error {
		if secNode == nil || (secNode.Kind == yaml.ScalarNode && secNode.Tag == "!!null") {
			return nil
		}
		if secNode.Kind != yaml.MappingNode {
			return fmt.Errorf("'%s' must be a mapping of logical_name -> rule", secName)
		}
		for i := 0; i+1 < len(secNode.Content); i += 2 {
			kNode := secNode.Content[i]
			vNode := secNode.Content[i+1]
			logical := strings.TrimPrefix(strings.TrimSpace(kNode.Value), "@")
			if logical == "" {
				return fmt.Errorf("logical name under '%s' cannot be empty", secName)
			}
			if seen[logical] {
				return fmt.Errorf("duplicate rule %q", logical)
			}
			seen[logical] = true

			rule, err := parseV2TableRule(logical, vNode, isKey)
			if err != nil {
				return err
			}
			pack.Rules = append(pack.Rules, rule)
		}
		return nil
	}

	if err := appendSection("tables", tablesNode, false); err != nil {
		return RulePack{}, err
	}
	if err := appendSection("collections", collectionsNode, false); err != nil {
		return RulePack{}, err
	}
	if err := appendSection("keys", keysNode, true); err != nil {
		return RulePack{}, err
	}
	return pack, nil
}

func parseV2TableRule(logical string, node *yaml.Node, isKey bool) (Rule, error) {
	r := Rule{
		ID:           logical,
		LogicalTable: logical,
		IsKeyRule:    isKey,
	}

	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" || strings.TrimSpace(node.Value) == "" {
			return Rule{}, fmt.Errorf("table %q: rule template cannot be empty", logical)
		}
		r.Strategy = Strategy{
			Type:      StrategyTemplate,
			Templates: []string{strings.TrimSpace(node.Value)},
		}
		return r, nil

	case yaml.SequenceNode:
		if len(node.Content) == 0 {
			return Rule{}, fmt.Errorf("table %q: template list cannot be empty", logical)
		}
		tpls := make([]string, 0, len(node.Content))
		for idx, item := range node.Content {
			if item.Kind != yaml.ScalarNode || strings.TrimSpace(item.Value) == "" {
				return Rule{}, fmt.Errorf("table %q: template[%d] must be a non-empty string", logical, idx)
			}
			tpls = append(tpls, strings.TrimSpace(item.Value))
		}
		r.Strategy = Strategy{
			Type:      StrategyTemplate,
			Templates: tpls,
		}
		return r, nil

	case yaml.MappingNode:
		var (
			singleTable  string
			hasSingle    bool
			multiTables  []string
			hasMulti     bool
			switchCol    string
			casesNode    *yaml.Node
			topDefault   string
			hasTopDef    bool
			scriptCode   string
			hasScript    bool
			groupPat     string
			explicitPars []string
		)

		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i].Value
			v := node.Content[i+1]
			switch k {
			case "label", "display_name":
				if err := v.Decode(&r.DisplayName); err != nil {
					return Rule{}, fmt.Errorf("table %q: invalid %s: %w", logical, k, err)
				}
			case "table", "collection", "key", "template":
				hasSingle = true
				if err := v.Decode(&singleTable); err != nil || strings.TrimSpace(singleTable) == "" {
					return Rule{}, fmt.Errorf("table %q: '%s' must be a non-empty template string", logical, k)
				}
			case "tables", "collections", "keys", "templates":
				hasMulti = true
				if err := v.Decode(&multiTables); err != nil || len(multiTables) == 0 {
					return Rule{}, fmt.Errorf("table %q: '%s' must be a non-empty list of templates", logical, k)
				}
			case "key_separators":
				var ks string
				if err := v.Decode(&ks); err != nil || strings.TrimSpace(ks) == "" {
					return Rule{}, fmt.Errorf("table %q: 'key_separators' must be a non-empty string", logical)
				}
				r.KeySeparators = strings.TrimSpace(ks)
			case "switch":
				if err := v.Decode(&switchCol); err != nil || strings.TrimSpace(switchCol) == "" {
					return Rule{}, fmt.Errorf("table %q: 'switch' must be a column name", logical)
				}
				switchCol = strings.TrimSpace(switchCol)
			case "cases":
				casesNode = v
			case "default":
				hasTopDef = true
				if err := v.Decode(&topDefault); err != nil || strings.TrimSpace(topDefault) == "" {
					return Rule{}, fmt.Errorf("table %q: 'default' must be a non-empty template string", logical)
				}
			case "script":
				hasScript = true
				if err := v.Decode(&scriptCode); err != nil || strings.TrimSpace(scriptCode) == "" {
					return Rule{}, fmt.Errorf("table %q: 'script' must be non-empty JS code", logical)
				}
			case "group", "group_pattern":
				if err := v.Decode(&groupPat); err != nil {
					return Rule{}, fmt.Errorf("table %q: invalid %s: %w", logical, k, err)
				}
			case "params":
				if err := v.Decode(&explicitPars); err != nil {
					return Rule{}, fmt.Errorf("table %q: invalid params: %w", logical, err)
				}
			case "where_bindings":
				if err := v.Decode(&r.WhereBindings); err != nil {
					return Rule{}, fmt.Errorf("table %q: invalid where_bindings: %w", logical, err)
				}
			default:
				return Rule{}, fmt.Errorf("table %q: unknown property %q", logical, k)
			}
		}

		modes := 0
		if hasSingle || hasMulti {
			modes++
		}
		if switchCol != "" || casesNode != nil {
			modes++
		}
		if hasScript {
			modes++
		}
		if modes == 0 {
			return Rule{}, fmt.Errorf("table %q: must specify 'table', 'tables', 'switch'/'cases', or 'script'", logical)
		}
		if modes > 1 {
			return Rule{}, fmt.Errorf("table %q: cannot mix 'table(s)', 'switch/cases', and 'script' in one rule", logical)
		}
		if hasSingle && hasMulti {
			return Rule{}, fmt.Errorf("table %q: specify either 'table' or 'tables', not both", logical)
		}

		r.GroupPattern = strings.TrimSpace(groupPat)

		if hasScript {
			if r.GroupPattern == "" {
				if isKey {
					sep := ":"
					if r.KeySeparators != "" {
						sep = string([]rune(r.KeySeparators)[0])
					}
					r.GroupPattern = "^" + regexp.QuoteMeta(logical+sep) + ".+$"
				} else {
					r.GroupPattern = "^" + regexp.QuoteMeta(logical) + "_.+$"
				}
			}
			r.Strategy = Strategy{
				Type:   StrategyScript,
				Params: explicitPars,
				Code:   scriptCode,
			}
			return r, nil
		}

		if switchCol != "" || casesNode != nil {
			if switchCol == "" {
				return Rule{}, fmt.Errorf("table %q: 'cases' requires 'switch' column", logical)
			}
			if casesNode == nil || casesNode.Kind != yaml.MappingNode {
				return Rule{}, fmt.Errorf("table %q: 'cases' must be a mapping", logical)
			}
			cases, hasDefaultInCases, err := parseOrderedSwitchCases(logical, casesNode)
			if err != nil {
				return Rule{}, err
			}
			if hasTopDef {
				if hasDefaultInCases {
					return Rule{}, fmt.Errorf("table %q: duplicate 'default' branch", logical)
				}
				cases = append(cases, SwitchCase{IsDefault: true, Template: strings.TrimSpace(topDefault)})
			}
			r.Strategy = Strategy{
				Type:   StrategyTemplate,
				Params: explicitPars,
				Switch: switchCol,
				Cases:  cases,
			}
			return r, nil
		}

		var tpls []string
		if hasSingle {
			tpls = []string{strings.TrimSpace(singleTable)}
		} else {
			for idx, t := range multiTables {
				if strings.TrimSpace(t) == "" {
					return Rule{}, fmt.Errorf("table %q: tables[%d] cannot be empty", logical, idx)
				}
				tpls = append(tpls, strings.TrimSpace(t))
			}
		}
		r.Strategy = Strategy{
			Type:      StrategyTemplate,
			Params:    explicitPars,
			Templates: tpls,
		}
		return r, nil

	default:
		return Rule{}, fmt.Errorf("table %q: unsupported YAML node kind", logical)
	}
}

func parseOrderedSwitchCases(logical string, casesNode *yaml.Node) ([]SwitchCase, bool, error) {
	var out []SwitchCase
	hasDefault := false
	for i := 0; i+1 < len(casesNode.Content); i += 2 {
		rawKey := strings.TrimSpace(casesNode.Content[i].Value)
		valNode := casesNode.Content[i+1]
		if valNode.Kind != yaml.ScalarNode || strings.TrimSpace(valNode.Value) == "" {
			return nil, false, fmt.Errorf("table %q: case %q template must be a non-empty string", logical, rawKey)
		}
		tpl := strings.TrimSpace(valNode.Value)
		if rawKey == "default" {
			if hasDefault {
				return nil, false, fmt.Errorf("table %q: duplicate 'default' case", logical)
			}
			hasDefault = true
			out = append(out, SwitchCase{
				IsDefault: true,
				Template:  tpl,
			})
			continue
		}
		var keys []string
		for _, part := range strings.Split(rawKey, ",") {
			tok := strings.TrimSpace(part)
			if tok != "" {
				keys = append(keys, tok)
			}
		}
		if len(keys) == 0 {
			return nil, false, fmt.Errorf("table %q: empty case key in 'cases'", logical)
		}
		out = append(out, SwitchCase{
			Keys:     keys,
			Template: tpl,
		})
	}
	return out, hasDefault, nil
}

// ExportYAML serializes a validated RulePack into YAML bytes for sharing.
// Version 2 packs export in clean v2 `tables:` format; Version 1 packs export in legacy `rules:` format.
func ExportYAML(pack RulePack) ([]byte, error) {
	if err := pack.Validate(); err != nil {
		return nil, err
	}
	if pack.Version == 2 {
		return exportV2YAML(pack)
	}
	return yaml.Marshal(pack)
}

func exportV2YAML(pack RulePack) ([]byte, error) {
	root := &yaml.Node{Kind: yaml.MappingNode}
	if pack.Name != "" {
		root.Content = append(root.Content,
			scalarNode(pack.Name, "name")[0],
			scalarNode(pack.Name, "name")[1],
		)
	}

	tablesMap := &yaml.Node{Kind: yaml.MappingNode}
	keysMap := &yaml.Node{Kind: yaml.MappingNode}
	for _, r := range pack.Rules {
		valNode, err := ruleToV2Node(r)
		if err != nil {
			return nil, err
		}
		targetMap := tablesMap
		if r.IsKeyRule {
			targetMap = keysMap
		}
		targetMap.Content = append(targetMap.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.LogicalTable},
			valNode,
		)
	}
	if len(tablesMap.Content) > 0 || len(keysMap.Content) == 0 {
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tables"},
			tablesMap,
		)
	}
	if len(keysMap.Content) > 0 {
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "keys"},
			keysMap,
		)
	}
	return yaml.Marshal(root)
}

func scalarNode(val, key string) [2]*yaml.Node {
	return [2]*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: val},
	}
}

func ruleToV2Node(r Rule) (*yaml.Node, error) {
	hasLabel := r.DisplayName != "" && r.DisplayName != r.LogicalTable
	hasKeySep := r.IsKeyRule && r.KeySeparators != ""
	singleKeyField := "table"
	multiKeyField := "tables"
	if r.IsKeyRule {
		singleKeyField = "key"
		multiKeyField = "keys"
	}
	switch r.Strategy.Type {
	case StrategyTemplate:
		if r.Strategy.Switch != "" {
			m := &yaml.Node{Kind: yaml.MappingNode}
			if hasLabel {
				kv := scalarNode(r.DisplayName, "label")
				m.Content = append(m.Content, kv[0], kv[1])
			}
			if hasKeySep {
				kv := scalarNode(r.KeySeparators, "key_separators")
				m.Content = append(m.Content, kv[0], kv[1])
			}
			sw := scalarNode(r.Strategy.Switch, "switch")
			m.Content = append(m.Content, sw[0], sw[1])

			casesMap := &yaml.Node{Kind: yaml.MappingNode}
			for _, sc := range r.Strategy.Cases {
				k := "default"
				if !sc.IsDefault {
					k = strings.Join(sc.Keys, ", ")
				}
				casesMap.Content = append(casesMap.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
					&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: sc.Template},
				)
			}
			m.Content = append(m.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cases"},
				casesMap,
			)
			return m, nil
		}

		if !hasLabel && !hasKeySep {
			if len(r.Strategy.Templates) == 1 {
				return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Strategy.Templates[0]}, nil
			}
			seq := &yaml.Node{Kind: yaml.SequenceNode}
			for _, t := range r.Strategy.Templates {
				seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: t})
			}
			return seq, nil
		}

		m := &yaml.Node{Kind: yaml.MappingNode}
		if hasLabel {
			kv := scalarNode(r.DisplayName, "label")
			m.Content = append(m.Content, kv[0], kv[1])
		}
		if hasKeySep {
			kv := scalarNode(r.KeySeparators, "key_separators")
			m.Content = append(m.Content, kv[0], kv[1])
		}
		if len(r.Strategy.Templates) == 1 {
			tkv := scalarNode(r.Strategy.Templates[0], singleKeyField)
			m.Content = append(m.Content, tkv[0], tkv[1])
		} else {
			seq := &yaml.Node{Kind: yaml.SequenceNode}
			for _, t := range r.Strategy.Templates {
				seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: t})
			}
			m.Content = append(m.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: multiKeyField},
				seq,
			)
		}
		return m, nil

	case StrategyScript:
		m := &yaml.Node{Kind: yaml.MappingNode}
		if hasLabel {
			kv := scalarNode(r.DisplayName, "label")
			m.Content = append(m.Content, kv[0], kv[1])
		}
		if hasKeySep {
			kv := scalarNode(r.KeySeparators, "key_separators")
			m.Content = append(m.Content, kv[0], kv[1])
		}
		if r.GroupPattern != "" {
			kv := scalarNode(r.GroupPattern, "group")
			m.Content = append(m.Content, kv[0], kv[1])
		}
		if len(r.Strategy.Params) > 0 {
			seq := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
			for _, p := range r.Strategy.Params {
				seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: p})
			}
			m.Content = append(m.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "params"},
				seq,
			)
		}
		codeNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Strategy.Code}
		if strings.Contains(r.Strategy.Code, "\n") {
			codeNode.Style = yaml.LiteralStyle
		}
		m.Content = append(m.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "script"},
			codeNode,
		)
		return m, nil

	default:
		return nil, fmt.Errorf("cannot export v1 strategy %q in v2 format", r.Strategy.Type)
	}
}

// Validate checks structural integrity, compiles v2 templates, and verifies regex syntax of all rules.
func (p *RulePack) Validate() error {
	if p.Version <= 0 {
		return errors.New("rule pack version must be >= 1")
	}
	seenIDs := make(map[string]struct{}, len(p.Rules))
	for i := range p.Rules {
		r := &p.Rules[i]
		if r.ID == "" {
			return fmt.Errorf("rule[%d]: id is required", i)
		}
		if _, dup := seenIDs[r.ID]; dup {
			return fmt.Errorf("rule[%d]: duplicate id %q", i, r.ID)
		}
		seenIDs[r.ID] = struct{}{}
		if r.LogicalTable == "" {
			return fmt.Errorf("rule %q: logical_table is required", r.ID)
		}
		switch r.Strategy.Type {
		case StrategyMod:
			if r.Strategy.Divisor <= 0 {
				return fmt.Errorf("rule %q: mod divisor must be > 0", r.ID)
			}
		case StrategyCompositeMod:
			if len(r.Strategy.Branches) == 0 {
				return fmt.Errorf("rule %q: composite_mod requires branches", r.ID)
			}
			for k, br := range r.Strategy.Branches {
				if br.Divisor <= 0 {
					return fmt.Errorf("rule %q: branch %q divisor must be > 0", r.ID, k)
				}
			}
		case StrategyDateOrPeriod:
			if len(r.Strategy.Params) == 0 {
				return fmt.Errorf("rule %q: date_or_period requires params", r.ID)
			}
		case StrategyScript:
			if r.Strategy.Code == "" {
				return fmt.Errorf("rule %q: script strategy requires code", r.ID)
			}
		case StrategyTemplate:
			if err := compileTemplateRule(r); err != nil {
				return err
			}
		default:
			return fmt.Errorf("rule %q: unsupported strategy type %q", r.ID, r.Strategy.Type)
		}
		if r.GroupPattern != "" {
			if _, err := regexp.Compile(r.GroupPattern); err != nil {
				return fmt.Errorf("rule %q: invalid group_pattern: %w", r.ID, err)
			}
		}
	}
	return nil
}
