package driver

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	defaultIdleTxTimeout      = 30 * time.Minute
	defaultIdleSubPoolTimeout = 15 * time.Minute
)

// Open creates a DBDriver for the requested dialect.
func Open(profile ConnectionProfile, secrets Secrets) (DBDriver, error) {
	return OpenWithOptions(profile, secrets, "")
}

// OpenWithOptions creates a DBDriver while enforcing server-mode SQLite allowedRoot if provided.
func OpenWithOptions(profile ConnectionProfile, secrets Secrets, allowedSQLiteRoot string) (DBDriver, error) {
	return OpenWithOptionsAndLocale(profile, secrets, allowedSQLiteRoot, i18n.LocaleEN)
}

// OpenWithOptionsAndLocale creates a DBDriver with allowedRoot enforcement and error messages formatted in loc.
func OpenWithOptionsAndLocale(profile ConnectionProfile, secrets Secrets, allowedSQLiteRoot string, loc i18n.Locale) (DBDriver, error) {
	switch profile.Dialect {
	case DialectMySQL, DialectMariaDB:
		return OpenMySQL(profile, secrets)
	case DialectPostgres:
		return OpenPostgres(profile, secrets)
	case DialectSQLite:
		return OpenSQLiteTargetWithRootAndLocale(profile, allowedSQLiteRoot, loc)
	case DialectMongoDB:
		return OpenMongoWithLocale(profile, secrets, loc)
	case DialectRedis:
		return OpenRedisWithLocale(profile, secrets, loc)
	default:
		return nil, fmt.Errorf("unsupported dialect: %q", profile.Dialect)
	}
}

// TestConnectionResultDetail bundles test-connection metadata including SQLite WAL inspection & capabilities.
type TestConnectionResultDetail struct {
	ServerVersion     string
	Databases         []string
	EffectiveDatabase string
	WalWarning        bool
	WalBytes          int64
	Capabilities      *CapabilityManifest
}

// TestConnection opens a short-lived driver, pings it, retrieves databases, and closes cleanly.
func TestConnection(ctx context.Context, profile ConnectionProfile, secrets Secrets) (serverVersion string, databases []string, err error) {
	det, err := TestConnectionDetailed(ctx, profile, secrets, "")
	if err != nil {
		return "", nil, err
	}
	return det.ServerVersion, det.Databases, nil
}

func postgresFallbackCandidates(profile ConnectionProfile, tried string) []string {
	raw := []string{"postgres", strings.TrimSpace(profile.User), "template1"}
	seen := map[string]bool{tried: true}
	var out []string
	for _, c := range raw {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	return out
}

// TestConnectionDetailed runs connectivity verification plus SQLite WAL pre-open warning checks.
func TestConnectionDetailed(ctx context.Context, profile ConnectionProfile, secrets Secrets, allowedSQLiteRoot string) (*TestConnectionResultDetail, error) {
	loc := i18n.FromContext(ctx)
	drv, err := OpenWithOptionsAndLocale(profile, secrets, allowedSQLiteRoot, loc)
	if err != nil {
		return nil, err
	}
	defer func() {
		if drv != nil {
			_ = drv.Close()
		}
	}()

	ver, err := drv.Ping(ctx)
	if err != nil && profile.Dialect == DialectPostgres && isPGInvalidCatalogErr(err) {
		rawDB := strings.TrimSpace(profile.Database)
		if rawDB == "" || rawDB == "public" {
			_ = drv.Close()
			drv = nil
			tried := DefaultPostgresDatabase(profile)
			for _, cand := range postgresFallbackCandidates(profile, tried) {
				tryProf := profile
				tryProf.Database = cand
				candDrv, oerr := OpenWithOptionsAndLocale(tryProf, secrets, allowedSQLiteRoot, loc)
				if oerr != nil {
					continue
				}
				candVer, perr := candDrv.Ping(ctx)
				if perr == nil {
					drv = candDrv
					ver = candVer
					err = nil
					break
				}
				_ = candDrv.Close()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	res := &TestConnectionResultDetail{
		ServerVersion:     ver,
		EffectiveDatabase: drv.Profile().Database,
	}
	if profile.Dialect == DialectPostgres {
		res.EffectiveDatabase = DefaultPostgresDatabase(drv.Profile())
	} else if profile.Dialect == DialectRedis {
		dbName, _ := ResolveRedisDBScope(profile.Database, drv.Profile())
		res.EffectiveDatabase = dbName
	}
	if sd, ok := drv.(*sqliteTargetDriver); ok {
		wal := sd.WALInspection()
		cfg := profile.NormalizedSQLiteConfig()
		if wal.HasUnmergedWAL && cfg.Mode == "immutable" && !cfg.CopyTempWAL {
			res.WalWarning = true
			res.WalBytes = wal.WalBytes
		}
	}
	dbs, err := drv.ListDatabases(ctx)
	if err == nil {
		res.Databases = dbs
	}
	if caps, err := drv.Capabilities(ctx); err == nil {
		res.Capabilities = &caps
	}
	return res, nil
}

// TxStatus summarizes the active manual transaction state for a UI tab.
type TxStatus struct {
	Active    bool   `json:"active"`
	ConnID    string `json:"connId,omitempty"`
	Schema    string `json:"schema,omitempty"`
	BackendID int64  `json:"backendId,omitempty"`
	StartedAt int64  `json:"startedAt,omitempty"`
}

// TabSession binds one physical connection to a UI query tab for manual transactions.
type TabSession struct {
	mu         sync.Mutex
	ConnID     string
	Schema     string
	Driver     DBDriver
	Conn       *sql.Conn
	BackendID  int64
	InTx       bool
	StartedAt  time.Time
	LastUsedAt time.Time
}

// WithLock serializes access to the sticky session connection and bumps LastUsedAt.
func (s *TabSession) WithLock(fn func(conn *sql.Conn, backendID int64) error) error {
	return s.WithLockContext(context.Background(), fn)
}

// WithLockContext serializes access to the sticky session connection and localizes session errors using ctx.
func (s *TabSession) WithLockContext(ctx context.Context, fn func(conn *sql.Conn, backendID int64) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.InTx || s.Conn == nil {
		return fmt.Errorf("%s", i18n.T(ctx, "driver.manual_tx_closed"))
	}
	s.LastUsedAt = time.Now()
	return fn(s.Conn, s.BackendID)
}

// Manager caches open DBDriver pools and per-Tab sticky transaction sessions.
type Manager struct {
	mu                sync.RWMutex
	allowedSQLiteRoot string
	drivers           map[string]DBDriver
	poolLastUsed      map[string]time.Time
	primaryPoolKey    map[string]string
	tunnels           map[string]*SSHTunnel
	sessions          map[string]*TabSession // keyed by tabId
	stopCh            chan struct{}
	stopOnce          sync.Once
}

func driverPoolKey(connID string, dialect Dialect, dbName string) string {
	if dialect == DialectPostgres || dialect == DialectRedis {
		db := strings.TrimSpace(dbName)
		if db != "" {
			return connID + "\x00" + db
		}
	}
	return connID
}

// SetAllowedSQLiteRoot configures a directory whitelist for target SQLite paths (used in headless server mode).
func (m *Manager) SetAllowedSQLiteRoot(root string) {
	m.mu.Lock()
	m.allowedSQLiteRoot = root
	m.mu.Unlock()
}

// AllowedSQLiteRoot returns the configured SQLite directory whitelist (empty if unrestricted desktop mode).
func (m *Manager) AllowedSQLiteRoot() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.allowedSQLiteRoot
}

func NewManager() *Manager {
	m := &Manager{
		drivers:        map[string]DBDriver{},
		poolLastUsed:   map[string]time.Time{},
		primaryPoolKey: map[string]string{},
		tunnels:        map[string]*SSHTunnel{},
		sessions:       map[string]*TabSession{},
		stopCh:         make(chan struct{}),
	}
	go m.reapIdleLoop()
	return m
}

func (m *Manager) reapIdleLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.reapIdleSessions(defaultIdleTxTimeout)
		}
	}
}

func (m *Manager) reapIdleSessions(maxIdle time.Duration) {
	now := time.Now()
	var expired []*TabSession
	var stalePools []DBDriver
	m.mu.Lock()
	for tabID, sess := range m.sessions {
		sess.mu.Lock()
		idle := now.Sub(sess.LastUsedAt)
		inTx := sess.InTx
		sess.mu.Unlock()
		if !inTx || idle > maxIdle {
			expired = append(expired, sess)
			delete(m.sessions, tabID)
		}
	}

	activeDrivers := make(map[DBDriver]bool, len(m.sessions))
	for _, sess := range m.sessions {
		if sess.Driver != nil {
			activeDrivers[sess.Driver] = true
		}
	}
	for key, drv := range m.drivers {
		if !strings.Contains(key, "\x00") {
			continue
		}
		connID, _, _ := strings.Cut(key, "\x00")
		if m.primaryPoolKey[connID] == key || activeDrivers[drv] {
			continue
		}
		if last, ok := m.poolLastUsed[key]; ok && now.Sub(last) > defaultIdleSubPoolTimeout {
			stalePools = append(stalePools, drv)
			delete(m.drivers, key)
			delete(m.poolLastUsed, key)
		}
	}
	m.mu.Unlock()

	for _, sess := range expired {
		_ = m.releaseSession(sess, true)
	}
	for _, drv := range stalePools {
		_ = drv.Close()
	}
}

func (m *Manager) getOrOpenSharedTunnel(profile ConnectionProfile, secrets Secrets) (*SSHTunnel, error) {
	if !profile.SSH.Enabled {
		return nil, nil
	}
	m.mu.RLock()
	existing := m.tunnels[profile.ID]
	m.mu.RUnlock()
	if existing != nil {
		return existing, nil
	}
	tunnel, err := OpenSSHTunnel(profile.SSH, secrets)
	if err != nil {
		return nil, err
	}
	if tunnel == nil {
		return nil, nil
	}
	m.mu.Lock()
	if cur := m.tunnels[profile.ID]; cur != nil {
		m.mu.Unlock()
		_ = tunnel.Close()
		return cur, nil
	}
	m.tunnels[profile.ID] = tunnel
	m.mu.Unlock()
	return tunnel, nil
}

// GetOrOpen returns a cached DBDriver or opens a fresh one for profile.
func (m *Manager) GetOrOpen(profile ConnectionProfile, secrets Secrets) (DBDriver, error) {
	return m.GetOrOpenWithLocale(profile, secrets, i18n.LocaleEN)
}

// GetOrOpenWithLocale returns a cached DBDriver or opens a fresh one while formatting setup errors in loc.
func (m *Manager) GetOrOpenWithLocale(profile ConnectionProfile, secrets Secrets, loc i18n.Locale) (DBDriver, error) {
	return m.GetOrOpenForDatabaseWithLocale(profile, secrets, "", loc)
}

// GetOrOpenForDatabase returns a cached DBDriver for (profile.ID, targetDB) or opens a fresh pool.
// For PostgreSQL, each target database gets its own lazy *sql.DB sub-pool sharing one SSH tunnel per connID.
func (m *Manager) GetOrOpenForDatabase(profile ConnectionProfile, secrets Secrets, targetDB string) (DBDriver, error) {
	return m.GetOrOpenForDatabaseWithLocale(profile, secrets, targetDB, i18n.LocaleEN)
}

// GetOrOpenForDatabaseWithLocale returns a cached DBDriver or opens a fresh pool with setup errors formatted in loc.
func (m *Manager) GetOrOpenForDatabaseWithLocale(profile ConnectionProfile, secrets Secrets, targetDB string, loc i18n.Locale) (DBDriver, error) {
	if profile.Dialect == DialectRedis {
		cfg, err := profile.NormalizedRedisConfigWithLocale(loc)
		if err != nil {
			return nil, err
		}
		if cfg.Mode == "cluster" {
			targetDB = "db0"
		}
		dbName, dbIdx := ResolveRedisDBScope(targetDB, profile)
		defaultName, _ := ResolveRedisDBScope("", profile)
		key := driverPoolKey(profile.ID, DialectRedis, dbName)
		isSubPool := strings.TrimSpace(targetDB) != "" && dbName != defaultName

		m.mu.Lock()
		if strings.TrimSpace(targetDB) == "" {
			if pk := m.primaryPoolKey[profile.ID]; pk != "" {
				if drv, ok := m.drivers[pk]; ok {
					m.poolLastUsed[pk] = time.Now()
					m.mu.Unlock()
					return drv, nil
				}
			}
		}
		if drv, ok := m.drivers[key]; ok {
			m.poolLastUsed[key] = time.Now()
			m.mu.Unlock()
			return drv, nil
		}
		m.mu.Unlock()

		sharedTunnel, err := m.getOrOpenSharedTunnel(profile, secrets)
		if err != nil {
			return nil, err
		}
		effProf := profile
		effProf.Database = dbName
		effCfg := cfg
		effCfg.DB = dbIdx
		effProf.Redis = &effCfg

		drv, err := OpenRedisWithOptions(effProf, secrets, sharedTunnel, loc)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		if existing, ok := m.drivers[key]; ok {
			m.poolLastUsed[key] = time.Now()
			m.mu.Unlock()
			_ = drv.Close()
			return existing, nil
		}
		m.drivers[key] = drv
		m.poolLastUsed[key] = time.Now()
		if !isSubPool {
			m.primaryPoolKey[profile.ID] = key
		}
		m.mu.Unlock()
		return drv, nil
	}

	if profile.Dialect != DialectPostgres {
		m.mu.Lock()
		if drv, ok := m.drivers[profile.ID]; ok {
			m.poolLastUsed[profile.ID] = time.Now()
			m.mu.Unlock()
			return drv, nil
		}
		allowedRoot := m.allowedSQLiteRoot
		m.mu.Unlock()

		drv, err := OpenWithOptionsAndLocale(profile, secrets, allowedRoot, loc)
		if err != nil {
			return nil, err
		}

		m.mu.Lock()
		if existing, ok := m.drivers[profile.ID]; ok {
			m.poolLastUsed[profile.ID] = time.Now()
			m.mu.Unlock()
			_ = drv.Close()
			return existing, nil
		}
		m.drivers[profile.ID] = drv
		m.poolLastUsed[profile.ID] = time.Now()
		m.mu.Unlock()
		return drv, nil
	}

	defaultDB := DefaultPostgresDatabase(profile)
	reqDB := strings.TrimSpace(targetDB)
	dbName := reqDB
	if dbName == "" {
		dbName = defaultDB
	}
	key := driverPoolKey(profile.ID, DialectPostgres, dbName)

	m.mu.Lock()
	if reqDB == "" {
		if pk := m.primaryPoolKey[profile.ID]; pk != "" {
			if drv, ok := m.drivers[pk]; ok {
				m.poolLastUsed[pk] = time.Now()
				m.mu.Unlock()
				return drv, nil
			}
		}
	}
	if drv, ok := m.drivers[key]; ok {
		m.poolLastUsed[key] = time.Now()
		m.mu.Unlock()
		return drv, nil
	}
	m.mu.Unlock()

	sharedTunnel, err := m.getOrOpenSharedTunnel(profile, secrets)
	if err != nil {
		return nil, err
	}

	isSubPool := reqDB != "" && reqDB != defaultDB
	effProfile := profile
	effProfile.Database = dbName
	drv, err := OpenPostgresWithOptions(effProfile, secrets, sharedTunnel, isSubPool)
	if err != nil {
		return nil, err
	}

	rawConfigured := strings.TrimSpace(profile.Database)
	if reqDB == "" && (rawConfigured == "" || rawConfigured == "public") {
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, perr := drv.Ping(pctx)
		cancel()
		if perr != nil && isPGInvalidCatalogErr(perr) {
			for _, cand := range postgresFallbackCandidates(profile, dbName) {
				tryProf := profile
				tryProf.Database = cand
				candDrv, oerr := OpenPostgresWithOptions(tryProf, secrets, sharedTunnel, false)
				if oerr != nil {
					continue
				}
				cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, cperr := candDrv.Ping(cctx)
				ccancel()
				if cperr == nil {
					_ = drv.Close()
					drv = candDrv
					dbName = cand
					key = driverPoolKey(profile.ID, DialectPostgres, dbName)
					break
				}
				_ = candDrv.Close()
			}
		}
	}

	m.mu.Lock()
	if existing, ok := m.drivers[key]; ok {
		m.poolLastUsed[key] = time.Now()
		m.mu.Unlock()
		_ = drv.Close()
		return existing, nil
	}
	m.drivers[key] = drv
	m.poolLastUsed[key] = time.Now()
	if !isSubPool {
		m.primaryPoolKey[profile.ID] = key
	}
	m.mu.Unlock()
	return drv, nil
}

// GetExisting returns a cached driver if already open.
func (m *Manager) GetExisting(connID string) DBDriver {
	m.mu.Lock()
	defer m.mu.Unlock()
	if drv, ok := m.drivers[connID]; ok {
		m.poolLastUsed[connID] = time.Now()
		return drv
	}
	if pk := m.primaryPoolKey[connID]; pk != "" {
		if drv, ok := m.drivers[pk]; ok {
			m.poolLastUsed[pk] = time.Now()
			return drv
		}
	}
	prefix := connID + "\x00"
	for k, drv := range m.drivers {
		if strings.HasPrefix(k, prefix) {
			m.poolLastUsed[k] = time.Now()
			return drv
		}
	}
	return nil
}

// GetExistingForDatabase returns a cached driver for (connID, targetDB) if already open.
func (m *Manager) GetExistingForDatabase(connID string, dialect Dialect, targetDB string) DBDriver {
	if dialect == DialectRedis {
		dbName := strings.TrimSpace(targetDB)
		if dbName == "" {
			return m.GetExisting(connID)
		}
		normDB, _ := ResolveRedisDBScope(dbName, ConnectionProfile{Database: dbName})
		key := driverPoolKey(connID, DialectRedis, normDB)
		m.mu.Lock()
		defer m.mu.Unlock()
		if drv, ok := m.drivers[key]; ok {
			m.poolLastUsed[key] = time.Now()
			return drv
		}
		return nil
	}
	if dialect != DialectPostgres {
		m.mu.Lock()
		defer m.mu.Unlock()
		if drv, ok := m.drivers[connID]; ok {
			m.poolLastUsed[connID] = time.Now()
			return drv
		}
		return nil
	}
	dbName := strings.TrimSpace(targetDB)
	if dbName == "" {
		return m.GetExisting(connID)
	}
	key := driverPoolKey(connID, DialectPostgres, dbName)
	m.mu.Lock()
	defer m.mu.Unlock()
	if drv, ok := m.drivers[key]; ok {
		m.poolLastUsed[key] = time.Now()
		return drv
	}
	return nil
}

// CloseConnection closes any open driver(s), shared SSH tunnel, and rolls back/releases tab sessions belonging to connID.
func (m *Manager) CloseConnection(connID string) {
	m.mu.Lock()
	var toClose []*TabSession
	for tabID, sess := range m.sessions {
		if sess.ConnID == connID {
			toClose = append(toClose, sess)
			delete(m.sessions, tabID)
		}
	}
	var drvs []DBDriver
	prefix := connID + "\x00"
	for k, d := range m.drivers {
		if k == connID || strings.HasPrefix(k, prefix) {
			drvs = append(drvs, d)
			delete(m.drivers, k)
			delete(m.poolLastUsed, k)
		}
	}
	delete(m.primaryPoolKey, connID)
	tunnel := m.tunnels[connID]
	delete(m.tunnels, connID)
	m.mu.Unlock()

	for _, sess := range toClose {
		_ = m.releaseSession(sess, true)
	}
	for _, drv := range drvs {
		_ = drv.Close()
	}
	if tunnel != nil {
		_ = tunnel.Close()
	}
}

// EnsureTabTx starts a sticky manual transaction for tabId if not already active.
func (m *Manager) EnsureTabTx(ctx context.Context, tabID string, drv DBDriver, schema string) (*TabSession, error) {
	m.mu.Lock()
	sess, ok := m.sessions[tabID]
	if ok && sess.Driver == drv && sess.ConnID == drv.Profile().ID && sess.Schema == schema && sess.InTx {
		m.mu.Unlock()
		return sess, nil
	}
	if ok {
		delete(m.sessions, tabID)
	}
	m.mu.Unlock()

	if ok {
		_ = m.releaseSession(sess, true)
	}

	conn, bid, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	now := time.Now()
	ns := &TabSession{
		ConnID:     drv.Profile().ID,
		Schema:     schema,
		Driver:     drv,
		Conn:       conn,
		BackendID:  bid,
		InTx:       true,
		StartedAt:  now,
		LastUsedAt: now,
	}
	m.mu.Lock()
	m.sessions[tabID] = ns
	m.mu.Unlock()
	return ns, nil
}

// ActiveTabSession returns the sticky session for tabId if one is open in a manual tx.
func (m *Manager) ActiveTabSession(tabID string) *TabSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[tabID]
}

// TabTxStatus returns serializable transaction metadata for the UI toolbar.
func (m *Manager) TabTxStatus(tabID string) TxStatus {
	m.mu.RLock()
	sess := m.sessions[tabID]
	m.mu.RUnlock()
	if sess == nil || !sess.InTx {
		return TxStatus{Active: false}
	}
	return TxStatus{
		Active:    true,
		ConnID:    sess.ConnID,
		Schema:    sess.Schema,
		BackendID: sess.BackendID,
		StartedAt: sess.StartedAt.UnixMilli(),
	}
}

// CommitTab commits and releases the active manual transaction on tabID.
// For PostgreSQL, checks underlying pgconn TxStatus first so an aborted transaction returns an error instead of silently rolling back as OK.
func (m *Manager) CommitTab(ctx context.Context, tabID string) error {
	m.mu.Lock()
	sess := m.sessions[tabID]
	delete(m.sessions, tabID)
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	var err error
	if sess.InTx && sess.Conn != nil {
		if sess.Driver != nil && sess.Driver.Dialect() == DialectPostgres {
			var aborted bool
			_ = sess.Conn.Raw(func(dc any) error {
				if sc, ok := dc.(*stdlib.Conn); ok && sc.Conn() != nil && sc.Conn().PgConn() != nil {
					aborted = sc.Conn().PgConn().TxStatus() == 'E'
				}
				return nil
			})
			if aborted {
				_, _ = sess.Conn.ExecContext(ctx, "ROLLBACK")
				sess.InTx = false
				_ = sess.Conn.Close()
				return fmt.Errorf("%s", i18n.T(ctx, "driver.pg_tx_aborted_rollback"))
			}
		}
		_, err = sess.Conn.ExecContext(ctx, "COMMIT")
		sess.InTx = false
	}
	if sess.Conn != nil {
		_ = sess.Conn.Close()
	}
	return err
}

// RollbackTab rolls back and releases the active manual transaction on tabID.
func (m *Manager) RollbackTab(ctx context.Context, tabID string) error {
	m.mu.Lock()
	sess := m.sessions[tabID]
	delete(m.sessions, tabID)
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	return m.releaseSession(sess, true)
}

func (m *Manager) releaseSession(sess *TabSession, rollback bool) error {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	var err error
	if rollback && sess.InTx && sess.Conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = sess.Conn.ExecContext(ctx, "ROLLBACK")
		cancel()
		sess.InTx = false
	}
	if sess.Conn != nil {
		_ = sess.Conn.Close()
	}
	return err
}

// CloseAll shuts down all open sessions, background reaper, SSH tunnels, and database drivers.
func (m *Manager) CloseAll() {
	m.stopOnce.Do(func() { close(m.stopCh) })

	m.mu.Lock()
	sessions := m.sessions
	drivers := m.drivers
	tunnels := m.tunnels
	m.sessions = map[string]*TabSession{}
	m.drivers = map[string]DBDriver{}
	m.poolLastUsed = map[string]time.Time{}
	m.primaryPoolKey = map[string]string{}
	m.tunnels = map[string]*SSHTunnel{}
	m.mu.Unlock()

	for _, s := range sessions {
		_ = m.releaseSession(s, true)
	}
	for _, d := range drivers {
		_ = d.Close()
	}
	for _, t := range tunnels {
		if t != nil {
			_ = t.Close()
		}
	}
}
