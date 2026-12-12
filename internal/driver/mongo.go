package driver

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// MongoDriver implements DBDriver for MongoDB (4.4–8.x, primary target 7.0+) using pure-Go mongo-driver/v2.
type MongoDriver struct {
	profile ConnectionProfile
	cfg     MongoConfig
	client  *mongo.Client
	tunnel  *SSHTunnel
}

// OpenMongo initializes a pure-Go MongoDB client pool with optional in-memory SSH tunnel and ReadPreference.
func OpenMongo(profile ConnectionProfile, secrets Secrets) (DBDriver, error) {
	return OpenMongoWithLocale(profile, secrets, i18n.LocaleEN)
}

// OpenMongoWithLocale initializes a MongoDB client pool and formats setup errors in loc.
func OpenMongoWithLocale(profile ConnectionProfile, secrets Secrets, loc i18n.Locale) (DBDriver, error) {
	cfg, err := profile.NormalizedMongoConfigWithLocale(loc)
	if err != nil {
		return nil, err
	}

	tunnel, err := OpenSSHTunnel(profile.SSH, secrets)
	if err != nil {
		return nil, err
	}

	opts := options.Client()
	if cfg.URI != "" {
		opts.ApplyURI(cfg.URI)
	} else {
		hosts := parseMongoHosts(profile.Host, profile.Port)
		if len(hosts) == 0 {
			if tunnel != nil {
				_ = tunnel.Close()
			}
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_need_host_or_uri"))
		}
		opts.SetHosts(hosts)
	}

	if profile.User != "" || secrets.Password != "" || cfg.AuthMechanism == "MONGODB-X509" {
		cred := options.Credential{
			AuthSource:    cfg.AuthSource,
			AuthMechanism: cfg.AuthMechanism,
			Username:      profile.User,
			Password:      secrets.Password,
		}
		opts.SetAuth(cred)
	}

	if cfg.ReplicaSet != "" {
		opts.SetReplicaSet(cfg.ReplicaSet)
	}
	if cfg.DirectConnection {
		opts.SetDirect(true)
	}

	switch strings.ToLower(profile.SSLMode) {
	case "require", "true":
		opts.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
	case "skip-verify":
		opts.SetTLSConfig(&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	}

	rp, err := ReadPrefFromStringWithLocale(cfg.ReadPreference, cfg.MaxStalenessSeconds, loc)
	if err != nil {
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, err
	}
	if rp != nil {
		opts.SetReadPreference(rp)
	}

	if tunnel != nil {
		opts.SetDialer(tunnel)
	}
	opts.SetConnectTimeout(15 * time.Second)
	opts.SetServerSelectionTimeout(15 * time.Second)

	client, err := mongo.Connect(opts)
	if err != nil {
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, wrapMongoSRVTunnelErrWithLocale(cfg, err, loc)
	}

	profile.Mongo = &cfg
	return &MongoDriver{
		profile: profile,
		cfg:     cfg,
		client:  client,
		tunnel:  tunnel,
	}, nil
}

func wrapMongoSRVTunnelErr(cfg MongoConfig, err error) error {
	return wrapMongoSRVTunnelErrWithLocale(cfg, err, i18n.LocaleEN)
}

func wrapMongoSRVTunnelErrWithLocale(cfg MongoConfig, err error, loc i18n.Locale) error {
	if err == nil {
		return nil
	}
	if cfg.SRVWarning {
		return fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_srv_tunnel_hint", err))
	}
	return err
}

func parseMongoHosts(hostStr string, defaultPort int) []string {
	if defaultPort <= 0 {
		defaultPort = 27017
	}
	raw := strings.TrimSpace(hostStr)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		h := strings.TrimSpace(p)
		if h == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(h); err == nil {
			out = append(out, h)
		} else {
			out = append(out, net.JoinHostPort(h, strconv.Itoa(defaultPort)))
		}
	}
	return out
}

// ReadPrefFromString converts a read preference string and optional maxStalenessSeconds into *readpref.ReadPref.
func ReadPrefFromString(name string, maxStalenessSec int) (*readpref.ReadPref, error) {
	return ReadPrefFromStringWithLocale(name, maxStalenessSec, i18n.LocaleEN)
}

// ReadPrefFromStringWithLocale converts a read preference string and formats validation errors in loc.
func ReadPrefFromStringWithLocale(name string, maxStalenessSec int, loc i18n.Locale) (*readpref.ReadPref, error) {
	if maxStalenessSec > 0 && maxStalenessSec < 90 {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_readpref_min_staleness", maxStalenessSec))
	}
	var opts []readpref.Option
	if maxStalenessSec >= 90 {
		opts = append(opts, readpref.WithMaxStaleness(time.Duration(maxStalenessSec)*time.Second))
	}
	switch strings.TrimSpace(name) {
	case "", "primary":
		if len(opts) > 0 {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_readpref_primary_no_staleness"))
		}
		return readpref.Primary(), nil
	case "primaryPreferred":
		return readpref.PrimaryPreferred(opts...), nil
	case "secondary":
		return readpref.Secondary(opts...), nil
	case "secondaryPreferred":
		return readpref.SecondaryPreferred(opts...), nil
	case "nearest":
		return readpref.Nearest(opts...), nil
	default:
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.mongo_readpref_unknown", name))
	}
}

func (d *MongoDriver) Dialect() Dialect           { return DialectMongoDB }
func (d *MongoDriver) Profile() ConnectionProfile { return d.profile }
func (d *MongoDriver) RawDB() *sql.DB             { return nil }
func (d *MongoDriver) Client() *mongo.Client      { return d.client }
func (d *MongoDriver) Config() MongoConfig        { return d.cfg }

func (d *MongoDriver) Ping(ctx context.Context) (string, error) {
	if err := d.client.Ping(ctx, nil); err != nil {
		return "", wrapMongoSRVTunnelErrWithLocale(d.cfg, err, i18n.FromContext(ctx))
	}
	var bi struct {
		Version string `bson:"version"`
	}
	if err := d.client.Database("admin").RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&bi); err == nil && bi.Version != "" {
		return bi.Version, nil
	}
	return "MongoDB", nil
}

func (d *MongoDriver) ServerInfo(ctx context.Context) (ServerInfo, error) {
	info := ServerInfo{
		Engine:   DialectMongoDB,
		ReadOnly: d.profile.ReadOnly,
		Topology: "standalone",
		Extra:    map[string]string{},
	}
	if ver, err := d.Ping(ctx); err == nil {
		info.Version = ver
		info.RawVersion = ver
	}
	var hello struct {
		Msg               string   `bson:"msg"`
		SetName           string   `bson:"setName"`
		IsWritablePrimary bool     `bson:"isWritablePrimary"`
		Secondary         bool     `bson:"secondary"`
		Me                string   `bson:"me"`
		Hosts             []string `bson:"hosts"`
		MaxWireVersion    int      `bson:"maxWireVersion"`
	}
	if err := d.client.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err == nil {
		if hello.Msg == "isdbgrid" {
			info.Topology = "mongos"
		} else if hello.SetName != "" {
			if hello.IsWritablePrimary {
				info.Topology = "primary"
			} else {
				info.Topology = "replica"
			}
			info.Extra["setName"] = hello.SetName
		}
		if hello.Me != "" {
			info.Extra["me"] = hello.Me
		}
		if len(hello.Hosts) > 0 {
			info.Extra["members"] = strconv.Itoa(len(hello.Hosts))
		}
		if hello.MaxWireVersion > 0 {
			info.Extra["maxWireVersion"] = strconv.Itoa(hello.MaxWireVersion)
		}
	}
	info.Extra["readPreference"] = d.cfg.ReadPreference
	return info, nil
}

func (d *MongoDriver) Capabilities(ctx context.Context) (CapabilityManifest, error) {
	srv, _ := d.ServerInfo(ctx)
	feats := map[FeatureKey]FeatureStatus{
		FeatQueryEditor:            fullCap(),
		FeatQueryCancel:            fullCap(),
		FeatQueryTxManual:          noneCap(i18n.T(ctx, "driver.cap_mongo_no_tx_reason"), i18n.T(ctx, "driver.cap_mongo_no_tx_fix")),
		FeatQuerySharding:          fullCap(),
		FeatExplainEstimate:        fullCap(),
		FeatExplainAnalyze:         fullCap(),
		FeatInspectorDDL:           fullCap(),
		FeatInspectorRebuild:       noneCap(i18n.T(ctx, "driver.cap_mongo_rebuild_reason"), i18n.T(ctx, "driver.cap_mongo_rebuild_fix")),
		FeatInspectorAffinity:      noneCap(i18n.T(ctx, "driver.cap_mongo_affinity_reason"), i18n.T(ctx, "driver.cap_mongo_affinity_fix")),
		FeatInspectorPartitions:    noneCap(i18n.T(ctx, "driver.cap_mongo_partitions_reason"), i18n.T(ctx, "driver.cap_mongo_partitions_fix")),
		FeatInspectorSchemaProfile: fullCap(),
		FeatMongoPipeline:          fullCap(),
		FeatMongoChangeStream:      fullCap(),
		FeatStorageOverview:        fullCap(),
		FeatStorageDbstat:          noneCap(i18n.T(ctx, "driver.cap_dbstat_sqlite_only"), ""),
		FeatStorageBloat:           fullCap(),
		FeatMonitorSessions:        fullCap(),
		FeatMonitorLocks:           noneCap(i18n.T(ctx, "driver.cap_mongo_locks_reason"), i18n.T(ctx, "driver.cap_mongo_locks_fix")),
		FeatMonitorSlowQueries:     partialCap(i18n.T(ctx, "driver.cap_mongo_slow_reason"), i18n.T(ctx, "driver.cap_mongo_slow_fix")),
		FeatInternalsSettings:      fullCap(),
		FeatInternalsRepl:          fullCap(),
		FeatInternalsSecurity:      fullCap(),
		FeatHealthChecks:           fullCap(),
		FeatBackupCLIGen:           externalCap(i18n.T(ctx, "driver.cap_mongo_backup_cli_reason"), ""),
		FeatBackupOnlineCopy:       noneCap(i18n.T(ctx, "driver.cap_mongo_online_copy_reason"), i18n.T(ctx, "driver.cap_mongo_online_copy_fix")),
	}

	if srv.Topology == "mongos" {
		feats[FeatStorageChunks] = fullCap()
	} else if srv.Topology == "standalone" {
		feats[FeatInternalsRepl] = noneCap(i18n.T(ctx, "driver.cap_mongo_standalone_repl"), "")
		feats[FeatMongoChangeStream] = noneCap(i18n.T(ctx, "driver.cap_mongo_changestream_standalone"), i18n.T(ctx, "driver.cap_mongo_changestream_fix"))
		feats[FeatStorageChunks] = partialCap(i18n.T(ctx, "driver.cap_mongo_non_mongos_reason"), i18n.T(ctx, "driver.cap_mongo_non_mongos_fix"))
	} else {
		feats[FeatStorageChunks] = fullCap()
	}
	if wireVerStr := srv.Extra["maxWireVersion"]; wireVerStr != "" {
		if wv, convErr := strconv.Atoi(wireVerStr); convErr == nil && wv > 0 && wv < 7 {
			feats[FeatMongoChangeStream] = noneCap(i18n.T(ctx, "driver.cap_mongo_changestream_version"), "")
		}
	}

	// Probe $currentOp permission gently.
	curOpCur, curErr := d.client.Database("admin").Aggregate(ctx, bson.A{
		bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: true}, {Key: "idleConnections", Value: false}}}},
		bson.D{{Key: "$limit", Value: 1}},
	})
	if curOpCur != nil {
		_ = curOpCur.Close(ctx)
	}
	if curErr != nil && isMongoAuthErr(curErr) {
		feats[FeatMonitorSessions] = partialCap(i18n.T(ctx, "driver.cap_mongo_inprog_reason"), i18n.T(ctx, "driver.cap_mongo_inprog_fix"))
	}

	// Probe getParameter permission.
	if err := d.client.Database("admin").RunCommand(ctx, bson.D{{Key: "getParameter", Value: "*"}}).Err(); err != nil && isMongoAuthErr(err) {
		feats[FeatInternalsSettings] = noneCap(i18n.T(ctx, "driver.cap_mongo_getparam_reason"), i18n.T(ctx, "driver.cap_mongo_getparam_fix"))
	}

	// Probe profiler status on default database.
	dbName := d.profile.Database
	if dbName == "" {
		dbName = "admin"
	}
	var profStatus struct {
		Was int `bson:"was"`
	}
	if err := d.client.Database(dbName).RunCommand(ctx, bson.D{{Key: "profile", Value: -1}}).Decode(&profStatus); err == nil && profStatus.Was > 0 {
		feats[FeatMonitorSlowQueries] = fullCap()
	}

	return CapabilityManifest{
		ConnID:   d.profile.ID,
		Server:   srv,
		Features: feats,
	}, nil
}

func isMongoAuthErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unauthorized") || strings.Contains(msg, "not authorized") || strings.Contains(msg, "(13)")
}

func (d *MongoDriver) ListDatabases(ctx context.Context) ([]string, error) {
	names, err := d.client.ListDatabaseNames(ctx, bson.D{})
	if err != nil {
		if isMongoAuthErr(err) && strings.TrimSpace(d.profile.Database) != "" {
			return []string{strings.TrimSpace(d.profile.Database)}, nil
		}
		return nil, wrapMongoSRVTunnelErrWithLocale(d.cfg, err, i18n.FromContext(ctx))
	}
	sort.Strings(names)
	return names, nil
}

type mongoCollectionSpec struct {
	Name            string   `bson:"name"`
	Type            string   `bson:"type"`
	Options         bson.Raw `bson:"options"`
	Info            bson.Raw `bson:"info"`
	TimeSeries      bool
	Capped          bool
	HasValidator    bool
	ValidationLevel string
}

func (d *MongoDriver) listCollectionSpecs(ctx context.Context, dbName string) ([]mongoCollectionSpec, error) {
	if dbName == "" {
		dbName = d.profile.Database
	}
	if dbName == "" {
		dbName = "test"
	}
	cur, err := d.client.Database(dbName).ListCollections(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var out []mongoCollectionSpec
	for cur.Next(ctx) {
		var sp mongoCollectionSpec
		if err := cur.Decode(&sp); err != nil {
			return nil, err
		}
		if len(sp.Options) > 0 {
			if _, err := sp.Options.LookupErr("timeseries"); err == nil {
				sp.TimeSeries = true
			}
			if capRV, err := sp.Options.LookupErr("capped"); err == nil && capRV.Type == bson.TypeBoolean && capRV.Boolean() {
				sp.Capped = true
			}
			if _, err := sp.Options.LookupErr("validator"); err == nil {
				sp.HasValidator = true
			}
			if vlRV, err := sp.Options.LookupErr("validationLevel"); err == nil && vlRV.Type == bson.TypeString {
				sp.ValidationLevel = vlRV.StringValue()
			} else if sp.HasValidator {
				sp.ValidationLevel = "strict"
			}
		}
		out = append(out, sp)
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (d *MongoDriver) ListTables(ctx context.Context, schema string) ([]TableMeta, error) {
	specs, err := d.listCollectionSpecs(ctx, schema)
	if err != nil {
		return nil, err
	}
	dbName := schema
	if dbName == "" {
		dbName = d.profile.Database
	}
	out := make([]TableMeta, 0, len(specs))
	for _, sp := range specs {
		if strings.HasPrefix(sp.Name, "system.") {
			continue
		}
		out = append(out, TableMeta{Schema: dbName, Name: sp.Name})
	}
	return out, nil
}

func (d *MongoDriver) ListChildren(ctx context.Context, parent CatalogPath) ([]CatalogNode, error) {
	if parent.Catalog == "" {
		dbs, err := d.ListDatabases(ctx)
		if err != nil {
			return nil, err
		}
		nodes := make([]CatalogNode, 0, len(dbs))
		for _, dbName := range dbs {
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: dbName, Kind: NodeDatabase, Name: dbName},
				DisplayName: dbName,
				HasChildren: true,
			})
		}
		return nodes, nil
	}

	dbName := parent.Catalog
	specs, err := d.listCollectionSpecs(ctx, dbName)
	if err != nil {
		return nil, err
	}

	if parent.Kind == NodeFolder && parent.Name == "system" {
		var sysNodes []CatalogNode
		for _, sp := range specs {
			if !strings.HasPrefix(sp.Name, "system.") {
				continue
			}
			sysNodes = append(sysNodes, CatalogNode{
				Path:        CatalogPath{Catalog: dbName, Kind: NodeCollection, Name: sp.Name},
				ParentName:  "system",
				DisplayName: sp.Name,
				Badges:      []string{"System"},
				Actions:     []string{"query", "inspect"},
			})
		}
		return sysNodes, nil
	}

	// Detect GridFS pairs: <bucket>.files + <bucket>.chunks
	specNames := make(map[string]bool, len(specs))
	for _, sp := range specs {
		specNames[sp.Name] = true
	}
	gridBuckets := map[string]bool{}
	gridConsumed := map[string]bool{}
	for _, sp := range specs {
		if strings.HasSuffix(sp.Name, ".files") {
			b := strings.TrimSuffix(sp.Name, ".files")
			if specNames[b+".chunks"] {
				gridBuckets[b] = true
				gridConsumed[b+".files"] = true
				gridConsumed[b+".chunks"] = true
			}
		}
	}

	var nodes []CatalogNode
	var sysCount int

	var bucketNames []string
	for b := range gridBuckets {
		bucketNames = append(bucketNames, b)
	}
	sort.Strings(bucketNames)
	for _, b := range bucketNames {
		nodes = append(nodes, CatalogNode{
			Path:        CatalogPath{Catalog: dbName, Kind: NodeGridFS, Name: b + ".files"},
			DisplayName: b,
			Badges:      []string{"GridFS"},
			Actions:     []string{"query", "inspect"},
			Meta:        map[string]string{"collectionType": "gridfs", "files": b + ".files", "chunks": b + ".chunks"},
		})
	}

	for _, sp := range specs {
		if gridConsumed[sp.Name] {
			continue
		}
		if strings.HasPrefix(sp.Name, "system.") {
			sysCount++
			continue
		}
		var badges []string
		collType := "collection"
		if sp.TimeSeries {
			badges = append(badges, "TS")
			collType = "timeseries"
		}
		if sp.Capped {
			badges = append(badges, "Capped")
			if collType == "collection" {
				collType = "capped"
			}
		}
		if sp.Type == "view" {
			badges = append(badges, "View")
			collType = "view"
		}
		meta := map[string]string{
			"collectionType": collType,
			"hasValidator":   strconv.FormatBool(sp.HasValidator),
		}
		if sp.ValidationLevel != "" {
			meta["validationLevel"] = sp.ValidationLevel
		}
		nodes = append(nodes, CatalogNode{
			Path:        CatalogPath{Catalog: dbName, Kind: NodeCollection, Name: sp.Name},
			DisplayName: sp.Name,
			Badges:      badges,
			Actions:     []string{"query", "inspect", "schemaProfile", "explain"},
			Meta:        meta,
		})
	}

	if sysCount > 0 {
		nodes = append(nodes, CatalogNode{
			Path:          CatalogPath{Catalog: dbName, Kind: NodeFolder, Name: "system"},
			DisplayName:   i18n.T(ctx, "driver.mongo_sys_collections"),
			Badges:        []string{strconv.Itoa(sysCount)},
			HasChildren:   true,
			ChildrenCount: sysCount,
		})
	}
	return nodes, nil
}

func (d *MongoDriver) CatalogFingerprint(ctx context.Context, schema string) (CatalogFingerprint, error) {
	tables, err := d.ListTables(ctx, schema)
	if err != nil {
		return CatalogFingerprint{}, err
	}
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.Name
	}
	sort.Strings(names)
	h := sha256.Sum256([]byte(strings.Join(names, "\n")))
	return CatalogFingerprint{
		TableCount:  int64(len(names)),
		Fingerprint: hex.EncodeToString(h[:12]),
	}, nil
}

func (d *MongoDriver) DescribeTable(ctx context.Context, schema, table string) (*TableDetail, error) {
	dbName := schema
	if dbName == "" {
		dbName = d.profile.Database
	}
	if dbName == "" {
		dbName = "test"
	}
	db := d.client.Database(dbName)
	coll := db.Collection(table)

	det := &TableDetail{
		Schema:      dbName,
		Table:       table,
		Kind:        "collection",
		PrimaryKeys: []string{"_id"},
		UniqueKeys:  [][]string{},
		Columns:     []ColumnMeta{{Name: "_id", Type: "ObjectId", PrimaryKey: true, Nullable: false}},
		Indexes:     []IndexMeta{},
	}

	// Collection metadata via listCollections
	listCur, err := db.ListCollections(ctx, bson.D{{Key: "name", Value: table}})
	if err == nil {
		if listCur.Next(ctx) {
			var sp mongoCollectionSpec
			if listCur.Decode(&sp) == nil && sp.Type == "view" {
				det.Kind = "view"
			}
		}
		_ = listCur.Close(ctx)
	}

	// Estimated rows
	if cnt, err := coll.EstimatedDocumentCount(ctx); err == nil {
		det.EstimatedRow = cnt
	}

	// Indexes
	idxCur, err := coll.Indexes().List(ctx)
	if err == nil {
		defer idxCur.Close(ctx)
		for idxCur.Next(ctx) {
			var raw bson.Raw
			if idxCur.Decode(&raw) != nil {
				continue
			}
			name := ""
			if rv, err := raw.LookupErr("name"); err == nil {
				name = rv.StringValue()
			}
			unique := false
			if rv, err := raw.LookupErr("unique"); err == nil && rv.Type == bson.TypeBoolean {
				unique = rv.Boolean()
			}
			var keyCols []string
			if rv, err := raw.LookupErr("key"); err == nil && rv.Type == bson.TypeEmbeddedDocument {
				elems, _ := rv.Document().Elements()
				for _, el := range elems {
					keyCols = append(keyCols, el.Key())
				}
			}
			partial := ""
			if rv, err := raw.LookupErr("partialFilterExpression"); err == nil {
				if ej, merr := BSONValueToCanonicalEJSON(rv); merr == nil {
					partial = ej
				}
			}
			det.Indexes = append(det.Indexes, IndexMeta{
				Name:         name,
				Columns:      keyCols,
				Unique:       unique,
				PartialWhere: partial,
			})
			if unique && len(keyCols) > 0 && !(len(keyCols) == 1 && keyCols[0] == "_id") {
				det.UniqueKeys = append(det.UniqueKeys, keyCols)
			}
		}
	}

	// Quick 20-doc sample for autocomplete columns
	findCur, err := coll.Find(ctx, bson.D{}, options.Find().SetLimit(20))
	if err == nil {
		defer findCur.Close(ctx)
		seenCols := map[string]bool{"_id": true}
		typeMap := map[string]string{"_id": "ObjectId"}
		var order []string
		for findCur.Next(ctx) {
			var raw bson.Raw
			if findCur.Decode(&raw) != nil {
				continue
			}
			elems, _ := raw.Elements()
			for _, el := range elems {
				k := el.Key()
				env := BSONRawValueToEnvelope(el.Value())
				if !seenCols[k] {
					seenCols[k] = true
					order = append(order, k)
					typeMap[k] = env.Raw
				}
			}
		}
		for _, k := range order {
			det.Columns = append(det.Columns, ColumnMeta{
				Name:     k,
				Type:     typeMap[k],
				Nullable: true,
			})
		}
	}

	return det, nil
}

func (d *MongoDriver) AcquireConn(ctx context.Context, _ string) (*sql.Conn, int64, error) {
	return nil, 0, ErrNotSupported{
		Feature: FeatQueryTxManual,
		Reason:  i18n.T(ctx, "driver.mongo_no_sticky_pool"),
		Locale:  i18n.FromContext(ctx),
	}
}

func (d *MongoDriver) CancelQuery(_ context.Context, _ int64) error {
	return nil
}

// CancelOperationByComment looks up an active $currentOp matching command.comment and dispatches killOp.
func (d *MongoDriver) CancelOperationByComment(ctx context.Context, comment string) error {
	if comment == "" {
		return nil
	}
	cur, err := d.client.Database("admin").Aggregate(ctx, bson.A{
		bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: false}, {Key: "idleConnections", Value: false}}}},
		bson.D{{Key: "$match", Value: bson.D{{Key: "command.comment", Value: comment}}}},
		bson.D{{Key: "$project", Value: bson.D{{Key: "opid", Value: 1}}}},
	})
	if err != nil {
		return err
	}
	defer cur.Close(ctx)

	var firstErr error
	for cur.Next(ctx) {
		var raw bson.Raw
		if cur.Decode(&raw) != nil {
			continue
		}
		rv, err := raw.LookupErr("opid")
		if err != nil {
			continue
		}
		if kerr := d.killOpRawValue(ctx, rv); kerr != nil && firstErr == nil {
			firstErr = kerr
		}
	}
	return firstErr
}

// KillOp executes db.adminCommand({ killOp: 1, op: <opid> }), preserving integer or shard-prefixed string opids.
func (d *MongoDriver) KillOp(ctx context.Context, opID string) error {
	trimmed := strings.TrimSpace(opID)
	if trimmed == "" {
		return fmt.Errorf("%s", i18n.T(ctx, "driver.mongo_missing_opid"))
	}
	var opVal any = trimmed
	if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && !strings.Contains(trimmed, ":") {
		opVal = n
	}
	return d.client.Database("admin").RunCommand(ctx, bson.D{
		{Key: "killOp", Value: 1},
		{Key: "op", Value: opVal},
	}).Err()
}

func (d *MongoDriver) killOpRawValue(ctx context.Context, rv bson.RawValue) error {
	var opVal any
	switch rv.Type {
	case bson.TypeInt32:
		opVal = rv.Int32()
	case bson.TypeInt64:
		opVal = rv.Int64()
	case bson.TypeString:
		opVal = rv.StringValue()
	default:
		if err := rv.Unmarshal(&opVal); err != nil {
			return err
		}
	}
	return d.client.Database("admin").RunCommand(ctx, bson.D{
		{Key: "killOp", Value: 1},
		{Key: "op", Value: opVal},
	}).Err()
}

func (d *MongoDriver) KillConnection(ctx context.Context, backendID int64) error {
	return d.KillOp(ctx, strconv.FormatInt(backendID, 10))
}

func (d *MongoDriver) Close() error {
	var firstErr error
	if d.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		firstErr = d.client.Disconnect(ctx)
		cancel()
	}
	if d.tunnel != nil {
		if err := d.tunnel.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
