package mongoql

import (
	"fmt"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// GenerateSetRequest describes a double-click edit on a MongoDB document field/node.
type GenerateSetRequest struct {
	DB            string      `json:"db,omitempty"`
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

	collRef := formatShellCollRefWithDB(req.DB, coll)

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

// GenerateMongoMutationRequest describes a document CRUD mutation in MongoDB Workbench v2.
type GenerateMongoMutationRequest struct {
	Op            string      `json:"op"` // "set" | "addField" | "unset" | "push" | "insertOne" | "replaceOne" | "deleteMany"
	DB            string      `json:"db,omitempty"`
	Collection    string      `json:"collection"`
	DocIDEJSON    string      `json:"docIdEjson,omitempty"`
	DocIDsEJSON   []string    `json:"docIdsEjson,omitempty"`
	Path          string      `json:"path,omitempty"`
	PathSegments  []string    `json:"pathSegments,omitempty"`
	OldValueEJSON string      `json:"oldValueEjson,omitempty"`
	OldMissing    bool        `json:"oldMissing,omitempty"`
	NewValueEJSON string      `json:"newValueEjson,omitempty"`
	DocumentEJSON string      `json:"documentEjson,omitempty"`
	GuardOld      bool        `json:"guardOld"`
	Locale        i18n.Locale `json:"-"`
}

// GenerateMongoMutation builds a shell statement for single-field, subdocument, full-doc, or batch-delete mutations.
func GenerateMongoMutation(req GenerateMongoMutationRequest) (GenerateSetResult, error) {
	coll := strings.TrimSpace(req.Collection)
	if coll == "" {
		return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_coll"))
	}
	collRef := formatShellCollRefWithDB(req.DB, coll)

	switch strings.TrimSpace(req.Op) {
	case "", "set":
		return GenerateSet(GenerateSetRequest{
			DB:            req.DB,
			Collection:    coll,
			DocIDEJSON:    req.DocIDEJSON,
			Path:          req.Path,
			PathSegments:  req.PathSegments,
			OldValueEJSON: req.OldValueEJSON,
			OldMissing:    req.OldMissing,
			NewValueEJSON: req.NewValueEJSON,
			GuardOld:      req.GuardOld,
			Locale:        req.Locale,
		})

	case "addField":
		return GenerateSet(GenerateSetRequest{
			DB:            req.DB,
			Collection:    coll,
			DocIDEJSON:    req.DocIDEJSON,
			Path:          req.Path,
			PathSegments:  req.PathSegments,
			OldMissing:    true,
			NewValueEJSON: req.NewValueEJSON,
			GuardOld:      req.GuardOld,
			Locale:        req.Locale,
		})

	case "unset":
		segs, dotPath, err := normalizeMutationPath(req)
		if err != nil {
			return GenerateSetResult{}, err
		}
		if strings.TrimSpace(req.DocIDEJSON) == "" {
			return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_id"))
		}
		idLit, _, err := driver.EJSONValueToShellLiteral([]byte(req.DocIDEJSON))
		if err != nil {
			return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_id_ejson"), err)
		}
		needsUnsetField := false
		for _, s := range segs {
			if strings.Contains(s, ".") || strings.HasPrefix(s, "$") {
				needsUnsetField = true
				break
			}
		}
		if needsUnsetField {
			expr := buildNestedUnsetFieldExpr(segs)
			stmt := fmt.Sprintf("%s.updateOne(\n  { _id: %s },\n  [{ $replaceWith: %s }]\n)", collRef, idLit, expr)
			return GenerateSetResult{
				Statement:    stmt,
				UsedSetField: true,
				Notes:        i18n.TLocale(req.Locale, "mongoql.setgen_unsetfield_note"),
			}, nil
		}
		filterParts := []string{fmt.Sprintf("_id: %s", idLit)}
		if req.GuardOld && strings.TrimSpace(req.OldValueEJSON) != "" && !req.OldMissing {
			oldLit, _, oerr := driver.EJSONValueToShellLiteral([]byte(req.OldValueEJSON))
			if oerr == nil && oldLit != "" {
				guardComment := i18n.TLocale(req.Locale, "mongoql.setgen_guard_comment")
				filterParts = append(filterParts, fmt.Sprintf("%q: %s /* %s */", dotPath, oldLit, guardComment))
			}
		}
		stmt := fmt.Sprintf("%s.updateOne(\n  { %s },\n  { $unset: { %q: \"\" } }\n)", collRef, strings.Join(filterParts, ", "), dotPath)
		return GenerateSetResult{Statement: stmt}, nil

	case "push":
		segs, dotPath, err := normalizeMutationPath(req)
		if err != nil {
			return GenerateSetResult{}, err
		}
		if strings.TrimSpace(req.DocIDEJSON) == "" {
			return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_id"))
		}
		idLit, _, err := driver.EJSONValueToShellLiteral([]byte(req.DocIDEJSON))
		if err != nil {
			return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_id_ejson"), err)
		}
		newLit, _, err := driver.EJSONValueToShellLiteral([]byte(req.NewValueEJSON))
		if err != nil {
			return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_new_ejson"), err)
		}
		needsSetField := false
		for _, s := range segs {
			if strings.Contains(s, ".") || strings.HasPrefix(s, "$") {
				needsSetField = true
				break
			}
		}
		if needsSetField {
			expr := buildNestedPushFieldExpr(segs, newLit)
			stmt := fmt.Sprintf("%s.updateOne(\n  { _id: %s },\n  [{ $replaceWith: %s }]\n)", collRef, idLit, expr)
			return GenerateSetResult{
				Statement:    stmt,
				UsedSetField: true,
				Notes:        i18n.TLocale(req.Locale, "mongoql.setgen_setfield_note"),
			}, nil
		}
		stmt := fmt.Sprintf("%s.updateOne(\n  { _id: %s },\n  { $push: { %q: %s } }\n)", collRef, idLit, dotPath, newLit)
		return GenerateSetResult{Statement: stmt}, nil

	case "insertOne":
		docLit, err := formatDocumentEJSONToShell(req.DocumentEJSON, req.Locale)
		if err != nil {
			return GenerateSetResult{}, err
		}
		stmt := fmt.Sprintf("%s.insertOne(%s)", collRef, docLit)
		return GenerateSetResult{Statement: stmt}, nil

	case "replaceOne":
		var idLit string
		if strings.TrimSpace(req.DocIDEJSON) != "" {
			var ierr error
			idLit, _, ierr = driver.EJSONValueToShellLiteral([]byte(req.DocIDEJSON))
			if ierr != nil {
				return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_id_ejson"), ierr)
			}
		} else {
			rv, rerr := driver.EJSONValueToRawValue([]byte(strings.TrimSpace(req.DocumentEJSON)))
			if rerr != nil || rv.Type != bson.TypeEmbeddedDocument {
				return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_bad_doc_ejson"))
			}
			idRV, lerr := rv.Document().LookupErr("_id")
			if lerr != nil || idRV.Type == 0 || idRV.Type == bson.TypeUndefined {
				return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_id"))
			}
			var lerr2 error
			idLit, _, lerr2 = driver.BSONRawValueToShellLiteral(idRV)
			if lerr2 != nil {
				return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_id_ejson"), lerr2)
			}
		}
		docLit, err := formatDocumentEJSONToShell(req.DocumentEJSON, req.Locale)
		if err != nil {
			return GenerateSetResult{}, err
		}
		stmt := fmt.Sprintf("%s.replaceOne(\n  { _id: %s },\n  %s\n)", collRef, idLit, docLit)
		return GenerateSetResult{Statement: stmt}, nil

	case "deleteMany":
		if len(req.DocIDsEJSON) == 0 {
			return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_id"))
		}
		idLits := make([]string, 0, len(req.DocIDsEJSON))
		for _, rawID := range req.DocIDsEJSON {
			lit, _, err := driver.EJSONValueToShellLiteral([]byte(rawID))
			if err != nil {
				return GenerateSetResult{}, fmt.Errorf("%s: %w", i18n.TLocale(req.Locale, "mongoql.setgen_bad_id_ejson"), err)
			}
			idLits = append(idLits, lit)
		}
		if len(idLits) == 1 {
			stmt := fmt.Sprintf("%s.deleteOne({ _id: %s })", collRef, idLits[0])
			return GenerateSetResult{Statement: stmt}, nil
		}
		stmt := fmt.Sprintf("%s.deleteMany({ _id: { $in: [%s] } })", collRef, strings.Join(idLits, ", "))
		return GenerateSetResult{Statement: stmt}, nil

	default:
		return GenerateSetResult{}, fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.unsupported_op", req.Op))
	}
}

func normalizeMutationPath(req GenerateMongoMutationRequest) ([]string, string, error) {
	segs := req.PathSegments
	if len(segs) == 0 {
		if strings.TrimSpace(req.Path) == "" {
			return nil, "", fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_missing_path"))
		}
		segs = strings.Split(req.Path, ".")
	}
	for _, s := range segs {
		if s == "_id" && len(segs) == 1 {
			return nil, "", fmt.Errorf("%s", i18n.TLocale(req.Locale, "mongoql.setgen_no_edit_id"))
		}
	}
	return segs, strings.Join(segs, "."), nil
}

func formatDocumentEJSONToShell(rawDoc string, loc i18n.Locale) (string, error) {
	trimmed := strings.TrimSpace(rawDoc)
	if trimmed == "" {
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.setgen_bad_doc_ejson"))
	}
	var doc bson.D
	if err := bson.UnmarshalExtJSON([]byte(trimmed), false, &doc); err != nil {
		return "", fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.setgen_bad_doc_ejson"), err)
	}
	lit, _, err := driver.EJSONValueToShellLiteral([]byte(trimmed))
	if err != nil {
		return "", fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.setgen_bad_doc_ejson"), err)
	}
	return lit, nil
}

func buildNestedUnsetFieldExpr(segs []string) string {
	if len(segs) == 1 {
		return fmt.Sprintf("{ $unsetField: { field: { $literal: %q }, input: \"$$ROOT\" } }", segs[0])
	}
	var build func(idx int, inputExpr string) string
	build = func(idx int, inputExpr string) string {
		fieldLit := fmt.Sprintf("{ $literal: %q }", segs[idx])
		if idx == len(segs)-1 {
			return fmt.Sprintf("{ $unsetField: { field: %s, input: %s } }", fieldLit, inputExpr)
		}
		childInput := fmt.Sprintf("{ $ifNull: [{ $getField: { field: %s, input: %s } }, {}] }", fieldLit, inputExpr)
		childVal := build(idx+1, childInput)
		return fmt.Sprintf("{ $setField: { field: %s, input: %s, value: %s } }", fieldLit, inputExpr, childVal)
	}
	return build(0, `"$$ROOT"`)
}

func formatShellCollRefWithDB(dbName, coll string) string {
	trimmedDB := strings.TrimSpace(dbName)
	if trimmedDB == "" {
		return formatShellCollRef(coll)
	}
	dbPrefix := fmt.Sprintf("db.getSiblingDB(%q)", trimmedDB)
	for i, r := range coll {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if !(isAlpha || (i > 0 && isDigit)) {
			return fmt.Sprintf("%s.getCollection(%q)", dbPrefix, coll)
		}
	}
	return dbPrefix + "." + coll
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

func buildNestedPushFieldExpr(segs []string, newLit string) string {
	var build func(idx int, inputExpr string) string
	build = func(idx int, inputExpr string) string {
		fieldLit := fmt.Sprintf("{ $literal: %q }", segs[idx])
		if idx == len(segs)-1 {
			curField := fmt.Sprintf("{ $getField: { field: %s, input: %s } }", fieldLit, inputExpr)
			arrExpr := fmt.Sprintf("{ $concatArrays: [{ $cond: [{ $isArray: %s }, %s, []] }, [{ $literal: %s }]] }", curField, curField, newLit)
			return fmt.Sprintf("{ $setField: { field: %s, input: %s, value: %s } }", fieldLit, inputExpr, arrExpr)
		}
		childInput := fmt.Sprintf("{ $ifNull: [{ $getField: { field: %s, input: %s } }, {}] }", fieldLit, inputExpr)
		childVal := build(idx+1, childInput)
		return fmt.Sprintf("{ $setField: { field: %s, input: %s, value: %s } }", fieldLit, inputExpr, childVal)
	}
	return build(0, `"$$ROOT"`)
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
