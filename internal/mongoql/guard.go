package mongoql

import (
	"errors"
	"math"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var (
	// ErrProdEmptyFilter is returned when updateMany/deleteMany has an empty filter {} on a PROD connection.
	ErrProdEmptyFilter = errors.New("prod empty filter rejected")
	// ErrReadOnlyViolation is returned when a read-only MongoDB connection attempts a mutating command.
	ErrReadOnlyViolation = errors.New("read-only connection violation")
)

type guardError struct {
	sentinel error
	msg      string
}

func (e guardError) Error() string { return e.msg }
func (e guardError) Unwrap() error { return e.sentinel }

// RiskTier mirrors dba.RiskLevel without introducing a circular dependency.
type RiskTier string

const (
	RiskRead        RiskTier = "read"
	RiskLow         RiskTier = "low"
	RiskHigh        RiskTier = "high"
	RiskDestructive RiskTier = "destructive"
)

var readOnlyRunCommandWhitelist = map[string]bool{
	"find":             true,
	"aggregate":        true,
	"count":            true,
	"distinct":         true,
	"explain":          true,
	"listCollections":  true,
	"listIndexes":      true,
	"collStats":        true,
	"dbStats":          true,
	"serverStatus":     true,
	"replSetGetStatus": true,
	"hello":            true,
	"isMaster":         true,
	"ismaster":         true,
	"currentOp":        true,
	"getParameter":     true,
	"connectionStatus": true,
	"usersInfo":        true,
	"rolesInfo":        true,
	"ping":             true,
	"buildInfo":        true,
	"balancerStatus":   true,
}

func isTruthyBsonOption(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return !math.IsNaN(x) && x != 0
	case bson.Decimal128:
		s := strings.TrimSpace(x.String())
		return s != "" && s != "0" && s != "0.0"
	case string:
		s := strings.TrimSpace(strings.ToLower(x))
		return s == "true" || s == "1"
	default:
		return v != nil
	}
}

func isNonRepairValidateCommand(cmd DocCommand) bool {
	if (cmd.Op != "runCommand" && cmd.Op != "adminCommand") || len(cmd.Command) == 0 || cmd.Command[0].Key != "validate" {
		return false
	}
	for _, el := range cmd.Command {
		if el.Key == "repair" && isTruthyBsonOption(el.Value) {
			return false
		}
	}
	return true
}

// PipelineHasWriteStage reports whether an aggregation pipeline ends with or contains $out / $merge.
func PipelineHasWriteStage(pipeline []bson.D) (string, bool) {
	for _, st := range pipeline {
		for _, el := range st {
			if el.Key == "$out" || el.Key == "$merge" {
				return el.Key, true
			}
		}
	}
	return "", false
}

// ClassifyRisk determines the safety risk tier of a parsed DocCommand.
func ClassifyRisk(cmd DocCommand) RiskTier {
	switch cmd.Op {
	case "find", "findOne", "countDocuments", "estimatedDocumentCount", "distinct", "getIndexes", "stats", "explain":
		return RiskRead
	case "aggregate":
		if _, hasWrite := PipelineHasWriteStage(cmd.Pipeline); hasWrite {
			return RiskHigh
		}
		return RiskRead
	case "hideIndex", "unhideIndex":
		return RiskLow
	case "insertOne", "insertMany", "createIndex", "createIndexes", "createCollection", "createView", "renameCollection":
		return RiskHigh
	case "updateOne", "replaceOne", "deleteOne":
		return RiskHigh
	case "updateMany", "deleteMany":
		if len(cmd.Filter) == 0 {
			return RiskDestructive
		}
		return RiskHigh
	case "drop", "dropDatabase", "dropIndex":
		return RiskDestructive
	case "runCommand", "adminCommand":
		if len(cmd.Command) == 0 {
			return RiskHigh
		}
		firstKey := cmd.Command[0].Key
		if firstKey == "aggregate" {
			// Inspect pipeline inside raw command if present.
			for _, el := range cmd.Command {
				if el.Key == "pipeline" {
					if arr, ok := el.Value.(bson.A); ok {
						for _, item := range arr {
							if d, ok := item.(bson.D); ok {
								for _, sub := range d {
									if sub.Key == "$out" || sub.Key == "$merge" {
										return RiskHigh
									}
								}
							}
						}
					}
				}
			}
			return RiskRead
		}
		if firstKey == "validate" {
			if isNonRepairValidateCommand(cmd) {
				// Return RiskLow so validate is always audited while remaining permitted on read-only connections.
				return RiskLow
			}
			return RiskHigh
		}
		if readOnlyRunCommandWhitelist[firstKey] {
			return RiskRead
		}
		if firstKey == "drop" || firstKey == "dropDatabase" || firstKey == "dropIndexes" {
			return RiskDestructive
		}
		return RiskHigh
	default:
		return RiskHigh
	}
}

// ValidateCommand enforces read-only command whitelisting and PROD empty-filter write protection (English locale).
func ValidateCommand(cmd DocCommand, profile driver.ConnectionProfile) error {
	return ValidateCommandWithLocale(cmd, profile, i18n.LocaleEN)
}

// ValidateCommandWithLocale enforces read-only command whitelisting and PROD empty-filter write protection.
func ValidateCommandWithLocale(cmd DocCommand, profile driver.ConnectionProfile, loc i18n.Locale) error {
	return validateCommandInternal(cmd, profile, loc, false)
}

// ValidatePlanCommandWithLocale validates a pre-approved ChangePlan statement, preserving ReadOnly protection
// while allowing explicitly confirmed empty-filter clears (e.g. deleteMany({})).
func ValidatePlanCommandWithLocale(cmd DocCommand, profile driver.ConnectionProfile, loc i18n.Locale) error {
	return validateCommandInternal(cmd, profile, loc, true)
}

func validateCommandInternal(cmd DocCommand, profile driver.ConnectionProfile, loc i18n.Locale, allowConfirmedEmptyFilter bool) error {
	risk := ClassifyRisk(cmd)

	if profile.ReadOnly && risk != RiskRead && !isNonRepairValidateCommand(cmd) {
		if cmd.Op == "aggregate" {
			if stage, ok := PipelineHasWriteStage(cmd.Pipeline); ok {
				return guardError{
					sentinel: ErrReadOnlyViolation,
					msg:      i18n.TLocale(loc, "mongoql.guard_ro_pipeline_write", cmd.Line, stage),
				}
			}
		}
		return guardError{
			sentinel: ErrReadOnlyViolation,
			msg:      i18n.TLocale(loc, "mongoql.guard_ro_cmd", cmd.Line, describeCommandOp(cmd)),
		}
	}

	if !allowConfirmedEmptyFilter && (cmd.Op == "updateMany" || cmd.Op == "deleteMany") && len(cmd.Filter) == 0 {
		if profile.Env == driver.EnvProd {
			return guardError{
				sentinel: ErrProdEmptyFilter,
				msg:      i18n.TLocale(loc, "mongoql.guard_prod_empty_filter", cmd.Line, cmd.Op),
			}
		}
	}
	return nil
}

func describeCommandOp(cmd DocCommand) string {
	if (cmd.Op == "runCommand" || cmd.Op == "adminCommand") && len(cmd.Command) > 0 {
		return cmd.Op + "(" + cmd.Command[0].Key + ")"
	}
	if strings.TrimSpace(cmd.Collection) != "" && cmd.Collection != "$cmd" {
		return cmd.Collection + "." + cmd.Op
	}
	return cmd.Op
}
