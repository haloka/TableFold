package mongoql

import (
	"fmt"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// GenerateSetRequest describes a double-click edit on a MongoDB document field/node.
type GenerateSetRequest struct {
	Collection    string      `json:"collection"`
	DocIDEJSON    string      `json:"docIdEjson"`
	Path          string      `json:"path"`
	PathSegments  []string    `json:"pathSegments,omitempty"`
	OldValueEJSON string      `json:"oldValueEjson,omitempty"`
	OldMissing    bool        `json:"oldMissing,omitempty"`
	NewValueEJSON string      `json:"newValueEjson"`
	GuardOld      bool        `json:"guardOld"`
	Locale        i18n.Locale `json:"-"`
}

// GenerateSetResult carries the generated shell update statement and metadata notes.
type GenerateSetResult struct {
	Statement      string `json:"statement"`
	UsedSetField   bool   `json:"usedSetField,omitempty"`
	TypeChangeNote string `json:"typeChangeNote,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

// GenerateSet produces a concurrency-safe MongoDB updateOne statement (or $setField pipeline for dotted/$ keys).
func GenerateSet(req GenerateSetRequest) (GenerateSetResult, error) {
	coll := strings.TrimSpace(req.Collection)
	if coll == "" {
		return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_coll"))
	}
	if strings.TrimSpace(req.DocIDEJSON) == "" {
		return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_id"))
	}

	segs := req.PathSegments
	if len(segs) == 0 {
		if strings.TrimSpace(req.Path) == "" {
			return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_path"))
		}
		segs = strings.Split(req.Path, ".")
	}
	for _, s := range segs {
		if s == "_id" && len(segs) == 1 {
			return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_no_edit_id"))
		}
	}

	idLit, _, err := driver.EJSONValueToShellLiteral([]byte(req.DocIDEJSON))
	if err != nil {
		return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_id_ejson"), err)
	}

	newLit, newType, err := driver.EJSONValueToShellLiteral([]byte(req.NewValueEJSON))
	if err != nil {
		return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_new_ejson"), err)
	}

	var oldLit, oldType string
	if !req.OldMissing && strings.TrimSpace(req.OldValueEJSON) != "" {
		oldLit, oldType, err = driver.EJSONValueToShellLiteral([]byte(req.OldValueEJSON))
		if err != nil {
			return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_old_ejson"), err)
		}
	}

	var typeNote string
	if oldType != "" && newType != "" && oldType != newType {
		typeNote = i18n.TLocale(req.Locale, "mongoql.setgen_type_change", oldType, newType)
	}

	needsSetField := false
	for _, s := range segs {
		if strings.Contains(s, ".") || strings.HasPrefix(s, "$") {
			needsSetField = true
			break
		}
	}

	guardComment := i18n.TLocale(req.Locale, "mongoql.setgen_guard_comment")
	dotPath := strings.Join(segs, ".")
	filterParts := []string{fmt.Sprintf("_id: %s", idLit)}
	if req.GuardOld && !needsSetField {
		if req.OldMissing {
			filterParts = append(filterParts, fmt.Sprintf("%q: { $exists: false }", dotPath))
		} else if oldLit != "" {
			filterParts = append(filterParts, fmt.Sprintf("%q: %s /* %s */", dotPath, oldLit, guardComment))
		}
	}

	collRef := formatShellCollRef(coll)

	if needsSetField {
		// MongoDB 5.0+ $setField handles field names containing '.' or starting with '$'.
		updateExpr := buildNestedSetFieldExpr(segs, newLit)
		var filterExtra string
		if req.GuardOld {
			if req.OldMissing {
				filterExtra = fmt.Sprintf(", $expr: { $eq: [{ $type: %s }, \"missing\"] }", buildNestedGetFieldExpr(segs))
			} else if oldLit != "" {
				filterExtra = fmt.Sprintf(", $expr: { $eq: [%s, { $literal: %s }] } /* %s */", buildNestedGetFieldExpr(segs), oldLit, guardComment)
			}
		}
		stmt := fmt.Sprintf("%s.updateOne(\n  { _id: %s%s },\n  [{ $replaceWith: %s }]\n)", collRef, idLit, filterExtra, updateExpr)
		note := i18n.TLocale(req.Locale, "mongoql.setgen_setfield_note")
		if typeNote != "" {
			note += "；" + typeNote
		}
		return GenerateSetResult{
			Statement:      stmt,
			UsedSetField:   true,
			TypeChangeNote: typeNote,
			Notes:          note,
		}, nil
	}

	stmt := fmt.Sprintf("%s.updateOne(\n  { %s },\n  { $set: { %q: %s } }\n)", collRef, strings.Join(filterParts, ", "), dotPath, newLit)
	if typeNote != "" {
		stmt += fmt.Sprintf(" // %s", typeNote)
	}
	return GenerateSetResult{
		Statement:      stmt,
		UsedSetField:   false,
		TypeChangeNote: typeNote,
		Notes:          typeNote,
	}, nil
}

func formatShellCollRef(coll string) string {
	for i, r := range coll {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if !(isAlpha || (i > 0 && isDigit)) {
			return fmt.Sprintf("db.getCollection(%q)", coll)
		}
	}
	return "db." + coll
}

func buildNestedGetFieldExpr(segs []string) string {
	cur := `"$$ROOT"`
	for _, s := range segs {
		cur = fmt.Sprintf("{ $getField: { field: { $literal: %q }, input: %s } }", s, cur)
	}
	return cur
}

func buildNestedSetFieldExpr(segs []string, newLit string) string {
	if len(segs) == 1 {
		return fmt.Sprintf("{ $setField: { field: { $literal: %q }, input: \"$$ROOT\", value: { $literal: %s } } }", segs[0], newLit)
	}
	// Recursively update nested object path via $setField + $ifNull/$getField.
	var build func(idx int, inputExpr string) string
	build = func(idx int, inputExpr string) string {
		fieldLit := fmt.Sprintf("{ $literal: %q }", segs[idx])
		if idx == len(segs)-1 {
			return fmt.Sprintf("{ $setField: { field: %s, input: %s, value: { $literal: %s } } }", fieldLit, inputExpr, newLit)
		}
		childInput := fmt.Sprintf("{ $ifNull: [{ $getField: { field: %s, input: %s } }, {}] }", fieldLit, inputExpr)
		childVal := build(idx+1, childInput)
		return fmt.Sprintf("{ $setField: { field: %s, input: %s, value: %s } }", fieldLit, inputExpr, childVal)
	}
	return build(0, `"$$ROOT"`)
}
