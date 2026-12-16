package dba

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	mongoWatchMaxBuffer   = 500
	mongoWatchMaxDuration = 30 * time.Minute
)

var mongoWatchIdleTimeout = 25 * time.Second

// MongoWatchRequest configures a real-time Change Streams session for one collection.
type MongoWatchRequest struct {
	ConnID           string   `json:"connId"`
	DB               string   `json:"db"`
	Collection       string   `json:"collection"`
	OpTypes          []string `json:"opTypes,omitempty"` // insert, update, replace, delete
	MatchFilterEJSON string   `json:"matchFilterEjson,omitempty"`
	FullDocument     string   `json:"fullDocument,omitempty"` // "updateLookup" | "default"
}

// MongoWatchEvent represents a single decoded Change Stream event stored in the bounded ring buffer.
type MongoWatchEvent struct {
	Seq               int64    `json:"seq"`
	TimestampMs       int64    `json:"timestampMs"`
	OpType            string   `json:"opType"`
	DocIDEJSON        string   `json:"docIdEjson,omitempty"`
	DocIDDisplay      string   `json:"docIdDisplay,omitempty"`
	Summary           string   `json:"summary"`
	UpdatedFields     []string `json:"updatedFields,omitempty"`
	RemovedFields     []string `json:"removedFields,omitempty"`
	UpdatedEJSON      string   `json:"updatedEjson,omitempty"`
	FullDocumentEJSON string   `json:"fullDocumentEjson,omitempty"`
	RawEventEJSON     string   `json:"rawEventEjson"`
	ClusterTime       string   `json:"clusterTime,omitempty"`
	ResumeToken       string   `json:"resumeToken,omitempty"`
}

// MongoWatchPollResult returns buffered events after a given sequence number plus stream lifecycle state.
type MongoWatchPollResult struct {
	WatchID string            `json:"watchId"`
	Status  string            `json:"status"` // "listening" | "stopped" | "paused_timeout" | "error"
	Error   string            `json:"error,omitempty"`
	Events  []MongoWatchEvent `json:"events"`
	NextSeq int64             `json:"nextSeq"`
}

// MongoWatchBroadcast wraps an event pushed to SSE/Wails subscribers.
type MongoWatchBroadcast struct {
	WatchID string           `json:"watchId"`
	Status  string           `json:"status"`
	Event   *MongoWatchEvent `json:"event,omitempty"`
	Error   string           `json:"error,omitempty"`
}

type mongoWatchSession struct {
	id         string
	req        MongoWatchRequest
	cancel     context.CancelFunc
	globalSeq  *atomic.Int64
	mu         sync.RWMutex
	status     string
	errMsg     string
	seq        int64
	buffer     []MongoWatchEvent
	subs       map[chan MongoWatchBroadcast]struct{}
	createdAt  time.Time
	lastPollAt time.Time
	stoppedAt  time.Time
}

// MongoWatchManager manages active MongoDB Change Stream sessions with bounded 500-event memory ring buffers.
type MongoWatchManager struct {
	mu        sync.RWMutex
	sessions  map[string]*mongoWatchSession
	globalSeq atomic.Int64
}

// NewMongoWatchManager initializes a watch session registry.
func NewMongoWatchManager() *MongoWatchManager {
	return &MongoWatchManager{
		sessions: make(map[string]*mongoWatchSession),
	}
}

// Start opens a MongoDB Change Stream on drv and streams events into a bounded ring buffer.
func (m *MongoWatchManager) Start(parentCtx context.Context, drv *driver.MongoDriver, req MongoWatchRequest) (string, error) {
	loc := i18n.FromContext(parentCtx)
	if drv == nil {
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_not_driver"))
	}
	collName := strings.TrimSpace(req.Collection)
	if collName == "" {
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_missing"))
	}
	dbName := strings.TrimSpace(req.DB)
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}

	pipeline, err := buildChangeStreamPipeline(req, loc)
	if err != nil {
		return "", err
	}

	csOpts := options.ChangeStream()
	if strings.EqualFold(strings.TrimSpace(req.FullDocument), "updateLookup") || strings.TrimSpace(req.FullDocument) == "" {
		csOpts.SetFullDocument(options.UpdateLookup)
	}

	initCtx, initCancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer initCancel()
	cs, err := drv.Client().Database(dbName).Collection(collName).Watch(initCtx, pipeline, csOpts)
	if err != nil {
		return "", err
	}
	streamCtx, cancel := context.WithTimeout(context.Background(), mongoWatchMaxDuration)

	now := time.Now()
	id := fmt.Sprintf("mwatch-%d", now.UnixNano())
	sess := &mongoWatchSession{
		id:         id,
		req:        req,
		cancel:     cancel,
		globalSeq:  &m.globalSeq,
		status:     "listening",
		buffer:     make([]MongoWatchEvent, 0, 64),
		subs:       make(map[chan MongoWatchBroadcast]struct{}),
		createdAt:  now,
		lastPollAt: now,
	}

	m.mu.Lock()
	for oldID, oldSess := range m.sessions {
		oldSess.mu.RLock()
		dead := oldSess.status != "listening" && !oldSess.stoppedAt.IsZero() && now.Sub(oldSess.stoppedAt) > 2*time.Minute
		oldSess.mu.RUnlock()
		if dead {
			delete(m.sessions, oldID)
		}
	}
	m.sessions[id] = sess
	m.mu.Unlock()

	go m.runSessionIdleWatchdog(streamCtx, sess)
	go runMongoWatchLoop(streamCtx, cs, sess)
	return id, nil
}

// Stop cancels a running Change Stream and removes it from the active session registry.
func (m *MongoWatchManager) Stop(watchID string) {
	m.mu.Lock()
	sess := m.sessions[watchID]
	delete(m.sessions, watchID)
	m.mu.Unlock()
	if sess == nil {
		return
	}
	sess.mu.Lock()
	if sess.status == "listening" {
		sess.status = "stopped"
		sess.stoppedAt = time.Now()
	}
	cancel := sess.cancel
	sess.broadcastLocked(MongoWatchBroadcast{WatchID: sess.id, Status: sess.status})
	for ch := range sess.subs {
		close(ch)
		delete(sess.subs, ch)
	}
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// CloseAll stops and cleans up every active watch session (called on service shutdown).
func (m *MongoWatchManager) CloseAll() {
	m.mu.Lock()
	list := make([]*mongoWatchSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.sessions = make(map[string]*mongoWatchSession)
	m.mu.Unlock()

	for _, s := range list {
		s.mu.Lock()
		if s.status == "listening" {
			s.status = "stopped"
		}
		cancel := s.cancel
		for ch := range s.subs {
			close(ch)
			delete(s.subs, ch)
		}
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

// Poll returns buffered events with Seq > afterSeq.
func (m *MongoWatchManager) Poll(watchID string, afterSeq int64) (MongoWatchPollResult, error) {
	m.mu.RLock()
	sess := m.sessions[watchID]
	m.mu.RUnlock()
	if sess == nil {
		return MongoWatchPollResult{WatchID: watchID, Status: "stopped", Events: []MongoWatchEvent{}}, nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.lastPollAt = time.Now()

	out := make([]MongoWatchEvent, 0, len(sess.buffer))
	for _, ev := range sess.buffer {
		if ev.Seq > afterSeq {
			out = append(out, ev)
		}
	}
	return MongoWatchPollResult{
		WatchID: sess.id,
		Status:  sess.status,
		Error:   sess.errMsg,
		Events:  out,
		NextSeq: sess.seq,
	}, nil
}

// Subscribe streams live events for SSE delivery.
func (m *MongoWatchManager) Subscribe(watchID string) (<-chan MongoWatchBroadcast, func(), error) {
	m.mu.RLock()
	sess := m.sessions[watchID]
	m.mu.RUnlock()
	if sess == nil {
		return nil, nil, fmt.Errorf("watch session %q not found", watchID)
	}
	ch := make(chan MongoWatchBroadcast, 64)
	sess.mu.Lock()
	sess.lastPollAt = time.Now()
	sess.subs[ch] = struct{}{}
	sess.mu.Unlock()
	unsub := func() {
		sess.mu.Lock()
		if _, ok := sess.subs[ch]; ok {
			delete(sess.subs, ch)
			close(ch)
		}
		sess.mu.Unlock()
	}
	return ch, unsub, nil
}

func (s *mongoWatchSession) appendEvent(ev MongoWatchEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.globalSeq != nil {
		s.seq = s.globalSeq.Add(1)
	} else {
		s.seq++
	}
	ev.Seq = s.seq
	if len(s.buffer) >= mongoWatchMaxBuffer {
		copy(s.buffer, s.buffer[1:])
		s.buffer[len(s.buffer)-1] = ev
	} else {
		s.buffer = append(s.buffer, ev)
	}
	evCopy := ev
	s.broadcastLocked(MongoWatchBroadcast{
		WatchID: s.id,
		Status:  s.status,
		Event:   &evCopy,
	})
}

func (s *mongoWatchSession) broadcastLocked(msg MongoWatchBroadcast) {
	for ch := range s.subs {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (m *MongoWatchManager) runSessionIdleWatchdog(ctx context.Context, sess *mongoWatchSession) {
	interval := 5 * time.Second
	if mongoWatchIdleTimeout > 0 && mongoWatchIdleTimeout/2 < interval {
		interval = mongoWatchIdleTimeout / 2
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if m.checkSessionIdleExpired(sess) {
				return
			}
		}
	}
}

func (m *MongoWatchManager) checkSessionIdleExpired(sess *mongoWatchSession) bool {
	if sess == nil || mongoWatchIdleTimeout <= 0 {
		return false
	}
	sess.mu.Lock()
	expired := sess.status == "listening" && len(sess.subs) == 0 && !sess.lastPollAt.IsZero() && time.Since(sess.lastPollAt) > mongoWatchIdleTimeout
	var cancel context.CancelFunc
	if expired {
		sess.status = "stopped"
		sess.stoppedAt = time.Now()
		cancel = sess.cancel
		sess.broadcastLocked(MongoWatchBroadcast{WatchID: sess.id, Status: sess.status})
	}
	sess.mu.Unlock()
	if expired {
		m.mu.Lock()
		delete(m.sessions, sess.id)
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return true
	}
	return false
}

func runMongoWatchLoop(ctx context.Context, cs *mongo.ChangeStream, sess *mongoWatchSession) {
	defer func() {
		_ = cs.Close(context.Background())
		if sess.cancel != nil {
			sess.cancel()
		}
	}()

	for cs.Next(ctx) {
		ev := decodeChangeStreamEvent(cs.Current)
		sess.appendEvent(ev)
	}

	err := cs.Err()
	sess.mu.Lock()
	if sess.status == "listening" {
		sess.stoppedAt = time.Now()
		if ctx.Err() == context.DeadlineExceeded {
			sess.status = "paused_timeout"
		} else if err != nil && ctx.Err() == nil {
			sess.status = "error"
			sess.errMsg = err.Error()
		} else {
			sess.status = "stopped"
		}
		sess.broadcastLocked(MongoWatchBroadcast{
			WatchID: sess.id,
			Status:  sess.status,
			Error:   sess.errMsg,
		})
	}
	sess.mu.Unlock()
}

func buildChangeStreamPipeline(req MongoWatchRequest, loc i18n.Locale) (bson.A, error) {
	pipeline := bson.A{}
	var ops []string
	for _, op := range req.OpTypes {
		trimmed := strings.TrimSpace(op)
		if trimmed != "" {
			ops = append(ops, trimmed)
		}
	}
	if len(ops) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: bson.D{{Key: "operationType", Value: bson.D{{Key: "$in", Value: ops}}}}}})
	}
	if rawMatch := strings.TrimSpace(req.MatchFilterEJSON); rawMatch != "" && rawMatch != "{}" {
		var mDoc bson.D
		if err := bson.UnmarshalExtJSON([]byte(rawMatch), false, &mDoc); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_watch_bad_match"), err)
		}
		if len(mDoc) > 0 {
			pipeline = append(pipeline, bson.D{{Key: "$match", Value: qualifyChangeStreamMatchDoc(mDoc)}})
		}
	}
	return pipeline, nil
}

var changeStreamEnvelopeRoots = map[string]bool{
	"_id":                      true,
	"operationType":            true,
	"ns":                       true,
	"documentKey":              true,
	"fullDocument":             true,
	"fullDocumentBeforeChange": true,
	"updateDescription":        true,
	"clusterTime":              true,
	"wallTime":                 true,
	"txnNumber":                true,
	"lsid":                     true,
	"to":                       true,
	"splitEvent":               true,
}

func isChangeStreamEnvelopeField(k string) bool {
	if changeStreamEnvelopeRoots[k] {
		return true
	}
	if dot := strings.IndexByte(k, '.'); dot > 0 {
		return changeStreamEnvelopeRoots[k[:dot]]
	}
	return false
}

func qualifyChangeStreamMatchDoc(doc bson.D) bson.D {
	qualified := make(bson.D, 0, len(doc))
	for _, el := range doc {
		k := el.Key
		if k == "$and" || k == "$or" || k == "$nor" {
			if arr, ok := el.Value.(bson.A); ok {
				nextArr := make(bson.A, 0, len(arr))
				for _, item := range arr {
					if subDoc, ok := item.(bson.D); ok {
						nextArr = append(nextArr, qualifyChangeStreamMatchDoc(subDoc))
					} else {
						nextArr = append(nextArr, item)
					}
				}
				qualified = append(qualified, bson.E{Key: k, Value: nextArr})
				continue
			}
		}
		if !strings.HasPrefix(k, "$") && !isChangeStreamEnvelopeField(k) {
			k = "fullDocument." + k
		}
		qualified = append(qualified, bson.E{Key: k, Value: el.Value})
	}
	return qualified
}

func decodeChangeStreamEvent(raw bson.Raw) MongoWatchEvent {
	ev := MongoWatchEvent{
		TimestampMs: time.Now().UnixMilli(),
	}
	if ej, err := driver.BSONRawToCanonicalEJSON(raw); err == nil {
		ev.RawEventEJSON = ej
	}
	if op, ok := raw.Lookup("operationType").StringValueOK(); ok {
		ev.OpType = op
	}
	if ctRV, err := raw.LookupErr("clusterTime"); err == nil && ctRV.Type == bson.TypeTimestamp {
		t, inc := ctRV.Timestamp()
		ev.TimestampMs = int64(t) * 1000
		ev.ClusterTime = fmt.Sprintf("T(%d, %d)", t, inc)
	}
	if wtRV, err := raw.LookupErr("wallTime"); err == nil && wtRV.Type == bson.TypeDateTime {
		ev.TimestampMs = wtRV.DateTime()
	}
	if idRV, err := raw.LookupErr("_id"); err == nil {
		if lit, err := driver.BSONValueToCanonicalEJSON(idRV); err == nil {
			if len(lit) > 36 {
				ev.ResumeToken = lit[:33] + "..."
			} else {
				ev.ResumeToken = lit
			}
		}
	}
	if dkRV, err := raw.LookupErr("documentKey"); err == nil && dkRV.Type == bson.TypeEmbeddedDocument {
		if idVal, err := dkRV.Document().LookupErr("_id"); err == nil {
			if ej, err := driver.BSONValueToCanonicalEJSON(idVal); err == nil {
				ev.DocIDEJSON = ej
			}
			if lit, _, err := driver.BSONRawValueToShellLiteral(idVal); err == nil {
				ev.DocIDDisplay = lit
			}
		}
	}
	if fdRV, err := raw.LookupErr("fullDocument"); err == nil && fdRV.Type == bson.TypeEmbeddedDocument {
		if ej, err := driver.BSONRawToCanonicalEJSON(fdRV.Document()); err == nil {
			ev.FullDocumentEJSON = ej
		}
	}
	if udRV, err := raw.LookupErr("updateDescription"); err == nil && udRV.Type == bson.TypeEmbeddedDocument {
		udDoc := udRV.Document()
		if ufRV, err := udDoc.LookupErr("updatedFields"); err == nil && ufRV.Type == bson.TypeEmbeddedDocument {
			if ej, err := driver.BSONRawToCanonicalEJSON(ufRV.Document()); err == nil {
				ev.UpdatedEJSON = ej
			}
			elems, _ := ufRV.Document().Elements()
			for _, el := range elems {
				ev.UpdatedFields = append(ev.UpdatedFields, el.Key())
			}
			sort.Strings(ev.UpdatedFields)
		}
		if rfRV, err := udDoc.LookupErr("removedFields"); err == nil && rfRV.Type == bson.TypeArray {
			vals, _ := rfRV.Array().Values()
			for _, v := range vals {
				if s, ok := v.StringValueOK(); ok {
					ev.RemovedFields = append(ev.RemovedFields, s)
				}
			}
			sort.Strings(ev.RemovedFields)
		}
	}

	switch ev.OpType {
	case "update":
		var parts []string
		if len(ev.UpdatedFields) > 0 {
			parts = append(parts, "updated: "+strings.Join(ev.UpdatedFields, ", "))
		}
		if len(ev.RemovedFields) > 0 {
			parts = append(parts, "-"+strings.Join(ev.RemovedFields, ", -"))
		}
		if len(parts) > 0 {
			ev.Summary = strings.Join(parts, " · ")
		} else {
			ev.Summary = "document updated"
		}
	case "insert":
		if ev.FullDocumentEJSON != "" {
			if fdRV, err := raw.LookupErr("fullDocument"); err == nil && fdRV.Type == bson.TypeEmbeddedDocument {
				elems, _ := fdRV.Document().Elements()
				ev.Summary = fmt.Sprintf("inserted document (%d fields)", len(elems))
			}
		}
		if ev.Summary == "" {
			ev.Summary = "inserted document"
		}
	case "replace":
		if fdRV, err := raw.LookupErr("fullDocument"); err == nil && fdRV.Type == bson.TypeEmbeddedDocument {
			elems, _ := fdRV.Document().Elements()
			ev.Summary = fmt.Sprintf("fullDocument replaced (%d fields)", len(elems))
		} else {
			ev.Summary = "fullDocument replaced"
		}
	case "delete":
		ev.Summary = "document deleted"
	default:
		ev.Summary = ev.OpType
	}
	return ev
}
