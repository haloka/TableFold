package dba

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/redisql"
)

// PrivilegeEditRequest describes a controlled user/role/privilege mutation plan.
type PrivilegeEditRequest struct {
	ConnID          string   `json:"connId"`
	Operation       string   `json:"operation"` // "create_user" | "alter_password" | "lock_user" | "unlock_user" | "grant" | "revoke" | "drop_user" | "fix_risk"
	Username        string   `json:"username"`
	Host            string   `json:"host,omitempty"`       // MySQL host (default '%') or Mongo user db (default 'admin')
	Password        string   `json:"password,omitempty"`
	AuthPlugin      string   `json:"authPlugin,omitempty"` // MySQL caching_sha2_password etc.
	Database        string   `json:"database,omitempty"`   // Scope DB / Schema
	Object          string   `json:"object,omitempty"`     // Table / Collection or '*'
	Privileges      []string `json:"privileges,omitempty"` // SQL privileges or PG/Mongo roles
	WithGrantOption bool     `json:"withGrantOption,omitempty"`
	RawFixSQL       string   `json:"rawFixSql,omitempty"`  // Used when operation == "fix_risk"
}

// PlanPrivilegeChange builds an auditable, secret-redacted ChangePlan for user & privilege management.
func PlanPrivilegeChange(drv driver.DBDriver, req PrivilegeEditRequest) (*ChangePlan, error) {
	return PlanPrivilegeChangeWithLocale(drv, req, i18n.LocaleEN)
}

// PlanPrivilegeChangeWithLocale builds an auditable, secret-redacted ChangePlan localized in loc.
func PlanPrivilegeChangeWithLocale(drv driver.DBDriver, req PrivilegeEditRequest, loc i18n.Locale) (*ChangePlan, error) {
	dialect := drv.Dialect()
	profile := drv.Profile()
	if dialect == driver.DialectSQLite {
		return nil, driver.ErrNotSupported{
			Feature: driver.FeatInternalsSecurity,
			Reason:  i18n.TLocale(loc, "dba.priv_sqlite_unsupported"),
			Locale:  loc,
		}
	}

	op := strings.ToLower(strings.TrimSpace(req.Operation))
	if op == "fix_risk" {
		raw := strings.TrimSpace(req.RawFixSQL)
		if raw == "" {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_fix_empty"))
		}
		if strings.Contains(raw, "<new_strong_password>") {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_fix_placeholder"))
		}
		subject := strings.TrimSpace(req.Username)
		if subject == "" {
			subject = "privilege_fix"
		}
		risk := RiskHigh
		var steps []PlanStep
		var maskedLines []string

		if dialect == driver.DialectMongoDB {
			clean := strings.TrimSpace(stripLeadingSQLComments(raw))
			lower := strings.ToLower(clean)
			allowedMongo := strings.Contains(lower, "revokerolesfromuser(") ||
				strings.Contains(lower, "grantrolestouser(") ||
				strings.Contains(lower, "dropuser(") ||
				strings.Contains(lower, "updateuser(")
			if !allowedMongo {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_fix_mongo_only"))
			}
			if strings.Contains(lower, "dropuser(") {
				risk = RiskDestructive
			}
			masked := audit.RedactSecrets(clean)
			maskedLines = append(maskedLines, masked)
			steps = append(steps, PlanStep{
				Index:        1,
				Title:        i18n.TLocale(loc, "dba.priv_fix_mongo_step"),
				Statement:    masked,
				RawStatement: clean,
				Lock:         LockNone,
			})
		} else if dialect == driver.DialectRedis {
			clean := strings.TrimSpace(raw)
			upper := strings.ToUpper(clean)
			allowedRedis := strings.HasPrefix(upper, "ACL SETUSER ") || strings.HasPrefix(upper, "ACL DELUSER ")
			if !allowedRedis {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_fix_only"))
			}
			if strings.HasPrefix(upper, "ACL DELUSER ") {
				risk = RiskDestructive
			}
			masked := audit.RedactSecrets(clean)
			maskedLines = append(maskedLines, masked)
			steps = append(steps, PlanStep{
				Index:        1,
				Title:        i18n.TLocale(loc, "dba.redis_priv_fix_step"),
				Statement:    masked,
				RawStatement: clean,
				Lock:         LockNone,
			})
		} else {
			stmts := executor.SplitStatementsWithDialect(raw, dialect)
			for _, st := range stmts {
				clean := strings.TrimSpace(stripLeadingSQLComments(st.Text))
				if clean == "" {
					continue
				}
				upper := strings.ToUpper(clean)
				allowedPrefix := strings.HasPrefix(upper, "GRANT ") ||
					strings.HasPrefix(upper, "REVOKE ") ||
					strings.HasPrefix(upper, "ALTER USER ") ||
					strings.HasPrefix(upper, "ALTER ROLE ") ||
					strings.HasPrefix(upper, "DROP USER ") ||
					strings.HasPrefix(upper, "DROP ROLE ")
				if !allowedPrefix {
					return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_fix_sql_only"))
				}
				if strings.HasPrefix(upper, "DROP USER ") || strings.HasPrefix(upper, "DROP ROLE ") {
					risk = RiskDestructive
				}
				execStmt := ensureSemi(clean)
				masked := audit.RedactSecrets(execStmt)
				maskedLines = append(maskedLines, masked)
				steps = append(steps, PlanStep{
					Index:        len(steps) + 1,
					Title:        i18n.TLocale(loc, "dba.priv_fix_sql_step", len(steps)+1),
					Statement:    masked,
					RawStatement: execStmt,
					Lock:         LockNone,
				})
			}
		}
		if len(steps) == 0 {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_fix_no_stmts"))
		}
		return &ChangePlan{
			ConnID:         profile.ID,
			Kind:           "privilege_edit",
			Schema:         req.Database,
			Engine:         dialect,
			Env:            profile.Env,
			Title:          i18n.TLocale(loc, "dba.priv_fix_plan_title", subject),
			TargetObject:   subject,
			Risk:           risk,
			ConfirmMode:    ConfirmModeFor(profile.Env, risk),
			Warnings:       []string{i18n.TLocale(loc, "dba.priv_fix_plan_warn")},
			Steps:          steps,
			CombinedScript: strings.Join(maskedLines, "\n"),
		}, nil
	}

	user := strings.TrimSpace(req.Username)
	if user == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_username_required"))
	}

	var (
		rawStmts []string
		stepTitle string
		risk      = RiskHigh
		warnings  []string
	)

	switch {
	case dialect.IsMySQLFamily():
		host := strings.TrimSpace(req.Host)
		if host == "" {
			host = "%"
		}
		account := fmt.Sprintf("'%s'@'%s'", escapeMySQLString(user), escapeMySQLString(host))
		plugin := strings.TrimSpace(req.AuthPlugin)
		switch op {
		case "create_user":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_pw_required"))
			}
			authClause := fmt.Sprintf("IDENTIFIED BY '%s'", escapeMySQLString(req.Password))
			if plugin != "" {
				authClause = fmt.Sprintf("IDENTIFIED WITH %s BY '%s'", safeTokenIdent(plugin), escapeMySQLString(req.Password))
			}
			rawStmts = append(rawStmts, fmt.Sprintf("CREATE USER %s %s;", account, authClause))
			if len(req.Privileges) > 0 {
				privList := normalizePrivilegeTokens(req.Privileges)
				scope := formatMySQLScope(req.Database, req.Object)
				g := fmt.Sprintf("GRANT %s ON %s TO %s", strings.Join(privList, ", "), scope, account)
				if req.WithGrantOption {
					g += " WITH GRANT OPTION"
				}
				rawStmts = append(rawStmts, g+";")
			}
			stepTitle = i18n.TLocale(loc, "dba.priv_mysql_create_title", account)
		case "alter_password":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_pw_empty"))
			}
			authClause := fmt.Sprintf("IDENTIFIED BY '%s'", escapeMySQLString(req.Password))
			if plugin != "" {
				authClause = fmt.Sprintf("IDENTIFIED WITH %s BY '%s'", safeTokenIdent(plugin), escapeMySQLString(req.Password))
			}
			rawStmts = append(rawStmts, fmt.Sprintf("ALTER USER %s %s;", account, authClause))
			stepTitle = i18n.TLocale(loc, "dba.priv_mysql_pw_title", account)
		case "lock_user":
			rawStmts = append(rawStmts, fmt.Sprintf("ALTER USER %s ACCOUNT LOCK;", account))
			stepTitle = i18n.TLocale(loc, "dba.priv_title_lock", account)
		case "unlock_user":
			rawStmts = append(rawStmts, fmt.Sprintf("ALTER USER %s ACCOUNT UNLOCK;", account))
			stepTitle = i18n.TLocale(loc, "dba.priv_title_unlock", account)
		case "grant", "revoke":
			privList := normalizePrivilegeTokens(req.Privileges)
			if len(privList) == 0 {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_no_grants"))
			}
			scope := formatMySQLScope(req.Database, req.Object)
			if op == "grant" {
				g := fmt.Sprintf("GRANT %s ON %s TO %s", strings.Join(privList, ", "), scope, account)
				if req.WithGrantOption {
					g += " WITH GRANT OPTION"
				}
				rawStmts = append(rawStmts, g+";")
				stepTitle = i18n.TLocale(loc, "dba.priv_mysql_grant_title", account, scope)
			} else {
				rawStmts = append(rawStmts, fmt.Sprintf("REVOKE %s ON %s FROM %s;", strings.Join(privList, ", "), scope, account))
				stepTitle = i18n.TLocale(loc, "dba.priv_mysql_revoke_title", account, scope)
			}
		case "drop_user":
			risk = RiskDestructive
			rawStmts = append(rawStmts, fmt.Sprintf("DROP USER %s;", account))
			stepTitle = i18n.TLocale(loc, "dba.priv_title_drop", account)
			warnings = append(warnings, i18n.TLocale(loc, "dba.priv_mysql_drop_warn"))
		default:
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_unsupported_op", req.Operation))
		}

	case dialect == driver.DialectPostgres:
		qUser := quoteIdentFor(driver.DialectPostgres, user)
		schema := driver.PostgresNamespace(req.Database)
		qSchema := quoteIdentFor(driver.DialectPostgres, schema)
		switch op {
		case "create_user":
			if req.Password == "" {
				rawStmts = append(rawStmts, fmt.Sprintf("CREATE ROLE %s LOGIN;", qUser))
			} else {
				rawStmts = append(rawStmts, fmt.Sprintf("CREATE ROLE %s WITH LOGIN PASSWORD '%s';", qUser, strings.ReplaceAll(req.Password, "'", "''")))
			}
			if len(req.Privileges) > 0 {
				privList := normalizePrivilegeTokens(req.Privileges)
				rawStmts = append(rawStmts, formatPGGrantStmts("GRANT", privList, qSchema, req.Object, qUser)...)
			}
			stepTitle = i18n.TLocale(loc, "dba.priv_pg_create_title", user)
		case "alter_password":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_pw_empty"))
			}
			rawStmts = append(rawStmts, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", qUser, strings.ReplaceAll(req.Password, "'", "''")))
			stepTitle = i18n.TLocale(loc, "dba.priv_pg_pw_title", user)
		case "lock_user":
			rawStmts = append(rawStmts, fmt.Sprintf("ALTER ROLE %s NOLOGIN;", qUser))
			stepTitle = i18n.TLocale(loc, "dba.priv_pg_lock_title", user)
		case "unlock_user":
			rawStmts = append(rawStmts, fmt.Sprintf("ALTER ROLE %s LOGIN;", qUser))
			stepTitle = i18n.TLocale(loc, "dba.priv_pg_unlock_title", user)
		case "grant", "revoke":
			privList := normalizePrivilegeTokens(req.Privileges)
			if len(privList) == 0 {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_pg_no_grants"))
			}
			verb := "GRANT"
			titleKey := "dba.priv_pg_grant_title"
			if op == "revoke" {
				verb = "REVOKE"
				titleKey = "dba.priv_pg_revoke_title"
			}
			rawStmts = append(rawStmts, formatPGGrantStmts(verb, privList, qSchema, req.Object, qUser)...)
			stepTitle = i18n.TLocale(loc, titleKey, user, schema)
		case "drop_user":
			risk = RiskDestructive
			rawStmts = append(rawStmts, fmt.Sprintf("DROP ROLE %s;", qUser))
			stepTitle = i18n.TLocale(loc, "dba.priv_pg_drop_title", user)
			warnings = append(warnings, i18n.TLocale(loc, "dba.priv_pg_drop_warn"))
		default:
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_unsupported_op", req.Operation))
		}

	case dialect == driver.DialectMongoDB:
		userDB := strings.TrimSpace(req.Host)
		if userDB == "" {
			userDB = strings.TrimSpace(req.Database)
		}
		if userDB == "" {
			userDB = "admin"
		}
		targetDB := strings.TrimSpace(req.Database)
		if targetDB == "" {
			targetDB = profile.Database
		}
		if targetDB == "" {
			targetDB = "test"
		}
		roles := buildMongoRoleDocs(req.Privileges, targetDB)
		switch op {
		case "create_user":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_mongo_pw_required"))
			}
			if roles == "[]" {
				roles = fmt.Sprintf(`[{ role: "read", db: %q }]`, targetDB)
			}
			rawStmts = append(rawStmts, fmt.Sprintf(`db.getSiblingDB(%q).createUser({ user: %q, pwd: %q, roles: %s })`, userDB, user, req.Password, roles))
			stepTitle = i18n.TLocale(loc, "dba.priv_mongo_create_title", user, userDB)
		case "alter_password":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_pw_empty"))
			}
			rawStmts = append(rawStmts, fmt.Sprintf(`db.getSiblingDB(%q).changeUserPassword(%q, %q)`, userDB, user, req.Password))
			stepTitle = i18n.TLocale(loc, "dba.priv_mongo_pw_title", user, userDB)
		case "grant":
			if roles == "[]" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_mongo_grant_roles_required"))
			}
			rawStmts = append(rawStmts, fmt.Sprintf(`db.getSiblingDB(%q).grantRolesToUser(%q, %s)`, userDB, user, roles))
			stepTitle = i18n.TLocale(loc, "dba.priv_mongo_grant_title", user, userDB)
		case "revoke":
			if roles == "[]" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_mongo_revoke_roles_required"))
			}
			rawStmts = append(rawStmts, fmt.Sprintf(`db.getSiblingDB(%q).revokeRolesFromUser(%q, %s)`, userDB, user, roles))
			stepTitle = i18n.TLocale(loc, "dba.priv_mongo_revoke_title", user, userDB)
		case "drop_user":
			risk = RiskDestructive
			rawStmts = append(rawStmts, fmt.Sprintf(`db.getSiblingDB(%q).dropUser(%q)`, userDB, user))
			stepTitle = i18n.TLocale(loc, "dba.priv_mongo_drop_title", user, userDB)
		default:
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_mongo_unsupported_op", req.Operation))
		}
	case dialect == driver.DialectRedis:
		if strings.IndexFunc(user, isInvalidRedisACLIdentRune) >= 0 {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_bad_user", user))
		}
		rules, rerr := sanitizeRedisACLRules(req.Privileges, loc)
		if rerr != nil {
			return nil, rerr
		}
		switch op {
		case "create_user":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_pw_required"))
			}
			if rules == "" {
				rules = "~* +@read"
			}
			rawStmts = append(rawStmts, fmt.Sprintf("ACL SETUSER %s on %s %s", user, formatRedisACLPasswordArg(req.Password), rules))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_create_title", user)
		case "alter_password":
			if req.Password == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_pw_required"))
			}
			rawStmts = append(rawStmts, fmt.Sprintf("ACL SETUSER %s resetpass %s", user, formatRedisACLPasswordArg(req.Password)))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_pw_title", user)
		case "lock_user":
			rawStmts = append(rawStmts, fmt.Sprintf("ACL SETUSER %s off", user))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_revoke_title", user)
		case "unlock_user":
			rawStmts = append(rawStmts, fmt.Sprintf("ACL SETUSER %s on", user))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_grant_title", user)
		case "grant":
			if rules == "" {
				rules = "+@read"
			}
			rawStmts = append(rawStmts, fmt.Sprintf("ACL SETUSER %s %s", user, rules))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_grant_title", user)
		case "revoke":
			if rules == "" {
				rules = "-@write -@dangerous"
			}
			rawStmts = append(rawStmts, fmt.Sprintf("ACL SETUSER %s %s", user, rules))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_revoke_title", user)
		case "drop_user":
			risk = RiskDestructive
			rawStmts = append(rawStmts, fmt.Sprintf("ACL DELUSER %s", user))
			stepTitle = i18n.TLocale(loc, "dba.redis_priv_drop_title", user)
		default:
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.priv_unsupported_op", req.Operation))
		}
	}

	steps := make([]PlanStep, 0, len(rawStmts))
	maskedList := make([]string, 0, len(rawStmts))
	for i, raw := range rawStmts {
		masked := audit.RedactSecrets(raw)
		maskedList = append(maskedList, masked)
		steps = append(steps, PlanStep{
			Index:        i + 1,
			Title:        stepTitle,
			Statement:    masked,
			RawStatement: raw,
			Lock:         LockNone,
		})
	}

	return &ChangePlan{
		ConnID:         profile.ID,
		Kind:           "privilege_edit",
		Schema:         req.Database,
		Engine:         dialect,
		Env:            profile.Env,
		Title:          stepTitle,
		TargetObject:   user,
		Risk:           risk,
		ConfirmMode:    ConfirmModeFor(profile.Env, risk),
		Warnings:       warnings,
		Steps:          steps,
		CombinedScript: strings.Join(maskedList, "\n"),
	}, nil
}

func safeTokenIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "caching_sha2_password"
	}
	return b.String()
}

func normalizePrivilegeTokens(privs []string) []string {
	var out []string
	for _, p := range privs {
		clean := strings.TrimSpace(p)
		if clean == "" {
			continue
		}
		// Strip semicolons/newlines to prevent stacked injection
		clean = strings.ReplaceAll(clean, ";", "")
		clean = strings.ReplaceAll(clean, "\n", " ")
		if clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

func formatMySQLScope(database, object string) string {
	db := strings.TrimSpace(database)
	obj := strings.TrimSpace(object)
	if db == "" || db == "*" {
		if obj == "" || obj == "*" {
			return "*.*"
		}
		return "*." + quoteIdentFor(driver.DialectMySQL, obj)
	}
	qdb := quoteIdentFor(driver.DialectMySQL, db)
	if obj == "" || obj == "*" {
		return qdb + ".*"
	}
	return qdb + "." + quoteIdentFor(driver.DialectMySQL, obj)
}

func formatPGGrantStmts(verb string, privs []string, qSchema, object, qUser string) []string {
	prep := "TO"
	if verb == "REVOKE" {
		prep = "FROM"
	}
	obj := strings.TrimSpace(object)
	privJoined := strings.Join(privs, ", ")
	if obj == "" || obj == "*" {
		return []string{
			fmt.Sprintf("%s USAGE ON SCHEMA %s %s %s;", verb, qSchema, prep, qUser),
			fmt.Sprintf("%s %s ON ALL TABLES IN SCHEMA %s %s %s;", verb, privJoined, qSchema, prep, qUser),
		}
	}
	qObj := quoteIdentFor(driver.DialectPostgres, obj)
	return []string{
		fmt.Sprintf("%s USAGE ON SCHEMA %s %s %s;", verb, qSchema, prep, qUser),
		fmt.Sprintf("%s %s ON TABLE %s.%s %s %s;", verb, privJoined, qSchema, qObj, prep, qUser),
	}
}

func buildMongoRoleDocs(roles []string, defaultDB string) string {
	var parts []string
	for _, r := range roles {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		roleName := r
		roleDB := defaultDB
		if at := strings.Index(r, "@"); at > 0 {
			roleName = strings.TrimSpace(r[:at])
			roleDB = strings.TrimSpace(r[at+1:])
		}
		if roleName == "root" || roleName == "userAdminAnyDatabase" || roleName == "dbAdminAnyDatabase" || roleName == "readAnyDatabase" || roleName == "readWriteAnyDatabase" {
			if !strings.Contains(r, "@") {
				roleDB = "admin"
			}
		}
		parts = append(parts, fmt.Sprintf(`{ role: %q, db: %q }`, roleName, roleDB))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func isInvalidRedisACLIdentRune(r rune) bool {
	return unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '"' || r == '\'' || r == '\\'
}

func formatRedisACLPasswordArg(pw string) string {
	safeBare := pw != "" && strings.IndexFunc(pw, func(r rune) bool {
		return unicode.IsSpace(r) || r < 0x21 || r > 0x7e || r == '"' || r == '\'' || r == '\\' || r == '#'
	}) < 0
	if safeBare {
		return ">" + pw
	}
	return redisql.EscapeRedisArg([]byte(">" + pw))
}

func sanitizeRedisACLRules(privs []string, loc i18n.Locale) (string, error) {
	var tokens []string
	for _, raw := range privs {
		for _, tok := range strings.Fields(raw) {
			if tok == "" {
				continue
			}
			if strings.IndexFunc(tok, isInvalidRedisACLIdentRune) >= 0 {
				return "", fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_bad_rule", tok))
			}
			if strings.HasPrefix(tok, ">") || strings.HasPrefix(tok, "<") || strings.HasPrefix(tok, "#") {
				return "", fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_bad_rule", tok))
			}
			switch strings.ToLower(tok) {
			case "on", "off", "nopass", "resetpass", "resetkeys", "resetchannels",
				"allkeys", "allchannels", "allcommands", "nocommands",
				"sanitize-payload", "skip-sanitize-payload", "reset":
				tokens = append(tokens, tok)
			default:
				first := tok[0]
				if first == '+' || first == '-' || first == '~' || first == '&' || first == '%' {
					tokens = append(tokens, tok)
				} else {
					return "", fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_priv_bad_rule", tok))
				}
			}
		}
	}
	return strings.Join(tokens, " "), nil
}
