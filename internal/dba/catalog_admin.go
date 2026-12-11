package dba

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var safeIdentTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CatalogProperty represents a single metadata attribute displayed in the DB/Schema detail modal.
type CatalogProperty struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	Mono  bool   `json:"mono,omitempty"`
}

// CatalogChildSummary summarizes a child schema, installed extension, or collation group.
type CatalogChildSummary struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"` // "schema" | "extension" | "collation"
	Owner      string `json:"owner,omitempty"`
	TableCount int64  `json:"tableCount,omitempty"`
	SizeBytes  *int64 `json:"sizeBytes,omitempty"`
	Extra      string `json:"extra,omitempty"`
}

// CatalogContainerDetail describes database or schema metadata, object counts, sizes, and native CREATE DDL.
type CatalogContainerDetail struct {
	Engine         driver.Dialect        `json:"engine"`
	Kind           string                `json:"kind"` // "database" | "schema"
	Catalog        string                `json:"catalog"`
	Namespace      string                `json:"namespace,omitempty"`
	DisplayName    string                `json:"displayName"`
	Owner          string                `json:"owner,omitempty"`
	Encoding       string                `json:"encoding,omitempty"`
	Collation      string                `json:"collation,omitempty"`
	Ctype          string                `json:"ctype,omitempty"`
	Tablespace     string                `json:"tablespace,omitempty"`
	SizeBytes      *int64                `json:"sizeBytes,omitempty"`
	DataBytes      *int64                `json:"dataBytes,omitempty"`
	IndexBytes     *int64                `json:"indexBytes,omitempty"`
	FreeBytes      *int64                `json:"freeBytes,omitempty"`
	TableCount     int64                 `json:"tableCount"`
	ViewCount      int64                 `json:"viewCount"`
	MatViewCount   int64                 `json:"matViewCount,omitempty"`
	RoutineCount   int64                 `json:"routineCount,omitempty"`
	SequenceCount  int64                 `json:"sequenceCount,omitempty"`
	TriggerCount   int64                 `json:"triggerCount,omitempty"`
	IndexCount     int64                 `json:"indexCount,omitempty"`
	ObjectCount    *int64                `json:"objectCount,omitempty"`
	SchemaCount    int64                 `json:"schemaCount,omitempty"`
	ActiveBackends *int64                `json:"activeBackends,omitempty"`
	ConnLimit      *int64                `json:"connLimit,omitempty"`
	Properties     []CatalogProperty     `json:"properties"`
	Children       []CatalogChildSummary `json:"children,omitempty"`
	Extensions     []CatalogChildSummary `json:"extensions,omitempty"`
	CreateSQL      string                `json:"createSql"`
	Warnings       []string              `json:"warnings,omitempty"`
	InspectedAt    string                `json:"inspectedAt"`
	DurationMs     int64                 `json:"durationMs"`
}

// CreateCatalogContainerRequest creates a new database, schema, or MongoDB collection via ChangePlan.
type CreateCatalogContainerRequest struct {
	ConnID       string `json:"connId"`
	Kind         string `json:"kind"`        // "database" | "schema" | "collection"
	Catalog      string `json:"catalog"`     // Target PG database for schema creation, or target Mongo DB
	Name         string `json:"name"`        // New database, schema, or collection name
	IfNotExists  bool   `json:"ifNotExists"` // MySQL CREATE DATABASE / PG CREATE SCHEMA
	Charset      string `json:"charset,omitempty"`
	Collation    string `json:"collation,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Encoding     string `json:"encoding,omitempty"`
	LcCollate    string `json:"lcCollate,omitempty"`
	LcCtype      string `json:"lcCtype,omitempty"`
	Template     string `json:"template,omitempty"`
	Tablespace   string `json:"tablespace,omitempty"`
	ConnLimit    *int   `json:"connLimit,omitempty"`
	Comment      string `json:"comment,omitempty"`
	Capped       bool   `json:"capped,omitempty"`
	MaxBytes     int64  `json:"maxBytes,omitempty"`
	MaxDocuments int64  `json:"maxDocuments,omitempty"`
}

// InspectCatalogContainer collects live database or schema properties, object counts, sizes, and native DDL.
func InspectCatalogContainer(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*CatalogContainerDetail, error) {
	start := time.Now()
	var (
		out *CatalogContainerDetail
		err error
	)
	switch drv.Dialect() {
	case driver.DialectPostgres:
		out, err = inspectPostgresContainer(ctx, drv, path)
	case driver.DialectMySQL, driver.DialectMariaDB:
		out, err = inspectMySQLContainer(ctx, drv, path)
	case driver.DialectSQLite:
		out, err = inspectSQLiteContainer(ctx, drv, path)
	case driver.DialectMongoDB:
		out, err = inspectMongoContainer(ctx, drv, path)
	case driver.DialectRedis:
		out, err = inspectRedisContainer(ctx, drv, path)
	default:
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_unsupported_inspect", drv.Dialect()))
	}
	if err != nil {
		return nil, err
	}
	out.InspectedAt = time.Now().UTC().Format(time.RFC3339)
	out.DurationMs = time.Since(start).Milliseconds()
	return out, nil
}

func inspectPostgresContainer(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*CatalogContainerDetail, error) {
	db := drv.RawDB()
	targetDB := strings.TrimSpace(path.Catalog)
	if targetDB == "" {
		targetDB = driver.DefaultPostgresDatabase(drv.Profile())
	}
	isSchema := path.Kind == driver.NodeSchema || (strings.TrimSpace(path.Namespace) != "" && path.Kind != driver.NodeDatabase)

	if isSchema {
		nsp := strings.TrimSpace(path.Namespace)
		if nsp == "" {
			nsp = strings.TrimSpace(path.Name)
		}
		nsp = driver.PostgresNamespace(nsp)

		var (
			oid         int64
			owner       string
			acl         sql.NullString
			description sql.NullString
		)
		err := db.QueryRowContext(ctx, `
			SELECT
				n.oid,
				pg_catalog.pg_get_userbyid(n.nspowner),
				array_to_string(n.nspacl, ', '),
				pg_catalog.obj_description(n.oid, 'pg_namespace')
			FROM pg_catalog.pg_namespace n
			WHERE n.nspname = $1
		`, nsp).Scan(&oid, &owner, &acl, &description)
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_pg_schema_not_found", nsp))
		}
		if err != nil {
			return nil, err
		}

		var tableCnt, partLeafCnt, viewCnt, matViewCnt, seqCnt, idxCnt int64
		_ = db.QueryRowContext(ctx, `
			SELECT
				COALESCE(COUNT(*) FILTER (WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition), 0),
				COALESCE(COUNT(*) FILTER (WHERE c.relispartition), 0),
				COALESCE(COUNT(*) FILTER (WHERE c.relkind = 'v'), 0),
				COALESCE(COUNT(*) FILTER (WHERE c.relkind = 'm'), 0),
				COALESCE(COUNT(*) FILTER (WHERE c.relkind = 'S'), 0),
				COALESCE(COUNT(*) FILTER (WHERE c.relkind = 'i'), 0)
			FROM pg_catalog.pg_class c
			WHERE c.relnamespace = $1
		`, oid).Scan(&tableCnt, &partLeafCnt, &viewCnt, &matViewCnt, &seqCnt, &idxCnt)

		var routineCnt, triggerCnt int64
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_proc WHERE pronamespace = $1`, oid).Scan(&routineCnt)
		_ = db.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM pg_catalog.pg_trigger t
			JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
			WHERE c.relnamespace = $1 AND NOT t.tgisinternal
		`, oid).Scan(&triggerCnt)

		out := &CatalogContainerDetail{
			Engine:        driver.DialectPostgres,
			Kind:          "schema",
			Catalog:       targetDB,
			Namespace:     nsp,
			DisplayName:   targetDB + "/" + nsp,
			Owner:         owner,
			TableCount:    tableCnt,
			ViewCount:     viewCnt,
			MatViewCount:  matViewCnt,
			RoutineCount:  routineCnt,
			SequenceCount: seqCnt,
			TriggerCount:  triggerCnt,
			IndexCount:    idxCnt,
		}

		totalRel := tableCnt + partLeafCnt + matViewCnt
		if totalRel <= 2000 {
			var sz sql.NullInt64
			if err := db.QueryRowContext(ctx, `
				SELECT COALESCE(SUM(pg_catalog.pg_total_relation_size(c.oid)), 0)
				FROM pg_catalog.pg_class c
				WHERE c.relnamespace = $1 AND c.relkind IN ('r', 'm')
			`, oid).Scan(&sz); err == nil && sz.Valid {
				v := sz.Int64
				out.SizeBytes = &v
			}
		} else {
			out.Warnings = append(out.Warnings, i18n.T(ctx, "dba.cat_pg_large_schema_warn", totalRel))
		}

		var dbEncoding, dbCollate string
		_ = db.QueryRowContext(ctx, `
			SELECT pg_catalog.pg_encoding_to_char(encoding), COALESCE(datcollate, '')
			FROM pg_catalog.pg_database
			WHERE datname = current_database()
		`).Scan(&dbEncoding, &dbCollate)
		out.Encoding = dbEncoding
		out.Collation = dbCollate

		props := []CatalogProperty{
			{Key: "database", Label: i18n.T(ctx, "dba.cat_prop_database"), Value: targetDB, Mono: true},
			{Key: "schema", Label: i18n.T(ctx, "dba.cat_prop_schema"), Value: nsp, Mono: true},
			{Key: "owner", Label: i18n.T(ctx, "dba.cat_prop_owner"), Value: owner, Mono: true},
		}
		if dbEncoding != "" {
			props = append(props, CatalogProperty{Key: "encoding", Label: i18n.T(ctx, "dba.cat_prop_encoding"), Value: dbEncoding, Mono: true})
		}
		if dbCollate != "" {
			props = append(props, CatalogProperty{Key: "collation", Label: i18n.T(ctx, "dba.cat_prop_collation"), Value: dbCollate, Mono: true})
		}
		if acl.Valid && strings.TrimSpace(acl.String) != "" {
			props = append(props, CatalogProperty{Key: "acl", Label: i18n.T(ctx, "dba.cat_prop_acl"), Value: acl.String, Mono: true})
		}
		if description.Valid && strings.TrimSpace(description.String) != "" {
			props = append(props, CatalogProperty{Key: "comment", Label: i18n.T(ctx, "dba.cat_prop_comment"), Value: description.String})
		}
		out.Properties = props

		var ddl strings.Builder
		fmt.Fprintf(&ddl, "CREATE SCHEMA IF NOT EXISTS %s\n  AUTHORIZATION %s;", quotePGIdent(nsp), quotePGIdent(owner))
		if description.Valid && strings.TrimSpace(description.String) != "" {
			fmt.Fprintf(&ddl, "\n\nCOMMENT ON SCHEMA %s IS '%s';", quotePGIdent(nsp), escapeSQLSingleQuote(description.String))
		}
		out.CreateSQL = ddl.String()
		return out, nil
	}

	// Database-level inspection
	var (
		oid         int64
		owner       string
		encoding    string
		collate     string
		ctype       string
		tablespace  string
		connLimit   int64
		sizeBytes   sql.NullInt64
		acl         sql.NullString
		description sql.NullString
	)
	err := db.QueryRowContext(ctx, `
		SELECT
			d.oid,
			pg_catalog.pg_get_userbyid(d.datdba),
			pg_catalog.pg_encoding_to_char(d.encoding),
			COALESCE(d.datcollate, ''),
			COALESCE(d.datctype, ''),
			COALESCE(ts.spcname, 'pg_default'),
			d.datconnlimit,
			CASE WHEN pg_catalog.has_database_privilege(d.datname, 'CONNECT')
			     THEN pg_catalog.pg_database_size(d.oid)
			     ELSE NULL END,
			array_to_string(d.datacl, ', '),
			pg_catalog.shobj_description(d.oid, 'pg_database')
		FROM pg_catalog.pg_database d
		LEFT JOIN pg_catalog.pg_tablespace ts ON ts.oid = d.dattablespace
		WHERE d.datname = $1
	`, targetDB).Scan(&oid, &owner, &encoding, &collate, &ctype, &tablespace, &connLimit, &sizeBytes, &acl, &description)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_pg_db_not_found", targetDB))
	}
	if err != nil {
		return nil, err
	}

	out := &CatalogContainerDetail{
		Engine:      driver.DialectPostgres,
		Kind:        "database",
		Catalog:     targetDB,
		DisplayName: targetDB,
		Owner:       owner,
		Encoding:    encoding,
		Collation:   collate,
		Ctype:       ctype,
		Tablespace:  tablespace,
		ConnLimit:   &connLimit,
	}
	if sizeBytes.Valid {
		v := sizeBytes.Int64
		out.SizeBytes = &v
	}

	var activeBackends int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_stat_activity WHERE datname = $1`, targetDB).Scan(&activeBackends); err == nil {
		out.ActiveBackends = &activeBackends
	}

	// Schema list and object totals inside this database
	rows, err := db.QueryContext(ctx, `
		SELECT
			n.nspname,
			pg_catalog.pg_get_userbyid(n.nspowner),
			COALESCE(COUNT(c.oid) FILTER (WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition), 0),
			COALESCE(COUNT(c.oid) FILTER (WHERE c.relkind = 'v'), 0),
			COALESCE(COUNT(c.oid) FILTER (WHERE c.relkind = 'm'), 0),
			COALESCE(COUNT(c.oid) FILTER (WHERE c.relkind = 'S'), 0)
		FROM pg_catalog.pg_namespace n
		LEFT JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid
		WHERE n.nspname NOT LIKE 'pg_%' AND n.nspname <> 'information_schema'
		GROUP BY n.oid, n.nspname, n.nspowner
		ORDER BY CASE WHEN n.nspname = 'public' THEN 0 ELSE 1 END, n.nspname ASC
	`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var sName, sOwner string
			var tbls, views, mvs, seqs int64
			if rows.Scan(&sName, &sOwner, &tbls, &views, &mvs, &seqs) != nil {
				continue
			}
			out.SchemaCount++
			out.TableCount += tbls
			out.ViewCount += views
			out.MatViewCount += mvs
			out.SequenceCount += seqs
			var extra string
			if views+mvs+seqs > 0 {
				extra = i18n.T(ctx, "dba.cat_pg_schema_extra_counts", views, mvs, seqs)
			}
			out.Children = append(out.Children, CatalogChildSummary{
				Name:       sName,
				Kind:       "schema",
				Owner:      sOwner,
				TableCount: tbls,
				Extra:      extra,
			})
		}
	}

	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname NOT LIKE 'pg_%' AND n.nspname <> 'information_schema'
	`).Scan(&out.RoutineCount)

	extRows, extErr := db.QueryContext(ctx, `
		SELECT e.extname, e.extversion, n.nspname
		FROM pg_catalog.pg_extension e
		JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
		ORDER BY e.extname ASC
	`)
	if extErr == nil {
		defer extRows.Close()
		for extRows.Next() {
			var eName, eVer, eSchema string
			if extRows.Scan(&eName, &eVer, &eSchema) != nil {
				continue
			}
			out.Extensions = append(out.Extensions, CatalogChildSummary{
				Name:  eName,
				Kind:  "extension",
				Extra: fmt.Sprintf("v%s (%s)", eVer, eSchema),
			})
		}
	}

	connLimitText := strconv.FormatInt(connLimit, 10)
	if connLimit < 0 {
		connLimitText = i18n.T(ctx, "dba.cat_prop_unlimited")
	}
	props := []CatalogProperty{
		{Key: "database", Label: i18n.T(ctx, "dba.cat_prop_database"), Value: targetDB, Mono: true},
		{Key: "owner", Label: i18n.T(ctx, "dba.cat_prop_owner"), Value: owner, Mono: true},
		{Key: "encoding", Label: i18n.T(ctx, "dba.cat_prop_encoding"), Value: encoding, Mono: true},
	}
	if collate != "" {
		props = append(props, CatalogProperty{Key: "collation", Label: i18n.T(ctx, "dba.cat_prop_collation"), Value: collate, Mono: true})
	}
	if ctype != "" {
		props = append(props, CatalogProperty{Key: "ctype", Label: i18n.T(ctx, "dba.cat_prop_ctype"), Value: ctype, Mono: true})
	}
	props = append(props,
		CatalogProperty{Key: "tablespace", Label: i18n.T(ctx, "dba.cat_prop_tablespace"), Value: tablespace, Mono: true},
		CatalogProperty{Key: "connLimit", Label: i18n.T(ctx, "dba.cat_prop_conn_limit"), Value: connLimitText},
	)
	if out.ActiveBackends != nil {
		props = append(props, CatalogProperty{Key: "activeBackends", Label: i18n.T(ctx, "dba.cat_prop_active_backends"), Value: strconv.FormatInt(*out.ActiveBackends, 10)})
	}
	if acl.Valid && strings.TrimSpace(acl.String) != "" {
		props = append(props, CatalogProperty{Key: "acl", Label: i18n.T(ctx, "dba.cat_prop_acl"), Value: acl.String, Mono: true})
	}
	if description.Valid && strings.TrimSpace(description.String) != "" {
		props = append(props, CatalogProperty{Key: "comment", Label: i18n.T(ctx, "dba.cat_prop_comment"), Value: description.String})
	}
	out.Properties = props

	withOpts := []string{
		fmt.Sprintf("OWNER = %s", quotePGIdent(owner)),
		fmt.Sprintf("ENCODING = '%s'", escapeSQLSingleQuote(encoding)),
	}
	if collate != "" {
		withOpts = append(withOpts, fmt.Sprintf("LC_COLLATE = '%s'", escapeSQLSingleQuote(collate)))
	}
	if ctype != "" {
		withOpts = append(withOpts, fmt.Sprintf("LC_CTYPE = '%s'", escapeSQLSingleQuote(ctype)))
	}
	withOpts = append(withOpts,
		fmt.Sprintf("TABLESPACE = %s", quotePGIdent(tablespace)),
		fmt.Sprintf("CONNECTION LIMIT = %d", connLimit),
	)
	var ddl strings.Builder
	fmt.Fprintf(&ddl, "CREATE DATABASE %s\n  WITH %s;", quotePGIdent(targetDB), strings.Join(withOpts, "\n       "))
	if description.Valid && strings.TrimSpace(description.String) != "" {
		fmt.Fprintf(&ddl, "\n\nCOMMENT ON DATABASE %s IS '%s';", quotePGIdent(targetDB), escapeSQLSingleQuote(description.String))
	}
	out.CreateSQL = ddl.String()
	return out, nil
}

func inspectMySQLContainer(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*CatalogContainerDetail, error) {
	db := drv.RawDB()
	dbName := strings.TrimSpace(path.Catalog)
	if dbName == "" {
		dbName = strings.TrimSpace(path.Name)
	}
	if dbName == "" {
		dbName = strings.TrimSpace(drv.Profile().Database)
	}

	var charset, collation string
	err := db.QueryRowContext(ctx, `
		SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME
		FROM information_schema.SCHEMATA
		WHERE SCHEMA_NAME = ?
	`, dbName).Scan(&charset, &collation)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_mysql_db_not_found", dbName))
	}
	if err != nil {
		return nil, err
	}

	var encryption sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT DEFAULT_ENCRYPTION FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?`, dbName).Scan(&encryption)

	out := &CatalogContainerDetail{
		Engine:      drv.Dialect(),
		Kind:        "database",
		Catalog:     dbName,
		DisplayName: dbName,
		Encoding:    charset,
		Collation:   collation,
	}

	// Fast object counts
	if tRows, tErr := db.QueryContext(ctx, `
		SELECT TABLE_TYPE, COUNT(*)
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ?
		GROUP BY TABLE_TYPE
	`, dbName); tErr == nil {
		defer tRows.Close()
		for tRows.Next() {
			var typ string
			var cnt int64
			if tRows.Scan(&typ, &cnt) != nil {
				continue
			}
			switch strings.ToUpper(typ) {
			case "BASE TABLE":
				out.TableCount += cnt
			case "VIEW":
				out.ViewCount += cnt
			}
		}
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = ?`, dbName).Scan(&out.RoutineCount)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = ?`, dbName).Scan(&out.TriggerCount)
	var eventCnt int64
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = ?`, dbName).Scan(&eventCnt)

	if out.TableCount <= 5000 {
		var dataLen, idxLen, dataFree sql.NullInt64
		if err := db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(DATA_LENGTH), 0), COALESCE(SUM(INDEX_LENGTH), 0), COALESCE(SUM(DATA_FREE), 0)
			FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
		`, dbName).Scan(&dataLen, &idxLen, &dataFree); err == nil {
			dVal := dataLen.Int64
			iVal := idxLen.Int64
			fVal := dataFree.Int64
			total := dVal + iVal
			out.DataBytes = &dVal
			out.IndexBytes = &iVal
			out.FreeBytes = &fVal
			out.SizeBytes = &total
		}
		if cRows, cErr := db.QueryContext(ctx, `
			SELECT COALESCE(TABLE_COLLATION, ''), COUNT(*), COALESCE(SUM(DATA_LENGTH + INDEX_LENGTH), 0)
			FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE' AND TABLE_COLLATION IS NOT NULL
			GROUP BY TABLE_COLLATION
			ORDER BY COUNT(*) DESC, TABLE_COLLATION ASC
		`, dbName); cErr == nil {
			defer cRows.Close()
			for cRows.Next() {
				var collName string
				var cnt, sz int64
				if cRows.Scan(&collName, &cnt, &sz) != nil || collName == "" {
					continue
				}
				szCopy := sz
				out.Children = append(out.Children, CatalogChildSummary{
					Name:       collName,
					Kind:       "collation",
					TableCount: cnt,
					SizeBytes:  &szCopy,
					Extra:      i18n.T(ctx, "dba.cat_mysql_collation_extra", cnt),
				})
			}
		}
	} else {
		out.Warnings = append(out.Warnings, i18n.T(ctx, "dba.cat_mysql_large_db_warn", out.TableCount))
	}

	// Native SHOW CREATE DATABASE
	if createSQL, err := showCreateDatabaseMySQL(ctx, db, drv.Dialect(), dbName); err == nil && strings.TrimSpace(createSQL) != "" {
		out.CreateSQL = ensureSemi(createSQL)
	} else {
		if err != nil {
			out.Warnings = append(out.Warnings, i18n.T(ctx, "dba.cat_mysql_show_create_warn", err.Error()))
		}
		out.CreateSQL = fmt.Sprintf(
			"CREATE DATABASE %s /*!40100 DEFAULT CHARACTER SET %s COLLATE %s */;",
			quoteIdentFor(drv.Dialect(), dbName), charset, collation,
		)
	}

	props := []CatalogProperty{
		{Key: "database", Label: i18n.T(ctx, "dba.cat_prop_database"), Value: dbName, Mono: true},
		{Key: "charset", Label: i18n.T(ctx, "dba.cat_prop_charset"), Value: charset, Mono: true},
		{Key: "collation", Label: i18n.T(ctx, "dba.cat_prop_collation"), Value: collation, Mono: true},
	}
	if encryption.Valid && strings.TrimSpace(encryption.String) != "" {
		props = append(props, CatalogProperty{Key: "encryption", Label: i18n.T(ctx, "dba.cat_prop_encryption"), Value: encryption.String, Mono: true})
	}
	if out.DataBytes != nil {
		props = append(props, CatalogProperty{Key: "dataBytes", Label: i18n.T(ctx, "dba.cat_prop_data_bytes"), Value: fmtBytesHuman(*out.DataBytes)})
	}
	if out.IndexBytes != nil {
		props = append(props, CatalogProperty{Key: "indexBytes", Label: i18n.T(ctx, "dba.cat_prop_index_bytes"), Value: fmtBytesHuman(*out.IndexBytes)})
	}
	if out.FreeBytes != nil {
		props = append(props, CatalogProperty{Key: "freeBytes", Label: i18n.T(ctx, "dba.cat_prop_free_bytes"), Value: fmtBytesHuman(*out.FreeBytes)})
	}
	if eventCnt > 0 {
		props = append(props, CatalogProperty{Key: "events", Label: i18n.T(ctx, "dba.cat_prop_events"), Value: strconv.FormatInt(eventCnt, 10)})
	}
	out.Properties = props
	return out, nil
}

func inspectSQLiteContainer(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*CatalogContainerDetail, error) {
	db := drv.RawDB()
	alias := strings.TrimSpace(path.Catalog)
	if alias == "" {
		alias = strings.TrimSpace(path.Name)
	}
	if alias == "" {
		alias = "main"
	}
	qAlias := quoteSQLiteIdent(alias)

	var filePath string
	if rows, err := db.QueryContext(ctx, "PRAGMA database_list"); err == nil {
		defer rows.Close()
		for rows.Next() {
			var seq int
			var name string
			var file sql.NullString
			if rows.Scan(&seq, &name, &file) == nil && name == alias {
				filePath = file.String
				break
			}
		}
	}

	var pageSize, pageCount, freelistCount, userVersion int64
	var encoding, journalMode, sqliteVer string
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.page_size", qAlias)).Scan(&pageSize)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.page_count", qAlias)).Scan(&pageCount)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.freelist_count", qAlias)).Scan(&freelistCount)
	_ = db.QueryRowContext(ctx, "PRAGMA encoding").Scan(&encoding)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.journal_mode", qAlias)).Scan(&journalMode)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.user_version", qAlias)).Scan(&userVersion)
	_ = db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&sqliteVer)

	out := &CatalogContainerDetail{
		Engine:      driver.DialectSQLite,
		Kind:        "database",
		Catalog:     alias,
		DisplayName: alias,
		Encoding:    encoding,
	}

	if sRows, sErr := db.QueryContext(ctx, fmt.Sprintf("SELECT type, COUNT(*) FROM %s.sqlite_schema GROUP BY type", qAlias)); sErr == nil {
		defer sRows.Close()
		for sRows.Next() {
			var typ string
			var cnt int64
			if sRows.Scan(&typ, &cnt) != nil {
				continue
			}
			switch typ {
			case "table":
				out.TableCount += cnt
			case "view":
				out.ViewCount += cnt
			case "index":
				out.IndexCount += cnt
			case "trigger":
				out.TriggerCount += cnt
			}
		}
	}

	logicalSize := pageSize * pageCount
	freeSize := pageSize * freelistCount
	var walSize int64
	if filePath != "" {
		if st, err := os.Stat(filePath); err == nil {
			sz := st.Size()
			out.SizeBytes = &sz
		}
		if wst, err := os.Stat(filePath + "-wal"); err == nil {
			walSize = wst.Size()
		}
	}
	if out.SizeBytes == nil && logicalSize > 0 {
		out.SizeBytes = &logicalSize
	}
	if freeSize >= 0 && pageSize > 0 {
		out.FreeBytes = &freeSize
	}

	displayFile := filePath
	if displayFile == "" {
		displayFile = i18n.T(ctx, "dba.cat_prop_in_memory")
	}

	props := []CatalogProperty{
		{Key: "alias", Label: i18n.T(ctx, "dba.cat_prop_alias"), Value: alias, Mono: true},
		{Key: "filePath", Label: i18n.T(ctx, "dba.cat_prop_file_path"), Value: displayFile, Mono: true},
		{Key: "sqliteVersion", Label: i18n.T(ctx, "dba.cat_prop_sqlite_ver"), Value: sqliteVer, Mono: true},
		{Key: "encoding", Label: i18n.T(ctx, "dba.cat_prop_encoding"), Value: encoding, Mono: true},
		{Key: "journalMode", Label: i18n.T(ctx, "dba.cat_prop_journal_mode"), Value: journalMode, Mono: true},
		{Key: "pageSize", Label: i18n.T(ctx, "dba.cat_prop_page_size"), Value: fmt.Sprintf("%d B", pageSize)},
		{Key: "pageCount", Label: i18n.T(ctx, "dba.cat_prop_page_count"), Value: strconv.FormatInt(pageCount, 10)},
		{Key: "freelist", Label: i18n.T(ctx, "dba.cat_prop_freelist"), Value: fmt.Sprintf("%d (%s)", freelistCount, fmtBytesHuman(freeSize))},
		{Key: "userVersion", Label: i18n.T(ctx, "dba.cat_prop_user_version"), Value: strconv.FormatInt(userVersion, 10)},
	}
	if walSize > 0 {
		props = append(props, CatalogProperty{Key: "walBytes", Label: i18n.T(ctx, "dba.cat_prop_wal_bytes"), Value: fmtBytesHuman(walSize)})
	}
	out.Properties = props

	if alias != "main" && filePath != "" {
		out.CreateSQL = fmt.Sprintf("ATTACH DATABASE '%s' AS %s;", escapeSQLSingleQuote(filePath), quoteSQLiteIdent(alias))
	} else {
		out.CreateSQL = fmt.Sprintf(
			"-- SQLite %s (%s)\n-- File: %s\nPRAGMA encoding; -- %s\nPRAGMA journal_mode; -- %s\nPRAGMA page_size; -- %d",
			alias, sqliteVer, displayFile, encoding, journalMode, pageSize,
		)
	}
	return out, nil
}

func inspectMongoContainer(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*CatalogContainerDetail, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_mongo_not_driver", drv.Profile().ID))
	}
	dbName := strings.TrimSpace(path.Catalog)
	if dbName == "" {
		dbName = strings.TrimSpace(path.Name)
	}
	if dbName == "" {
		dbName = strings.TrimSpace(drv.Profile().Database)
	}
	if dbName == "" {
		dbName = "test"
	}

	var stats bson.M
	if err := md.Client().Database(dbName).RunCommand(ctx, bson.D{{Key: "dbStats", Value: 1}, {Key: "scale", Value: 1}}).Decode(&stats); err != nil {
		return nil, err
	}

	colls := bsonInt64(stats["collections"])
	views := bsonInt64(stats["views"])
	objs := bsonInt64(stats["objects"])
	idxs := bsonInt64(stats["indexes"])
	dataB := bsonInt64(stats["dataSize"])
	idxB := bsonInt64(stats["indexSize"])
	storageB := bsonInt64(stats["storageSize"])
	totalB := bsonInt64(stats["totalSize"])
	if totalB <= 0 {
		totalB = storageB + idxB
	}
	avgObj := bsonFloat64(stats["avgObjSize"])

	out := &CatalogContainerDetail{
		Engine:      driver.DialectMongoDB,
		Kind:        "database",
		Catalog:     dbName,
		DisplayName: dbName,
		SizeBytes:   &totalB,
		DataBytes:   &dataB,
		IndexBytes:  &idxB,
		TableCount:  colls,
		ViewCount:   views,
		IndexCount:  idxs,
		ObjectCount: &objs,
		Properties: []CatalogProperty{
			{Key: "database", Label: i18n.T(ctx, "dba.cat_prop_database"), Value: dbName, Mono: true},
			{Key: "dataBytes", Label: i18n.T(ctx, "dba.cat_prop_data_bytes"), Value: fmtBytesHuman(dataB)},
			{Key: "storageBytes", Label: i18n.T(ctx, "dba.cat_prop_storage_size"), Value: fmtBytesHuman(storageB)},
			{Key: "indexBytes", Label: i18n.T(ctx, "dba.cat_prop_index_bytes"), Value: fmtBytesHuman(idxB)},
			{Key: "avgObjSize", Label: i18n.T(ctx, "dba.cat_prop_avg_obj_size"), Value: fmt.Sprintf("%.0f B", avgObj)},
		},
		CreateSQL: fmt.Sprintf("// MongoDB Database: %s\nuse %s\ndb.stats();", dbName, dbName),
	}
	return out, nil
}

// PlanCreateCatalogContainer builds a safety-checked ChangePlan for creating a database, schema, or collection.
func PlanCreateCatalogContainer(ctx context.Context, drv driver.DBDriver, req CreateCatalogContainerRequest) (*ChangePlan, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_name_required"))
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_name_invalid_chars"))
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "database"
	}

	profile := drv.Profile()
	dialect := drv.Dialect()

	switch dialect {
	case driver.DialectPostgres:
		if kind == "schema" {
			targetDB := strings.TrimSpace(req.Catalog)
			if targetDB == "" {
				targetDB = driver.DefaultPostgresDatabase(profile)
			}
			var stmt strings.Builder
			stmt.WriteString("CREATE SCHEMA ")
			if req.IfNotExists {
				stmt.WriteString("IF NOT EXISTS ")
			}
			stmt.WriteString(quotePGIdent(name))
			if owner := strings.TrimSpace(req.Owner); owner != "" {
				fmt.Fprintf(&stmt, " AUTHORIZATION %s", quotePGIdent(owner))
			}
			stmt.WriteByte(';')

			steps := []PlanStep{{
				Index:     1,
				Title:     i18n.T(ctx, "dba.cat_step_create_schema", name),
				Statement: stmt.String(),
				Lock:      LockMetadata,
			}}
			if comment := strings.TrimSpace(req.Comment); comment != "" {
				steps = append(steps, PlanStep{
					Index:     2,
					Title:     i18n.T(ctx, "dba.cat_step_comment"),
					Statement: fmt.Sprintf("COMMENT ON SCHEMA %s IS '%s';", quotePGIdent(name), escapeSQLSingleQuote(comment)),
					Lock:      LockMetadata,
				})
			}

			risk := RiskHigh
			return &ChangePlan{
				ConnID:         profile.ID,
				Kind:           "create_schema",
				Schema:         targetDB + "/public",
				Engine:         dialect,
				Env:            profile.Env,
				Title:          i18n.T(ctx, "dba.cat_plan_create_schema", targetDB, name),
				TargetObject:   targetDB + "." + name,
				Risk:           risk,
				ConfirmMode:    ConfirmModeFor(profile.Env, risk),
				Steps:          steps,
				RollbackScript: fmt.Sprintf("DROP SCHEMA IF EXISTS %s;", quotePGIdent(name)),
			}, nil
		}

		if kind != "database" {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_unsupported_create", kind, dialect))
		}
		var withOpts []string
		if owner := strings.TrimSpace(req.Owner); owner != "" {
			withOpts = append(withOpts, fmt.Sprintf("OWNER = %s", quotePGIdent(owner)))
		}
		if tmpl := strings.TrimSpace(req.Template); tmpl != "" {
			withOpts = append(withOpts, fmt.Sprintf("TEMPLATE = %s", quotePGIdent(tmpl)))
		}
		if enc := strings.TrimSpace(req.Encoding); enc != "" {
			if !safeIdentTokenRe.MatchString(enc) {
				return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_invalid_token", "encoding", enc))
			}
			withOpts = append(withOpts, fmt.Sprintf("ENCODING = '%s'", enc))
		}
		if lc := strings.TrimSpace(req.LcCollate); lc != "" {
			withOpts = append(withOpts, fmt.Sprintf("LC_COLLATE = '%s'", escapeSQLSingleQuote(lc)))
		}
		if ct := strings.TrimSpace(req.LcCtype); ct != "" {
			withOpts = append(withOpts, fmt.Sprintf("LC_CTYPE = '%s'", escapeSQLSingleQuote(ct)))
		}
		if ts := strings.TrimSpace(req.Tablespace); ts != "" {
			withOpts = append(withOpts, fmt.Sprintf("TABLESPACE = %s", quotePGIdent(ts)))
		}
		if req.ConnLimit != nil {
			withOpts = append(withOpts, fmt.Sprintf("CONNECTION LIMIT = %d", *req.ConnLimit))
		}

		var stmt strings.Builder
		fmt.Fprintf(&stmt, "CREATE DATABASE %s", quotePGIdent(name))
		if len(withOpts) > 0 {
			stmt.WriteString("\n  WITH ")
			stmt.WriteString(strings.Join(withOpts, "\n       "))
		}
		stmt.WriteByte(';')

		steps := []PlanStep{{
			Index:     1,
			Title:     i18n.T(ctx, "dba.cat_step_create_db", name),
			Statement: stmt.String(),
			Lock:      LockMetadata,
			OutsideTx: true,
		}}
		if comment := strings.TrimSpace(req.Comment); comment != "" {
			steps = append(steps, PlanStep{
				Index:     2,
				Title:     i18n.T(ctx, "dba.cat_step_comment"),
				Statement: fmt.Sprintf("COMMENT ON DATABASE %s IS '%s';", quotePGIdent(name), escapeSQLSingleQuote(comment)),
				Lock:      LockMetadata,
			})
		}

		var warnings []string
		if (strings.TrimSpace(req.LcCollate) != "" || strings.TrimSpace(req.LcCtype) != "") && strings.TrimSpace(req.Template) == "" {
			warnings = append(warnings, i18n.T(ctx, "dba.cat_pg_locale_template_warn"))
		}

		risk := RiskHigh
		return &ChangePlan{
			ConnID:         profile.ID,
			Kind:           "create_database",
			Schema:         "",
			Engine:         dialect,
			Env:            profile.Env,
			Title:          i18n.T(ctx, "dba.cat_plan_create_db", name),
			TargetObject:   name,
			Risk:           risk,
			ConfirmMode:    ConfirmModeFor(profile.Env, risk),
			Warnings:       warnings,
			Steps:          steps,
			RollbackScript: fmt.Sprintf("DROP DATABASE IF EXISTS %s;", quotePGIdent(name)),
		}, nil

	case driver.DialectMySQL, driver.DialectMariaDB:
		if kind != "database" && kind != "schema" {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_unsupported_create", kind, dialect))
		}
		var stmt strings.Builder
		stmt.WriteString("CREATE DATABASE ")
		if req.IfNotExists {
			stmt.WriteString("IF NOT EXISTS ")
		}
		stmt.WriteString(quoteIdentFor(dialect, name))
		if cs := strings.TrimSpace(req.Charset); cs != "" {
			if !safeIdentTokenRe.MatchString(cs) {
				return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_invalid_token", "charset", cs))
			}
			fmt.Fprintf(&stmt, " DEFAULT CHARACTER SET %s", cs)
		}
		if coll := strings.TrimSpace(req.Collation); coll != "" {
			if !safeIdentTokenRe.MatchString(coll) {
				return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_invalid_token", "collation", coll))
			}
			fmt.Fprintf(&stmt, " DEFAULT COLLATE %s", coll)
		}
		stmt.WriteByte(';')

		risk := RiskHigh
		return &ChangePlan{
			ConnID:       profile.ID,
			Kind:         "create_database",
			Schema:       "",
			Engine:       dialect,
			Env:          profile.Env,
			Title:        i18n.T(ctx, "dba.cat_plan_create_db", name),
			TargetObject: name,
			Risk:         risk,
			ConfirmMode:  ConfirmModeFor(profile.Env, risk),
			Steps: []PlanStep{{
				Index:     1,
				Title:     i18n.T(ctx, "dba.cat_step_create_db", name),
				Statement: stmt.String(),
				Lock:      LockMetadata,
			}},
			RollbackScript: fmt.Sprintf("DROP DATABASE IF EXISTS %s;", quoteIdentFor(dialect, name)),
		}, nil

	case driver.DialectMongoDB:
		var targetDB, collName string
		switch kind {
		case "database":
			if strings.TrimSpace(req.Catalog) != "" {
				targetDB = strings.TrimSpace(req.Catalog)
				collName = name
			} else {
				targetDB = name
				collName = "init"
			}
		case "collection":
			targetDB = strings.TrimSpace(req.Catalog)
			if targetDB == "" {
				targetDB = strings.TrimSpace(profile.Database)
			}
			if targetDB == "" {
				targetDB = "test"
			}
			collName = name
		default:
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_unsupported_create", kind, dialect))
		}
		if strings.ContainsAny(targetDB, "\x00\r\n") {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_name_invalid_chars"))
		}

		var stmt string
		if req.Capped {
			sizeBytes := req.MaxBytes
			if sizeBytes <= 0 {
				sizeBytes = 10 * 1024 * 1024
			}
			if req.MaxDocuments > 0 {
				stmt = fmt.Sprintf("db.createCollection(%q, { capped: true, size: %d, max: %d });", collName, sizeBytes, req.MaxDocuments)
			} else {
				stmt = fmt.Sprintf("db.createCollection(%q, { capped: true, size: %d });", collName, sizeBytes)
			}
		} else {
			stmt = fmt.Sprintf("db.createCollection(%q);", collName)
		}

		risk := RiskHigh
		return &ChangePlan{
			ConnID:       profile.ID,
			Kind:         "create_" + kind,
			Schema:       targetDB,
			Engine:       dialect,
			Env:          profile.Env,
			Title:        i18n.T(ctx, "dba.cat_plan_create_coll", targetDB, collName),
			TargetObject: targetDB + "." + collName,
			Risk:         risk,
			ConfirmMode:  ConfirmModeFor(profile.Env, risk),
			Steps: []PlanStep{{
				Index:     1,
				Title:     i18n.T(ctx, "dba.cat_step_create_coll", collName),
				Statement: stmt,
				Lock:      LockMetadata,
			}},
			RollbackScript: fmt.Sprintf("db.getCollection(%q).drop();", collName),
		}, nil

	default:
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_unsupported_create", kind, dialect))
	}
}

func showCreateDatabaseMySQL(ctx context.Context, db *sql.DB, dialect driver.Dialect, dbName string) (string, error) {
	rows, err := db.QueryContext(ctx, "SHOW CREATE DATABASE "+quoteIdentFor(dialect, dbName))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	if !rows.Next() {
		if rerr := rows.Err(); rerr != nil {
			return "", rerr
		}
		return "", sql.ErrNoRows
	}
	vals := make([]sql.RawBytes, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return "", err
	}
	if len(vals) < 2 {
		return "", fmt.Errorf("unexpected SHOW CREATE DATABASE column count: %d", len(vals))
	}
	return string(vals[1]), nil
}

func escapeSQLSingleQuote(s string) string {
	return strings.ReplaceAll(s, `'`, `''`)
}

func fmtBytesHuman(b int64) string {
	if b < 0 {
		return "—"
	}
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	if b < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(b)/1024)
	}
	if b < 1024*1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
	}
	return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
}

func bsonInt64(v any) int64 {
	switch x := v.(type) {
	case int32:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case float32:
		return int64(x)
	case int:
		return int64(x)
	default:
		return 0
	}
}

func bsonFloat64(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}
