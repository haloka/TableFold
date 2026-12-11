package dba

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ImportMapping maps one input field in CSV/JSONL to a target column/BSON path.
type ImportMapping struct {
	SourceField string `json:"sourceField"`
	TargetCol   string `json:"targetCol"`
	TargetType  string `json:"targetType,omitempty"`
	Nullable    bool   `json:"nullable,omitempty"`
	Skip        bool   `json:"skip,omitempty"`
}

// ImportColumnStat summarizes Dry-Run validation per mapped column.
type ImportColumnStat struct {
	SourceField  string   `json:"sourceField"`
	TargetCol    string   `json:"targetCol"`
	TargetType   string   `json:"targetType"`
	PassCount    int      `json:"passCount"`
	FailCount    int      `json:"failCount"`
	SampleErrors []string `json:"sampleErrors,omitempty"`
}

// ImportRequest configures both 50-row Dry-Run PreviewImport and transactional RunImportJob.
type ImportRequest struct {
	ConnID      string          `json:"connId"`
	Schema      string          `json:"schema"`
	Table       string          `json:"table"`
	Format      string          `json:"format"`                // "csv" | "jsonl" | "ejson"
	FilePath    string          `json:"filePath,omitempty"`
	Content     string          `json:"content,omitempty"`
	Delimiter   string          `json:"delimiter,omitempty"`   // "," | "\t" | ";"
	HasHeader   *bool           `json:"hasHeader,omitempty"`   // default true for CSV
	Mappings    []ImportMapping `json:"mappings,omitempty"`
	DirtyPolicy string          `json:"dirtyPolicy,omitempty"` // "isolate" | "abort"
	BatchSize   int             `json:"batchSize,omitempty"`
}

// ImportPreviewResult reports Dry-Run inspection of up to the first 50 rows.
type ImportPreviewResult struct {
	Schema          string             `json:"schema"`
	Table           string             `json:"table"`
	Format          string             `json:"format"`
	SampledRows     int                `json:"sampledRows"`
	ValidRows       int                `json:"validRows"`
	DirtyRows       int                `json:"dirtyRows"`
	SourceFields    []string           `json:"sourceFields"`
	TargetColumns   []driver.ColumnMeta `json:"targetColumns"`
	Mappings        []ImportMapping    `json:"mappings"`
	ColumnStats     []ImportColumnStat `json:"columnStats"`
	SamplePreview   []map[string]any   `json:"samplePreview"`
	DirtyRowsExport string             `json:"dirtyRowsExport,omitempty"`
	Warnings        []string           `json:"warnings,omitempty"`
}

// ImportJobResult summarizes completed full-stream import statistics.
type ImportJobResult struct {
	Schema          string `json:"schema"`
	Table           string `json:"table"`
	TotalRows       int64  `json:"totalRows"`
	InsertedRows    int64  `json:"insertedRows"`
	DirtyRows       int64  `json:"dirtyRows"`
	DirtyRowsExport string `json:"dirtyRowsExport,omitempty"`
	DurationMs      int64  `json:"durationMs"`
}

// BackupCommandRequest configures sanitized CLI backup/restore command generation (D26 / 30-safety §6).
type BackupCommandRequest struct {
	ConnID      string   `json:"connId"`
	Schema      string   `json:"schema"`
	Tables      []string `json:"tables,omitempty"`
	OutputPath  string   `json:"outputPath,omitempty"`
	Format      string   `json:"format,omitempty"` // pg: "custom" | "plain", mysql: "sql"
	WithOplog   bool     `json:"withOplog,omitempty"`
	Gzip        bool     `json:"gzip,omitempty"`
	Parallel    int      `json:"parallel,omitempty"`
	SingleTx    bool     `json:"singleTx,omitempty"`
	MasterData  bool     `json:"masterData,omitempty"`
}

// BackupCommandResult returns external tool backup & restore commands guaranteed free of plaintext secrets.
type BackupCommandResult struct {
	Engine             driver.Dialect `json:"engine"`
	BackupCommand      string         `json:"backupCommand"`
	RestoreCommand     string         `json:"restoreCommand"`
	Notes              []string       `json:"notes,omitempty"`
	ZeroSecretVerified bool           `json:"zeroSecretVerified"`
}

// PreviewImport parses up to 50 rows and performs per-column type & nullability Dry-Run checks.
func PreviewImport(ctx context.Context, drv driver.DBDriver, req ImportRequest, allowedSQLiteRoot string) (*ImportPreviewResult, error) {
	loc := i18n.FromContext(ctx)
	sch := normalizeDesignerSchema(drv.Dialect(), req.Schema, drv.Profile().Database)
	if drv.Dialect() == driver.DialectSQLite && sch == "" {
		sch = "main"
	}
	tbl := strings.TrimSpace(req.Table)
	if tbl == "" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.transfer_target_required"))
	}

	rawText, err := loadImportSource(loc, req, allowedSQLiteRoot, 512*1024)
	if err != nil {
		return nil, err
	}
	format := detectImportFormat(req.Format, req.FilePath, rawText)
	fields, rows, err := parseImportRows(loc, format, rawText, req, 50)
	if err != nil {
		return nil, err
	}

	var targetCols []driver.ColumnMeta
	if det, derr := drv.DescribeTable(ctx, sch, tbl); derr == nil && det != nil {
		targetCols = det.Columns
	}
	mappings := resolveImportMappings(fields, req.Mappings, targetCols, drv.Dialect())

	targetColMap := map[string]driver.ColumnMeta{}
	for _, c := range targetCols {
		targetColMap[strings.ToLower(c.Name)] = c
	}

	statsBySrc := map[string]*ImportColumnStat{}
	for _, m := range mappings {
		if m.Skip || strings.TrimSpace(m.TargetCol) == "" {
			continue
		}
		statsBySrc[m.SourceField] = &ImportColumnStat{
			SourceField: m.SourceField,
			TargetCol:   m.TargetCol,
			TargetType:  m.TargetType,
		}
	}

	if fields == nil {
		fields = []string{}
	}
	if targetCols == nil {
		targetCols = []driver.ColumnMeta{}
	}
	if mappings == nil {
		mappings = []ImportMapping{}
	}
	res := &ImportPreviewResult{
		Schema:        sch,
		Table:         tbl,
		Format:        format,
		SampledRows:   len(rows),
		SourceFields:  fields,
		TargetColumns: targetCols,
		Mappings:      mappings,
		ColumnStats:   []ImportColumnStat{},
		SamplePreview: []map[string]any{},
	}

	var dirtyCSV bytes.Buffer
	dirtyCSV.WriteString("\uFEFF")
	cw := csv.NewWriter(&dirtyCSV)
	_ = cw.Write(append(append([]string(nil), fields...), "_tf_error"))

	for idx, row := range rows {
		rowErrs := validateMappedRow(loc, row, mappings, targetColMap, statsBySrc, drv.Dialect())
		if len(rowErrs) > 0 {
			res.DirtyRows++
			_ = cw.Write(append(rowToStrings(fields, row), strings.Join(rowErrs, "; ")))
		} else {
			res.ValidRows++
		}
		if idx < 10 {
			previewRow := map[string]any{"_row": idx + 1, "_valid": len(rowErrs) == 0}
			if len(rowErrs) > 0 {
				previewRow["_error"] = strings.Join(rowErrs, "; ")
			}
			for _, f := range fields {
				previewRow[f] = row[f]
			}
			res.SamplePreview = append(res.SamplePreview, previewRow)
		}
	}
	cw.Flush()
	if res.DirtyRows > 0 {
		res.DirtyRowsExport = dirtyCSV.String()
	}

	for _, m := range mappings {
		if st, ok := statsBySrc[m.SourceField]; ok {
			res.ColumnStats = append(res.ColumnStats, *st)
		}
	}
	if len(rows) == 0 {
		res.Warnings = append(res.Warnings, i18n.T(ctx, "dba.transfer_no_rows_warn"))
	}
	return res, nil
}

// RunImportJob streams and inserts all valid rows into target DB, enforcing abort or dirty-row isolation.
func RunImportJob(
	ctx context.Context,
	st *store.Store,
	drv driver.DBDriver,
	req ImportRequest,
	allowedSQLiteRoot string,
	clientAddr string,
	rep *jobs.Reporter,
) (*ImportJobResult, error) {
	start := time.Now()
	loc := i18n.FromContext(ctx)
	profile := drv.Profile()
	sch := normalizeDesignerSchema(drv.Dialect(), req.Schema, profile.Database)
	if drv.Dialect() == driver.DialectSQLite && sch == "" {
		sch = "main"
	}
	tbl := strings.TrimSpace(req.Table)
	policy := strings.ToLower(strings.TrimSpace(req.DirtyPolicy))
	if policy != "abort" {
		policy = "isolate"
	}
	auditStmt := fmt.Sprintf("IMPORT %s INTO %s.%s (policy=%s)", strings.ToUpper(req.Format), sch, tbl, policy)

	if profile.ReadOnly {
		audit.Record(ctx, st, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "import",
			Risk:       string(RiskHigh),
			Statement:  auditStmt,
			Result:     "rejected",
			Error:      i18n.T(ctx, "dba.transfer_ro_audit"),
		})
		return nil, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "dba.transfer_ro_err"))
	}
	if tbl == "" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.transfer_target_empty"))
	}

	rawText, err := loadImportSource(loc, req, allowedSQLiteRoot, 0)
	if err != nil {
		return nil, err
	}
	format := detectImportFormat(req.Format, req.FilePath, rawText)
	fields, rows, err := parseImportRows(loc, format, rawText, req, 0)
	if err != nil {
		return nil, err
	}

	var targetCols []driver.ColumnMeta
	if det, derr := drv.DescribeTable(ctx, sch, tbl); derr == nil && det != nil {
		targetCols = det.Columns
	}
	mappings := resolveImportMappings(fields, req.Mappings, targetCols, drv.Dialect())
	targetColMap := map[string]driver.ColumnMeta{}
	for _, c := range targetCols {
		targetColMap[strings.ToLower(c.Name)] = c
	}

	var activeMaps []ImportMapping
	for _, m := range mappings {
		if !m.Skip && strings.TrimSpace(m.TargetCol) != "" {
			activeMaps = append(activeMaps, m)
		}
	}
	if len(activeMaps) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.transfer_no_mappings"))
	}

	var (
		dirtyBuf   bytes.Buffer
		dirtyCount int64
		inserted   int64
	)
	dirtyBuf.WriteString("\uFEFF")
	cw := csv.NewWriter(&dirtyBuf)
	_ = cw.Write(append(append([]string(nil), fields...), "_tf_error"))

	validCandidates := make([]importCandidate, 0, len(rows))
	statsBySrc := map[string]*ImportColumnStat{}
	recordDirty := func(rawRow map[string]any, reason string) {
		dirtyCount++
		if dirtyCount <= 1000 {
			_ = cw.Write(append(rowToStrings(fields, rawRow), reason))
		}
	}
	for i, row := range rows {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		rowErrs := validateMappedRow(loc, row, activeMaps, targetColMap, statsBySrc, drv.Dialect())
		if len(rowErrs) > 0 {
			if policy == "abort" {
				err = fmt.Errorf("%s", i18n.T(ctx, "dba.transfer_abort_row_fail", i+1, strings.Join(rowErrs, "; ")))
				audit.Record(ctx, st, audit.Entry{
					ClientAddr: clientAddr,
					ConnID:     profile.ID,
					Env:        string(profile.Env),
					Action:     "import",
					Risk:       string(RiskHigh),
					Statement:  auditStmt,
					Result:     "error",
					Error:      err.Error(),
					DurationMs: time.Since(start).Milliseconds(),
				})
				return nil, err
			}
			recordDirty(row, strings.Join(rowErrs, "; "))
			continue
		}
		doc := make(map[string]any, len(activeMaps))
		for _, m := range activeMaps {
			doc[m.TargetCol] = coerceImportValue(row[m.SourceField], m.TargetType, drv.Dialect())
		}
		validCandidates = append(validCandidates, importCandidate{raw: row, converted: doc})
	}

	batchSize := req.BatchSize
	if batchSize <= 0 || batchSize > 2000 {
		batchSize = 500
	}

	var execErr error
	if drv.Dialect() == driver.DialectMongoDB {
		var execDirty int64
		inserted, execDirty, execErr = runMongoImport(ctx, drv, sch, tbl, validCandidates, batchSize, policy, rep)
		dirtyCount += execDirty
	} else {
		inserted, execErr = runSQLImport(ctx, drv, sch, tbl, activeMaps, validCandidates, batchSize, policy, rep, func(raw map[string]any, ierr error) {
			recordDirty(raw, i18n.T(ctx, "dba.transfer_db_write_prefix", ierr.Error()))
		})
	}
	cw.Flush()

	resState := "ok"
	errMsg := ""
	if execErr != nil {
		if ctx.Err() != nil {
			resState = "cancelled"
		} else {
			resState = "error"
		}
		errMsg = execErr.Error()
	}
	audit.Record(ctx, st, audit.Entry{
		ClientAddr: clientAddr,
		ConnID:     profile.ID,
		Env:        string(profile.Env),
		Action:     "import",
		Risk:       string(RiskHigh),
		Statement:  auditStmt,
		Affected:   inserted,
		Result:     resState,
		Error:      errMsg,
		DurationMs: time.Since(start).Milliseconds(),
	})
	if execErr != nil {
		return nil, execErr
	}

	out := &ImportJobResult{
		Schema:       sch,
		Table:        tbl,
		TotalRows:    int64(len(rows)),
		InsertedRows: inserted,
		DirtyRows:    dirtyCount,
		DurationMs:   time.Since(start).Milliseconds(),
	}
	if dirtyCount > 0 {
		out.DirtyRowsExport = dirtyBuf.String()
	}
	return out, nil
}

// BuildBackupCommand generates sanitized CLI commands for external backup/restore without ever including passwords.
func BuildBackupCommand(profile driver.ConnectionProfile, req BackupCommandRequest) (*BackupCommandResult, error) {
	return BuildBackupCommandWithLocale(profile, req, i18n.LocaleEN)
}

// BuildBackupCommandWithLocale generates sanitized CLI commands localized in loc without ever including passwords.
func BuildBackupCommandWithLocale(profile driver.ConnectionProfile, req BackupCommandRequest, loc i18n.Locale) (*BackupCommandResult, error) {
	sch := strings.TrimSpace(req.Schema)
	if sch == "" {
		sch = profile.Database
	}
	outPath := strings.TrimSpace(req.OutputPath)
	stamp := time.Now().Format("20060102")
	user := strings.TrimSpace(profile.User)
	if user == "" {
		user = "dba_user"
	}
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}

	res := &BackupCommandResult{
		Engine:             profile.Dialect,
		ZeroSecretVerified: true,
	}

	switch {
	case profile.Dialect.IsMySQLFamily():
		if sch == "" {
			sch = "app_db"
		}
		if outPath == "" {
			outPath = fmt.Sprintf("%s_%s.sql", sch, stamp)
		}
		port := profile.Port
		if port <= 0 {
			port = 3306
		}
		var flags []string
		if req.SingleTx {
			flags = append(flags, "--single-transaction")
		}
		if req.MasterData {
			flags = append(flags, "--master-data=2")
		}
		flags = append(flags, "--set-gtid-purged=ON", "--routines", "--triggers", "--events")
		tbls := ""
		if len(req.Tables) > 0 {
			tbls = " " + strings.Join(req.Tables, " ")
		}
		res.BackupCommand = fmt.Sprintf("mysqldump -h %s -P %d -u %s -p %s %s%s > %s",
			host, port, user, strings.Join(flags, " "), sch, tbls, outPath)
		res.RestoreCommand = fmt.Sprintf("mysql -h %s -P %d -u %s -p %s < %s",
			host, port, user, sch, outPath)
		res.Notes = []string{
			i18n.TLocale(loc, "dba.transfer_mysql_note_pw"),
			i18n.TLocale(loc, "dba.transfer_mysql_note_stx"),
		}

	case profile.Dialect == driver.DialectPostgres:
		dbName, nspName, _ := driver.ResolvePostgresScope(req.Schema, profile)
		port := profile.Port
		if port <= 0 {
			port = 5432
		}
		par := req.Parallel
		if par <= 0 {
			par = 4
		}
		fmtFlag := "-Fc"
		ext := "dump"
		if strings.EqualFold(req.Format, "plain") {
			fmtFlag = "-Fp"
			ext = "sql"
			par = 1
		}
		if outPath == "" {
			outPath = fmt.Sprintf("%s_%s.%s", dbName, stamp, ext)
		}
		var tblFlags []string
		for _, t := range req.Tables {
			t = strings.TrimSpace(t)
			if t != "" {
				if nspName != "" && !strings.Contains(t, ".") {
					t = nspName + "." + t
				}
				tblFlags = append(tblFlags, fmt.Sprintf("-t %q", t))
			}
		}
		if len(tblFlags) == 0 && strings.Contains(req.Schema, "/") && nspName != "" {
			tblFlags = append(tblFlags, fmt.Sprintf("-n %q", nspName))
		}
		parArg := ""
		if fmtFlag == "-Fc" {
			parArg = fmt.Sprintf(" -j %d", par)
		}
		tblArg := ""
		if len(tblFlags) > 0 {
			tblArg = " " + strings.Join(tblFlags, " ")
		}
		res.BackupCommand = fmt.Sprintf(`PGPASSWORD="$TABLEFOLD_PG_PASSWORD" pg_dump -h %s -p %d -U %s -d %s %s%s%s -f %s`,
			host, port, user, dbName, fmtFlag, parArg, tblArg, outPath)
		if fmtFlag == "-Fc" {
			res.RestoreCommand = fmt.Sprintf(`PGPASSWORD="$TABLEFOLD_PG_PASSWORD" pg_restore -h %s -p %d -U %s -d %s -j %d --no-owner --clean --if-exists %s`,
				host, port, user, dbName, par, outPath)
		} else {
			res.RestoreCommand = fmt.Sprintf(`PGPASSWORD="$TABLEFOLD_PG_PASSWORD" psql -h %s -p %d -U %s -d %s -v ON_ERROR_STOP=1 -f %s`,
				host, port, user, dbName, outPath)
		}
		res.Notes = []string{
			i18n.TLocale(loc, "dba.transfer_pg_note_pw"),
			i18n.TLocale(loc, "dba.transfer_pg_note_fc"),
		}

	case profile.Dialect == driver.DialectSQLite:
		src := profile.Host
		if profile.SQLite != nil && profile.SQLite.FilePath != "" {
			src = profile.SQLite.FilePath
		}
		if src == "" {
			src = "database.db"
		}
		if outPath == "" {
			outPath = fmt.Sprintf("%s.%s.bak", src, stamp)
		}
		res.BackupCommand = fmt.Sprintf(`sqlite3 %q "VACUUM INTO '%s';"`, src, strings.ReplaceAll(outPath, "'", "''"))
		res.RestoreCommand = fmt.Sprintf(`cp %q %q`, outPath, src)
		res.Notes = []string{
			i18n.TLocale(loc, "dba.transfer_sqlite_note"),
		}

	case profile.Dialect == driver.DialectMongoDB:
		if sch == "" {
			sch = "app"
		}
		if outPath == "" {
			outPath = fmt.Sprintf("./dump_%s_%s", sch, stamp)
		}
		sanitizedURI := sanitizeMongoURIForCLI(profile)
		oplogArg := ""
		if req.WithOplog {
			oplogArg = " --oplog"
		}
		gzipArg := ""
		if req.Gzip {
			gzipArg = " --gzip"
		}
		collArg := ""
		if len(req.Tables) == 1 && strings.TrimSpace(req.Tables[0]) != "" {
			collArg = fmt.Sprintf(" --collection=%s", strings.TrimSpace(req.Tables[0]))
		}
		res.BackupCommand = fmt.Sprintf(`mongodump --uri=%q%s%s%s --out=%q`,
			sanitizedURI, collArg, oplogArg, gzipArg, outPath)
		res.RestoreCommand = fmt.Sprintf(`mongorestore --uri=%q%s %s`,
			sanitizedURI, gzipArg, outPath)
		res.Notes = []string{
			i18n.TLocale(loc, "dba.transfer_mongo_note_uri"),
			i18n.TLocale(loc, "dba.transfer_mongo_note_oplog"),
		}

	case profile.Dialect == driver.DialectRedis:
		host := strings.TrimSpace(profile.Host)
		if host == "" {
			host = "127.0.0.1"
		}
		if h, _, ok := strings.Cut(host, ","); ok {
			host = h
		}
		port := profile.Port
		if port <= 0 {
			port = 6379
		}
		if outPath == "" {
			outPath = fmt.Sprintf("./dump_%s.rdb", stamp)
		}
		tlsFlag := ""
		if strings.EqualFold(profile.SSLMode, "require") || strings.EqualFold(profile.SSLMode, "skip-verify") {
			tlsFlag = " --tls"
		}
		res.BackupCommand = fmt.Sprintf(`REDISCLI_AUTH="<password>" redis-cli -h %s -p %d%s --rdb %q`, host, port, tlsFlag, outPath)
		res.RestoreCommand = fmt.Sprintf(`REDISCLI_AUTH="<password>" redis-cli -h %s -p %d%s --pipe < dump_commands.redis`, host, port, tlsFlag)
		res.Notes = []string{
			i18n.TLocale(loc, "dba.transfer_redis_note_rdb"),
			i18n.TLocale(loc, "dba.transfer_redis_note_bgsave"),
		}

	default:
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.transfer_unsupported_engine", profile.Dialect))
	}

	return res, nil
}

func sanitizeMongoURIForCLI(p driver.ConnectionProfile) string {
	raw := ""
	if p.Mongo != nil && strings.TrimSpace(p.Mongo.URI) != "" {
		raw = strings.TrimSpace(p.Mongo.URI)
		if u, err := url.Parse(raw); err == nil {
			if u.User != nil {
				uname := u.User.Username()
				u.User = url.User(uname)
			}
			return u.String()
		}
	}
	host := p.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := p.Port
	if port <= 0 {
		port = 27017
	}
	db := p.Database
	if db == "" {
		db = "admin"
	}
	if p.User != "" {
		return fmt.Sprintf("mongodb://%s@%s:%d/%s", url.PathEscape(p.User), host, port, db)
	}
	return fmt.Sprintf("mongodb://%s:%d/%s", host, port, db)
}

func loadImportSource(loc i18n.Locale, req ImportRequest, allowedSQLiteRoot string, maxBytes int64) (string, error) {
	if req.Content != "" {
		return req.Content, nil
	}
	path := strings.TrimSpace(req.FilePath)
	if path == "" {
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "dba.transfer_source_required"))
	}
	if allowedSQLiteRoot != "" {
		validated, err := driver.ValidateSQLitePathWithLocale(path, allowedSQLiteRoot, loc)
		if err != nil {
			return "", fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.transfer_path_restricted"), err)
		}
		path = validated
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.transfer_open_file_fail"), err)
	}
	defer f.Close()
	if maxBytes > 0 {
		b, rerr := io.ReadAll(io.LimitReader(f, maxBytes))
		if rerr != nil {
			return "", rerr
		}
		return string(b), nil
	}
	b, rerr := io.ReadAll(f)
	if rerr != nil {
		return "", rerr
	}
	return string(b), nil
}

func detectImportFormat(fmtHint, filePath, content string) string {
	switch strings.ToLower(strings.TrimSpace(fmtHint)) {
	case "csv", "jsonl", "ejson":
		return strings.ToLower(strings.TrimSpace(fmtHint))
	}
	lowerPath := strings.ToLower(filePath)
	if strings.HasSuffix(lowerPath, ".ejson") {
		return "ejson"
	}
	if strings.HasSuffix(lowerPath, ".jsonl") || strings.HasSuffix(lowerPath, ".ndjson") {
		return "jsonl"
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(content, "\uFEFF"))
	if strings.HasPrefix(trimmed, "{") {
		return "jsonl"
	}
	return "csv"
}

func parseImportRows(loc i18n.Locale, format, rawText string, req ImportRequest, maxRows int) ([]string, []map[string]any, error) {
	clean := strings.TrimPrefix(rawText, "\uFEFF")
	if format == "jsonl" || format == "ejson" {
		sc := bufio.NewScanner(strings.NewReader(clean))
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		var rows []map[string]any
		fieldSeen := map[string]bool{}
		var fields []string
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var obj map[string]any
			dec := json.NewDecoder(strings.NewReader(line))
			dec.UseNumber()
			if err := dec.Decode(&obj); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.transfer_json_line_fail", len(rows)+1), err)
			}
			for k := range obj {
				if !fieldSeen[k] {
					fieldSeen[k] = true
					fields = append(fields, k)
				}
			}
			rows = append(rows, obj)
			if maxRows > 0 && len(rows) >= maxRows {
				break
			}
		}
		if err := sc.Err(); err != nil {
			return nil, nil, err
		}
		return fields, rows, nil
	}

	// CSV
	cr := csv.NewReader(strings.NewReader(clean))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	switch req.Delimiter {
	case "\t", "tab":
		cr.Comma = '\t'
	case ";":
		cr.Comma = ';'
	default:
		cr.Comma = ','
	}

	hasHeader := true
	if req.HasHeader != nil {
		hasHeader = *req.HasHeader
	}
	var fields []string
	if hasHeader {
		hdr, err := cr.Read()
		if err == io.EOF {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.transfer_csv_header_fail"), err)
		}
		for i, h := range hdr {
			name := strings.TrimSpace(h)
			if name == "" {
				name = fmt.Sprintf("col_%d", i+1)
			}
			fields = append(fields, name)
		}
	}

	var rows []map[string]any
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.transfer_csv_row_fail", len(rows)+1), err)
		}
		if len(fields) == 0 {
			for i := range rec {
				fields = append(fields, fmt.Sprintf("col_%d", i+1))
			}
		}
		row := make(map[string]any, len(fields))
		for i, f := range fields {
			if i < len(rec) {
				row[f] = rec[i]
			} else {
				row[f] = ""
			}
		}
		rows = append(rows, row)
		if maxRows > 0 && len(rows) >= maxRows {
			break
		}
	}
	return fields, rows, nil
}

func resolveImportMappings(fields []string, explicit []ImportMapping, targetCols []driver.ColumnMeta, dialect driver.Dialect) []ImportMapping {
	if len(explicit) > 0 {
		return explicit
	}
	colByLower := make(map[string]driver.ColumnMeta, len(targetCols))
	for _, c := range targetCols {
		colByLower[strings.ToLower(c.Name)] = c
	}
	out := make([]ImportMapping, 0, len(fields))
	for _, f := range fields {
		m := ImportMapping{SourceField: f, Nullable: true}
		if col, ok := colByLower[strings.ToLower(f)]; ok {
			m.TargetCol = col.Name
			m.TargetType = col.Type
			m.Nullable = col.Nullable
		} else {
			m.TargetCol = f
			if dialect == driver.DialectMongoDB {
				m.TargetType = "auto"
			} else if len(targetCols) > 0 {
				m.Skip = true
			} else {
				m.TargetType = "TEXT"
			}
		}
		out = append(out, m)
	}
	return out
}

var (
	reDecimalLiteral = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$`)
	reISODateLike    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?$`)
)

func validateMappedRow(
	loc i18n.Locale,
	row map[string]any,
	mappings []ImportMapping,
	targetColMap map[string]driver.ColumnMeta,
	statsBySrc map[string]*ImportColumnStat,
	dialect driver.Dialect,
) []string {
	var errs []string
	for _, m := range mappings {
		if m.Skip || strings.TrimSpace(m.TargetCol) == "" {
			continue
		}
		rawVal, exists := row[m.SourceField]
		isNull := !exists || rawVal == nil
		if s, ok := rawVal.(string); ok {
			trimmed := strings.TrimSpace(s)
			if trimmed == "" || strings.EqualFold(trimmed, "NULL") || trimmed == `\N` {
				isNull = true
			}
		}

		nullable := m.Nullable
		if col, ok := targetColMap[strings.ToLower(m.TargetCol)]; ok {
			nullable = col.Nullable || col.AutoIncrement || col.HasDefault || col.DefaultVal != ""
		}

		var cellErr string
		if isNull {
			if !nullable {
				cellErr = i18n.TLocale(loc, "dba.transfer_not_null_empty", m.TargetCol)
			}
		} else {
			cellErr = validateCellByType(loc, m.TargetCol, rawVal, m.TargetType, dialect)
		}

		st := statsBySrc[m.SourceField]
		if cellErr != "" {
			errs = append(errs, cellErr)
			if st != nil {
				st.FailCount++
				if len(st.SampleErrors) < 5 {
					st.SampleErrors = append(st.SampleErrors, fmt.Sprintf("%v (%s)", rawVal, cellErr))
				}
			}
		} else if st != nil {
			st.PassCount++
		}
	}
	return errs
}

func validateCellByType(loc i18n.Locale, col string, val any, targetType string, dialect driver.Dialect) string {
	if _, ok := val.(map[string]any); ok {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(val))
	t := strings.ToLower(strings.TrimSpace(targetType))
	if t == "" || t == "auto" {
		return ""
	}

	switch {
	case strings.Contains(t, "int") && !strings.Contains(t, "point") && !strings.Contains(t, "interval"):
		if _, err := strconv.ParseInt(s, 10, 64); err != nil {
			if _, uerr := strconv.ParseUint(s, 10, 64); uerr != nil {
				return i18n.TLocale(loc, "dba.transfer_expect_int", col, targetType, s)
			}
		}
	case strings.Contains(t, "decimal") || strings.Contains(t, "numeric") || strings.Contains(t, "float") || strings.Contains(t, "double") || strings.Contains(t, "real"):
		if !reDecimalLiteral.MatchString(s) {
			return i18n.TLocale(loc, "dba.transfer_expect_num", col, targetType, s)
		}
	case t == "boolean" || t == "bool":
		ls := strings.ToLower(s)
		if ls != "true" && ls != "false" && ls != "1" && ls != "0" && ls != "t" && ls != "f" {
			return i18n.TLocale(loc, "dba.transfer_expect_bool", col, s)
		}
	case strings.Contains(t, "date") || strings.Contains(t, "time"):
		if !reISODateLike.MatchString(s) {
			if _, perr := time.Parse(time.RFC3339, s); perr != nil {
				return i18n.TLocale(loc, "dba.transfer_expect_datetime", col, s)
			}
		}
	case strings.Contains(t, "json"):
		if !json.Valid([]byte(s)) {
			return i18n.TLocale(loc, "dba.transfer_expect_json", col, s)
		}
	case dialect == driver.DialectMongoDB && t == "objectid":
		if _, err := bson.ObjectIDFromHex(s); err != nil {
			return i18n.TLocale(loc, "dba.transfer_expect_objectid", col, s)
		}
	}
	return ""
}

func coerceImportValue(val any, targetType string, dialect driver.Dialect) any {
	if val == nil {
		return nil
	}
	if num, ok := val.(json.Number); ok {
		s := num.String()
		if !strings.ContainsAny(s, ".eE") {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return n
			}
		}
		if f, err := num.Float64(); err == nil {
			return f
		}
		return s
	}
	if m, ok := val.(map[string]any); ok {
		if dialect == driver.DialectMongoDB {
			raw, err := json.Marshal(m)
			if err == nil {
				var doc bson.M
				if bson.UnmarshalExtJSON(raw, true, &doc) == nil {
					return doc
				}
			}
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	s, isStr := val.(string)
	if !isStr {
		return val
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.EqualFold(trimmed, "NULL") || trimmed == `\N` {
		return nil
	}
	t := strings.ToLower(strings.TrimSpace(targetType))
	switch {
	case strings.Contains(t, "int") && !strings.Contains(t, "point"):
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return n
		}
	case strings.Contains(t, "float") || strings.Contains(t, "double") || strings.Contains(t, "real"):
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return f
		}
	case t == "boolean" || t == "bool":
		ls := strings.ToLower(trimmed)
		if ls == "true" || ls == "1" || ls == "t" {
			return true
		}
		if ls == "false" || ls == "0" || ls == "f" {
			return false
		}
	}
	return s
}

func rowToStrings(fields []string, row map[string]any) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		v := row[f]
		if v == nil {
			out[i] = ""
			continue
		}
		out[i] = fmt.Sprint(v)
	}
	return out
}

type importCandidate struct {
	raw       map[string]any
	converted map[string]any
}

func runSQLImport(
	ctx context.Context,
	drv driver.DBDriver,
	schema, table string,
	activeMaps []ImportMapping,
	rows []importCandidate,
	batchSize int,
	policy string,
	rep *jobs.Reporter,
	onExecDirty func(raw map[string]any, err error),
) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	dialect := drv.Dialect()
	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	tblIdent := qualifyForDiff(dialect, schema, table)
	colIdents := make([]string, len(activeMaps))
	for i, m := range activeMaps {
		colIdents[i] = quoteIdentFor(dialect, m.TargetCol)
	}
	placeholders := make([]string, len(activeMaps))
	for i := range activeMaps {
		if dialect == driver.DialectPostgres {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		} else {
			placeholders[i] = "?"
		}
	}
	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", tblIdent, strings.Join(colIdents, ", "), strings.Join(placeholders, ", "))
	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.transfer_prepare_insert_fail"), err)
	}
	defer stmt.Close()

	var inserted int64
	total := int64(len(rows))
	args := make([]any, len(activeMaps))
	useSavepoint := dialect == driver.DialectPostgres && policy == "isolate"
	for i, cand := range rows {
		if ctx.Err() != nil {
			return inserted, ctx.Err()
		}
		for c, m := range activeMaps {
			args[c] = cand.converted[m.TargetCol]
		}
		if useSavepoint {
			if _, serr := tx.ExecContext(ctx, "SAVEPOINT tf_imp_sp"); serr != nil {
				return 0, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.transfer_savepoint_fail"), serr)
			}
		}
		if _, eerr := stmt.ExecContext(ctx, args...); eerr != nil {
			if policy == "abort" {
				return 0, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.transfer_insert_row_abort", i+1), eerr)
			}
			if useSavepoint {
				if _, rerr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT tf_imp_sp"); rerr != nil {
					return 0, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.transfer_rollback_sp_fail"), rerr)
				}
				_, _ = tx.ExecContext(ctx, "RELEASE SAVEPOINT tf_imp_sp")
			}
			if onExecDirty != nil {
				onExecDirty(cand.raw, eerr)
			}
			continue
		}
		if useSavepoint {
			_, _ = tx.ExecContext(ctx, "RELEASE SAVEPOINT tf_imp_sp")
		}
		inserted++
		if rep != nil && (i%batchSize == 0 || i == len(rows)-1) {
			rep.SetProgress(float64(i+1)/float64(max(1, int(total))), int64(i+1), total)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return inserted, nil
}

func runMongoImport(
	ctx context.Context,
	drv driver.DBDriver,
	dbName, collName string,
	rows []importCandidate,
	batchSize int,
	policy string,
	rep *jobs.Reporter,
) (int64, int64, error) {
	if len(rows) == 0 {
		return 0, 0, nil
	}
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return 0, 0, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	coll := md.Client().Database(dbName).Collection(collName)
	var inserted, execDirty int64
	total := len(rows)
	ordered := policy == "abort"
	for start := 0; start < total; start += batchSize {
		if ctx.Err() != nil {
			return inserted, execDirty, ctx.Err()
		}
		end := start + batchSize
		if end > total {
			end = total
		}
		batch := make([]any, 0, end-start)
		for _, r := range rows[start:end] {
			batch = append(batch, r.converted)
		}
		res, err := coll.InsertMany(ctx, batch, options.InsertMany().SetOrdered(ordered))
		var batchIns int64
		if res != nil {
			batchIns = int64(len(res.InsertedIDs))
			inserted += batchIns
		}
		if err != nil {
			if policy == "abort" {
				return inserted, execDirty, err
			}
			if rem := int64(len(batch)) - batchIns; rem > 0 {
				execDirty += rem
			}
		}
		if rep != nil {
			rep.SetProgress(float64(end)/float64(max(1, total)), int64(end), int64(total))
		}
	}
	return inserted, execDirty, nil
}
