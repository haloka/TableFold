package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/user"
	"regexp"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/store"
)

const sqlSecretLit = `(?:'(?:''|\\.|[^'\\])*'|"(?:""|\\.|[^"\\])*"|\$[A-Za-z0-9_]*\$[\s\S]*?\$[A-Za-z0-9_]*\$|[xX]'[0-9A-Fa-f]*'|0[xX][0-9A-Fa-f]+)`

var (
	reSQLIdentifiedBy   = regexp.MustCompile(`(?is)\b(IDENTIFIED(?:\s+WITH\s+\S+)?\s+BY(?:\s+PASSWORD)?)\s+` + sqlSecretLit)
	reSQLIdentifiedAs   = regexp.MustCompile(`(?is)\b(IDENTIFIED\s+WITH\s+\S+\s+AS)\s+` + sqlSecretLit)
	reSQLIdentifiedVia  = regexp.MustCompile(`(?is)\b(IDENTIFIED\s+VIA\s+\S+\s+USING)\s+(?:PASSWORD\s*\(\s*` + sqlSecretLit + `\s*\)|` + sqlSecretLit + `)`)
	reSQLReplacePwd     = regexp.MustCompile(`(?is)(\bIDENTIFIED\b[^;]*?\bREPLACE)\s+` + sqlSecretLit)
	reSQLSetPassword    = regexp.MustCompile(`(?is)(\bSET\s+PASSWORD(?:\s+FOR\s+[^=;]+?)?\s*=\s*)(?:(?:OLD_)?PASSWORD\s*\(\s*` + sqlSecretLit + `\s*\)|` + sqlSecretLit + `)`)
	reSQLPasswordFunc   = regexp.MustCompile(`(?is)(\b(?:OLD_)?PASSWORD\s*\()\s*` + sqlSecretLit + `\s*(\))`)
	reSQLPasswordAttr   = regexp.MustCompile(`(?is)\b((?:WITH\s+)?(?:(?:ENCRYPTED|UNENCRYPTED)\s+)?PASSWORD(?:\s*=)?)\s+` + sqlSecretLit)
	reSQLitePragmaKey   = regexp.MustCompile(`(?is)(\bPRAGMA\s+(?:[A-Za-z0-9_\x60"]+\.)?(?:key|rekey|hexkey|textkey)\s*=\s*)(?:` + sqlSecretLit + `|[^\s;]+)`)
	reSQLitePragmaCall  = regexp.MustCompile(`(?is)(\bPRAGMA\s+(?:[A-Za-z0-9_\x60"]+\.)?(?:key|rekey|hexkey|textkey)\s*\(\s*)(?:` + sqlSecretLit + `|[^\s);]+)(\s*\))`)
	reSQLiteAttachKey   = regexp.MustCompile(`(?is)(\bATTACH\b[^;]*?\bKEY)\s+` + sqlSecretLit)
	reConnURIUserPass   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^:/\s'"@]+:)([^@\s'"]+)(@)`)
	reMongoPwdField     = regexp.MustCompile(`(?is)(["']?(?:pwd|password|secret|token|apiKey|secretAccessKey)["']?\s*:\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reMongoChangePwd    = regexp.MustCompile(`(?is)(\bchangeUserPassword\s*\(\s*[^,]+,\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reURISecretParam    = regexp.MustCompile(`(?is)\b(password|passwd|hexkey|rekey|textkey|secret_access_key|aws_secret_access_key|access_key_secret|secret_key|api_key|auth_token)\s*=\s*(?:` + sqlSecretLit + `|[^\s&;'",)]+)`)
	reURIQueryKeyParam  = regexp.MustCompile(`(?is)([?&]key)\s*=\s*(?:` + sqlSecretLit + `|[^\s&;'",)]+)`)
	reRedisEmptyUserURI = regexp.MustCompile(`(rediss?://):([^@\s'"]+)(@)`)
	reRedisAuthCmd      = regexp.MustCompile(`(?im)^(\s*AUTH(?:\s+(?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'))?\s+)(?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')(\s*(?:#.*)?)$`)
	reRedisHelloAuth    = regexp.MustCompile(`(?i)(\bHELLO\s+\d+\s+AUTH\s+\S+\s+)(?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reRedisConfigPwd    = regexp.MustCompile(`(?i)(\bCONFIG\s+SET\s+(?:requirepass|masterauth|sentinelpass)\s+)(?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reRedisAclPass      = regexp.MustCompile(`(?i)(\bACL\s+SETUSER\b[^\n]*?\s)(?:[><](?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|"[><](?:\\.|[^"\\])*"|'[><](?:\\.|[^'\\])*')`)
	reRedisMigrateAuth2 = regexp.MustCompile(`(?i)(\bMIGRATE\b[^\n]*?\bAUTH2\s+\S+\s+)(?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reRedisMigrateAuth  = regexp.MustCompile(`(?i)(\bMIGRATE\b[^\n]*?\bAUTH\s+)(?:[^\s'"]+|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
)

type clientAddrKey struct{}

// WithClientAddr attaches the caller's client address (e.g. headless HTTP remote IP) to ctx.
func WithClientAddr(ctx context.Context, addr string) context.Context {
	clean := strings.TrimSpace(addr)
	if clean == "" {
		return ctx
	}
	return context.WithValue(ctx, clientAddrKey{}, clean)
}

// ClientAddrFromContext returns the client address from ctx, fallback, or "local".
func ClientAddrFromContext(ctx context.Context, fallback string) string {
	if ctx != nil {
		if v, ok := ctx.Value(clientAddrKey{}).(string); ok && strings.TrimSpace(v) != "" && v != "desktop" {
			return strings.TrimSpace(v)
		}
	}
	fb := strings.TrimSpace(fallback)
	if fb != "" && fb != "desktop" {
		return fb
	}
	return "local"
}

// RedactSecrets masks credential literals before storing statements in audit_log or query_history.
func RedactSecrets(statement string) string {
	out := reSQLIdentifiedBy.ReplaceAllString(statement, `$1 '***'`)
	out = reSQLIdentifiedAs.ReplaceAllString(out, `$1 '***'`)
	out = reSQLIdentifiedVia.ReplaceAllString(out, `$1 '***'`)
	out = reSQLReplacePwd.ReplaceAllString(out, `$1 '***'`)
	out = reSQLSetPassword.ReplaceAllString(out, `$1'***'`)
	out = reSQLPasswordFunc.ReplaceAllString(out, `${1}'***'${2}`)
	out = reSQLPasswordAttr.ReplaceAllString(out, `$1 '***'`)
	out = reSQLitePragmaKey.ReplaceAllString(out, `$1'***'`)
	out = reSQLitePragmaCall.ReplaceAllString(out, `${1}'***'${2}`)
	out = reSQLiteAttachKey.ReplaceAllString(out, `$1 '***'`)
	out = reConnURIUserPass.ReplaceAllString(out, `${1}***${3}`)
	out = reMongoPwdField.ReplaceAllString(out, `$1'***'`)
	out = reMongoChangePwd.ReplaceAllString(out, `$1'***'`)
	out = reURISecretParam.ReplaceAllString(out, `$1=***`)
	out = reURIQueryKeyParam.ReplaceAllString(out, `$1=***`)
	out = reRedisEmptyUserURI.ReplaceAllString(out, `${1}:***@`)
	out = reRedisAuthCmd.ReplaceAllString(out, `${1}'***'${2}`)
	out = reRedisHelloAuth.ReplaceAllString(out, `${1}'***'`)
	out = reRedisConfigPwd.ReplaceAllString(out, `${1}'***'`)
	out = reRedisAclPass.ReplaceAllString(out, `${1}>***`)
	out = reRedisMigrateAuth2.ReplaceAllString(out, `${1}'***'`)
	out = reRedisMigrateAuth.ReplaceAllString(out, `${1}'***'`)
	return out
}

// Entry describes an audited database action.
type Entry struct {
	ClientAddr string
	ConnID     string
	Env        string
	Action     string
	Risk       string
	Statement  string
	Affected   int64
	Result     string
	Error      string
	DurationMs int64
}

// Record hashes, redacts, and writes one audit record into st best-effort.
func Record(ctx context.Context, st *store.Store, e Entry) {
	if st == nil {
		return
	}
	redacted := RedactSecrets(strings.TrimSpace(e.Statement))
	sum := sha256.Sum256([]byte(redacted))
	osUser := "tablefold"
	if u, err := user.Current(); err == nil && u.Username != "" {
		osUser = u.Username
	}
	if e.Result == "" {
		e.Result = "ok"
	}
	_ = st.InsertAuditLog(context.Background(), store.AuditRecord{
		OSUser:     osUser,
		ClientAddr: ClientAddrFromContext(ctx, e.ClientAddr),
		ConnID:     e.ConnID,
		Env:        e.Env,
		Action:     e.Action,
		Risk:       e.Risk,
		Statement:  redacted,
		StmtHash:   hex.EncodeToString(sum[:8]),
		Affected:   e.Affected,
		Result:     e.Result,
		Error:      e.Error,
		DurationMs: e.DurationMs,
	})
}

// ExportRecords serializes audit records into CSV (with UTF-8 BOM) or JSONL using English locale.
func ExportRecords(records []store.AuditRecord, format string) (string, error) {
	return ExportRecordsWithLocale(records, format, i18n.LocaleEN)
}

// ExportRecordsWithLocale serializes audit records into CSV (with UTF-8 BOM) or JSONL.
func ExportRecordsWithLocale(records []store.AuditRecord, format string, loc i18n.Locale) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "csv":
		var buf bytes.Buffer
		buf.WriteString("\uFEFF")
		cw := csv.NewWriter(&buf)
		_ = cw.Write([]string{
			"id", "at", "os_user", "client_addr", "connection_id", "env",
			"action", "risk", "stmt_hash", "statement", "affected", "result", "error", "duration_ms",
		})
		for _, r := range records {
			_ = cw.Write([]string{
				strconv.FormatInt(r.ID, 10),
				r.At,
				r.OSUser,
				r.ClientAddr,
				r.ConnID,
				r.Env,
				r.Action,
				r.Risk,
				r.StmtHash,
				r.Statement,
				strconv.FormatInt(r.Affected, 10),
				r.Result,
				r.Error,
				strconv.FormatInt(r.DurationMs, 10),
			})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return "", err
		}
		return buf.String(), nil
	case "jsonl":
		var b strings.Builder
		for _, r := range records {
			line, err := json.Marshal(r)
			if err != nil {
				return "", err
			}
			b.Write(line)
			b.WriteByte('\n')
		}
		return b.String(), nil
	default:
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "audit.unsupported_format", format))
	}
}
