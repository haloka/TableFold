package dba

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// RiskLevel classifies mutation risk per docs/dba/30-safety.md.
type RiskLevel string

const (
	RiskRead        RiskLevel = "read"
	RiskLow         RiskLevel = "low"
	RiskHigh        RiskLevel = "high"
	RiskDestructive RiskLevel = "destructive"
)

// LockLevel describes expected lock impact of an individual ChangePlan step.
type LockLevel string

const (
	LockNone           LockLevel = "none"
	LockMetadata       LockLevel = "metadata"
	LockExclusiveTable LockLevel = "exclusive_table"
	LockExclusiveDB    LockLevel = "exclusive_db"
)

// PlanStep represents one step inside a reviewable ChangePlan.
type PlanStep struct {
	Index        int       `json:"index"`
	Title        string    `json:"title"`
	Statement    string    `json:"statement"`
	RawStatement string    `json:"-"` // Optional unredacted statement when Statement is masked for display/audit.
	Lock         LockLevel `json:"lock"`
	Note         string    `json:"note,omitempty"`
	OutsideTx    bool      `json:"outsideTx,omitempty"`
}

// ChangePlan bundles an actionable DDL / PRAGMA / maintenance script plus risk & lock cost.
type ChangePlan struct {
	ID             string         `json:"id"`
	ConnID         string         `json:"connId"`
	Kind           string         `json:"kind"` // "sqlite_rebuild" | "sqlite_pragma" | "generic"
	Schema         string         `json:"schema,omitempty"`
	Engine         driver.Dialect `json:"engine"`
	Env            driver.EnvTag  `json:"env"`
	Title          string         `json:"title"`
	TargetObject   string         `json:"targetObject,omitempty"`
	Risk           RiskLevel      `json:"risk"`
	ConfirmMode    string         `json:"confirmMode"` // "none" | "click" | "conn_name" | "conn_and_object"
	Warnings       []string       `json:"warnings,omitempty"`
	Prechecks      []string       `json:"prechecks,omitempty"`
	EstimatedBytes int64          `json:"estimatedBytes,omitempty"`
	Steps          []PlanStep     `json:"steps"`
	CombinedScript string         `json:"combinedScript"`
	RollbackScript string         `json:"rollbackScript,omitempty"`
	CreatedAt      int64          `json:"createdAt"`

	// Internal execution metadata for special multi-step guards (like SQLite Step 11 FK check).
	SQLiteFKCheckSchema string   `json:"-"`
	OutsideTxPre        []string `json:"-"`
	InsideTx            []string `json:"-"`
	OutsideTxPost       []string `json:"-"`
}

// ConfirmModeFor maps connection environment tier and action risk to confirmation policy.
func ConfirmModeFor(env driver.EnvTag, risk RiskLevel) string {
	switch risk {
	case RiskRead:
		return "none"
	case RiskLow:
		if env == driver.EnvProd || env == driver.EnvStaging {
			return "click"
		}
		return "none"
	case RiskHigh:
		if env == driver.EnvProd {
			return "conn_name"
		}
		return "click"
	case RiskDestructive:
		if env == driver.EnvProd {
			return "conn_and_object"
		}
		if env == driver.EnvStaging {
			return "object_name"
		}
		return "click"
	default:
		return "click"
	}
}

// ValidateConfirmation checks confirmText against the required confirmation policy (English locale).
func ValidateConfirmation(plan *ChangePlan, conn driver.ConnectionProfile, confirmText string) error {
	return ValidateConfirmationWithLocale(plan, conn, confirmText, i18n.LocaleEN)
}

// ValidateConfirmationWithLocale checks confirmText against the required confirmation policy using loc.
func ValidateConfirmationWithLocale(plan *ChangePlan, conn driver.ConnectionProfile, confirmText string, loc i18n.Locale) error {
	trimmed := strings.TrimSpace(confirmText)
	switch plan.ConfirmMode {
	case "conn_name":
		if trimmed != conn.Name {
			return fmt.Errorf("%s", i18n.TLocale(loc, "dba.cp_confirm_conn_name", conn.Name))
		}
	case "object_name":
		if trimmed != plan.TargetObject {
			return fmt.Errorf("%s", i18n.TLocale(loc, "dba.cp_confirm_object_name", plan.TargetObject))
		}
	case "conn_and_object":
		want1 := conn.Name + "/" + plan.TargetObject
		want2 := conn.Name + " " + plan.TargetObject
		if trimmed != want1 && trimmed != want2 {
			return fmt.Errorf("%s", i18n.TLocale(loc, "dba.cp_confirm_conn_and_obj", want1))
		}
	}
	return nil
}

// PlanRegistry temporarily retains generated ChangePlans so ApplyPlan runs server-validated steps by ID.
type PlanRegistry struct {
	mu    sync.Mutex
	seq   int64
	plans map[string]*ChangePlan
}

func NewPlanRegistry() *PlanRegistry {
	return &PlanRegistry{plans: map[string]*ChangePlan{}}
}

func (r *PlanRegistry) Register(p *ChangePlan) *ChangePlan {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	if p.ID == "" {
		p.ID = fmt.Sprintf("plan-%d-%d", time.Now().UnixMilli(), r.seq)
	}
	if p.CreatedAt == 0 {
		p.CreatedAt = time.Now().UnixMilli()
	}
	if p.CombinedScript == "" && len(p.Steps) > 0 {
		var lines []string
		for _, st := range p.Steps {
			lines = append(lines, fmt.Sprintf("-- Step %d [%s]: %s", st.Index, st.Lock, st.Title))
			if strings.TrimSpace(st.Statement) != "" {
				lines = append(lines, st.Statement)
			}
		}
		p.CombinedScript = strings.Join(lines, "\n\n")
	}
	r.pruneLocked()
	r.plans[p.ID] = p
	return p
}

func (r *PlanRegistry) Get(id string) (*ChangePlan, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.plans[id]
	return p, ok
}

func (r *PlanRegistry) pruneLocked() {
	if len(r.plans) <= 128 {
		return
	}
	cutoff := time.Now().Add(-6 * time.Hour).UnixMilli()
	for id, p := range r.plans {
		if p.CreatedAt < cutoff {
			delete(r.plans, id)
		}
	}
}
