package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/frontend"
	"github.com/haloka/TableFold/internal/app"
	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/dba"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/mongoql"
	"github.com/haloka/TableFold/internal/monitor"
	"github.com/haloka/TableFold/internal/redisql"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/haloka/TableFold/internal/store"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address for headless web/bastion mode")
	tokenFlag := flag.String("token", os.Getenv("TABLEFOLD_AUTH_TOKEN"), "Auth token required for API requests (env: TABLEFOLD_AUTH_TOKEN)")
	flag.Parse()

	authToken := strings.TrimSpace(*tokenFlag)
	if !isLoopbackListen(*addr) && authToken == "" {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			log.Fatalf("generate auth token: %v", err)
		}
		authToken = hex.EncodeToString(buf)
		log.Printf("SECURITY: non-loopback listen detected; generated auth token: %s (set TABLEFOLD_AUTH_TOKEN or -token to customize)", authToken)
	}

	svc, err := app.NewTableFoldService("server", "0.1.0")
	if err != nil {
		log.Fatalf("init TableFold server: %v", err)
	}
	defer svc.Close()

	handler := buildServerHandler(svc, authToken)
	log.Printf("TableFold headless server listening on %s", *addr)
	if err := http.ListenAndServe(*addr, handler); err != nil {
		log.Fatal(err)
	}
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func requestAuditCtx(r *http.Request) context.Context {
	addr := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
		addr = host
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if ip := net.ParseIP(addr); ip != nil && ip.IsLoopback() {
			addr = strings.TrimSpace(strings.Split(xff, ",")[0])
		}
	}
	if addr == "" {
		addr = "http"
	}
	return audit.WithClientAddr(r.Context(), addr)
}

func buildServerHandler(svc *app.TableFoldService, authToken string) http.Handler {
	mux := http.NewServeMux()

	// Auth login (public under CSRF guard)
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if authToken != "" && !tokensEqual(strings.TrimSpace(body.Token), authToken) {
			writeError(w, http.StatusUnauthorized, "invalid access token")
			return
		}
		if authToken != "" {
			setAuthCookie(w, r, authToken)
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// App info & locale
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, svc.AppInfo())
	})
	mux.HandleFunc("GET /api/locale", func(w http.ResponseWriter, r *http.Request) {
		loc := i18n.FromContext(r.Context(), svc.DefaultLocale())
		writeJSON(w, http.StatusOK, map[string]string{"locale": string(loc)})
	})
	mux.HandleFunc("POST /api/locale", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Locale string `json:"locale"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		effective := svc.SetLocale(body.Locale)
		writeJSON(w, http.StatusOK, map[string]string{"locale": effective})
	})

	// Connections
	mux.HandleFunc("GET /api/connections", func(w http.ResponseWriter, r *http.Request) {
		list, err := svc.ListConnections()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /api/connections", func(w http.ResponseWriter, r *http.Request) {
		var req app.SaveConnectionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p, err := svc.SaveConnectionCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	mux.HandleFunc("DELETE /api/connections/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := svc.DeleteConnection(r.PathValue("id")); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/connections/test", func(w http.ResponseWriter, r *http.Request) {
		var req app.SaveConnectionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, svc.TestConnectionCtx(r.Context(), req))
	})
	mux.HandleFunc("GET /api/connections/{id}/dbs", func(w http.ResponseWriter, r *http.Request) {
		dbs, err := svc.ListDatabasesCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, dbs)
	})

	// Catalog (60k+ tables)
	mux.HandleFunc("POST /api/catalog/sync", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.SyncCatalogCtx(r.Context(), body.ConnID, body.Schema)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/catalog/groups", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := svc.ListGroupsCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("GET /api/catalog/drift", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := svc.CheckCatalogDriftCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/catalog/diff", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := svc.InspectCatalogDiffCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/catalog/shards", func(w http.ResponseWriter, r *http.Request) {
		var req app.ListShardsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.ListGroupShards(req)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/catalog/search", func(w http.ResponseWriter, r *http.Request) {
		var req app.SearchCatalogRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.SearchCatalog(req)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/catalog/schema", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		det, err := svc.GetGroupSchemaCtx(r.Context(), q.Get("connId"), q.Get("schema"), q.Get("groupKey"), q.Get("refresh") == "true")
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, det)
	})

	// Query Execution & Safe Updates & Transactions
	mux.HandleFunc("POST /api/query/exec", func(w http.ResponseWriter, r *http.Request) {
		var req executor.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		out, err := svc.ExecuteScriptCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /api/query/more", func(w http.ResponseWriter, r *http.Request) {
		var cur executor.KeysetCursor
		if err := json.NewDecoder(r.Body).Decode(&cur); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.LoadMoreKeysetCtx(r.Context(), cur)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/query/count", func(w http.ResponseWriter, r *http.Request) {
		var req app.ExactCountRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.ExactCountCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/query/cancel", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RunID string `json:"runId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"killed": svc.CancelQuery(body.RunID)})
	})
	mux.HandleFunc("POST /api/query/explain", func(w http.ResponseWriter, r *http.Request) {
		var req app.ExplainRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.ExplainStatementCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/sql/safe-update", func(w http.ResponseWriter, r *http.Request) {
		var req executor.UpdateSQLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, svc.GenerateSafeUpdateSQLCtx(r.Context(), req))
	})
	mux.HandleFunc("POST /api/sql/safe-delete", func(w http.ResponseWriter, r *http.Request) {
		var req executor.DeleteSQLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, svc.GenerateSafeDeleteSQLCtx(r.Context(), req))
	})
	mux.HandleFunc("POST /api/query/apply-edits", func(w http.ResponseWriter, r *http.Request) {
		var req app.ApplyEditsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		msg, err := svc.ApplyEditsCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, msg)
	})
	mux.HandleFunc("POST /api/tx/commit", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ TabID string `json:"tabId"` }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if err := svc.CommitTxCtx(r.Context(), body.TabID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, svc.TxStatus(body.TabID))
	})
	mux.HandleFunc("POST /api/tx/rollback", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ TabID string `json:"tabId"` }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if err := svc.RollbackTxCtx(r.Context(), body.TabID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, svc.TxStatus(body.TabID))
	})
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		lim, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := svc.ListQueryHistory(lim)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("DELETE /api/history", func(w http.ResponseWriter, r *http.Request) {
		if err := svc.ClearQueryHistory(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// Sharding Rules
	mux.HandleFunc("POST /api/fold", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tables []string        `json:"tables"`
			Rules  []sharding.Rule `json:"rules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, svc.FoldTableNames(body.Tables, body.Rules))
	})
	mux.HandleFunc("GET /api/rules", func(w http.ResponseWriter, r *http.Request) {
		yamlBody, err := svc.GetRulePackYAML(r.URL.Query().Get("connId"), r.URL.Query().Get("schema"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"yaml": yamlBody})
	})
	mux.HandleFunc("PUT /api/rules", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
			YAML   string `json:"yaml"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		pack, err := svc.SaveRulePackYAMLCtx(r.Context(), body.ConnID, body.Schema, body.YAML)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, pack)
	})
	mux.HandleFunc("GET /api/rules/list", func(w http.ResponseWriter, r *http.Request) {
		list, err := svc.ListSavedRulePacks()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /api/rules/validate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			YAML string `json:"yaml"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		pack, err := svc.ValidateRulePackYAMLCtx(r.Context(), body.YAML)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, pack)
	})
	mux.HandleFunc("POST /api/rules/inspect", func(w http.ResponseWriter, r *http.Request) {
		var req app.InspectRulesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.InspectRulePackCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/rules/drafts", func(w http.ResponseWriter, r *http.Request) {
		var req app.InspectRulesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.GenerateRuleDrafts(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/sharding/preview", func(w http.ResponseWriter, r *http.Request) {
		var req app.RoutePreviewRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.PreviewRouteCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/sharding/union-all", func(w http.ResponseWriter, r *http.Request) {
		var req app.ExpandUnionAllRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		sqlOut, err := svc.ExpandUnionAllCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"sql": sqlOut})
	})

	// Streaming Export (direct browser stream download + background file export)
	mux.HandleFunc("POST /api/export/stream", func(w http.ResponseWriter, r *http.Request) {
		var req executor.ExportRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		ext := string(req.Format)
		if ext == "" {
			ext = "csv"
		}
		base := strings.Trim(strings.Map(func(r rune) rune {
			if r == '"' || r == '\\' || r == '\r' || r == '\n' || r == '/' {
				return '_'
			}
			return r
		}, req.TableName), " ")
		if base == "" {
			base = "tablefold_export"
		}
		bw := bufio.NewWriterSize(w, 64*1024)
		headersSent := false
		_, err := svc.StreamExportToWriter(r.Context(), req, bw, func() {
			headersSent = true
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, base, ext))
		})
		if headersSent {
			_ = bw.Flush()
		} else if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
		}
	})
	mux.HandleFunc("POST /api/export/start", func(w http.ResponseWriter, r *http.Request) {
		var req executor.ExportRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		st, err := svc.StartFileExportCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})
	mux.HandleFunc("GET /api/export/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, err := svc.ExportStatusCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})
	mux.HandleFunc("POST /api/export/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"cancelled": svc.CancelExport(r.PathValue("id"))})
	})

	// Capacity Stats (Option A)
	mux.HandleFunc("POST /api/stats/collect", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		snap, err := svc.CollectCapacityCtx(r.Context(), body.ConnID, body.Schema)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
	mux.HandleFunc("GET /api/stats/latest", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		snap, err := svc.LatestCapacity(q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
	mux.HandleFunc("GET /api/stats/history", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		days, _ := strconv.Atoi(q.Get("days"))
		pts, err := svc.CapacityHistory(q.Get("connId"), q.Get("schema"), days)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, pts)
	})

	// Session & Lock Monitor
	mux.HandleFunc("GET /api/monitor", func(w http.ResponseWriter, r *http.Request) {
		snap, err := svc.CollectMonitorCtx(r.Context(), r.URL.Query().Get("connId"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
	mux.HandleFunc("POST /api/monitor/kill", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID    string `json:"connId"`
			BackendID int64  `json:"backendId"`
			OpID      string `json:"opId"`
			Terminate bool   `json:"terminate"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.TrimSpace(body.OpID) != "" {
			if err := svc.KillMongoOpCtx(requestAuditCtx(r), body.ConnID, body.OpID); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		if err := svc.KillBackendCtx(requestAuditCtx(r), body.ConnID, body.BackendID, body.Terminate); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/monitor/kill-op", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			OpID   string `json:"opId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := svc.KillMongoOpCtx(requestAuditCtx(r), body.ConnID, body.OpID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// Multi-Engine DBA, SQLite Pro Suite, Jobs, Plans, Audit & SSE Events (Phase 5)
	mux.HandleFunc("GET /api/connections/{id}/capabilities", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.GetCapabilitiesCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/catalog/children", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string             `json:"connId"`
			Path   driver.CatalogPath `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		nodes, err := svc.ListChildrenCtx(r.Context(), body.ConnID, body.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, nodes)
	})
	mux.HandleFunc("POST /api/dba/inspect", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string             `json:"connId"`
			Path   driver.CatalogPath `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		det, err := svc.InspectObjectCtx(r.Context(), body.ConnID, body.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, det)
	})
	mux.HandleFunc("POST /api/dba/inspect-cache", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string             `json:"connId"`
			Path   driver.CatalogPath `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		det, err := svc.GetCachedObjectDetailCtx(r.Context(), body.ConnID, body.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, det)
	})
	mux.HandleFunc("POST /api/dba/inspect-check", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID            string             `json:"connId"`
			Path              driver.CatalogPath `json:"path"`
			CachedFingerprint string             `json:"cachedFingerprint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.CheckObjectStalenessCtx(r.Context(), body.ConnID, body.Path, body.CachedFingerprint)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/script", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string             `json:"connId"`
			Path   driver.CatalogPath `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		ddl, err := svc.ScriptObjectCtx(r.Context(), body.ConnID, body.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"ddl": ddl})
	})
	mux.HandleFunc("POST /api/dba/inspect-container", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string             `json:"connId"`
			Path   driver.CatalogPath `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		det, err := svc.InspectCatalogContainerCtx(r.Context(), body.ConnID, body.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, det)
	})
	mux.HandleFunc("POST /api/dba/create-container/plan", func(w http.ResponseWriter, r *http.Request) {
		var req dba.CreateCatalogContainerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanCreateCatalogContainerCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("GET /api/internals/settings", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := svc.ListSettingsCtx(r.Context(), q.Get("connId"), q.Get("filter"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("GET /api/overview", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		rep, err := svc.GetServerOverviewCtx(r.Context(), q.Get("connId"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("GET /api/overview/databases", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		rep, err := svc.GetServerDatabasesCtx(r.Context(), q.Get("connId"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("POST /api/internals/health", func(w http.ResponseWriter, r *http.Request) {
		var req dba.HealthCheckRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartHealthCheckCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/sqlite/file", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		rep, err := svc.SQLiteFileStatusCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
	mux.HandleFunc("POST /api/sqlite/checkpoint", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
			Mode   string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.SQLiteCheckpointCtx(r.Context(), body.ConnID, body.Schema, body.Mode)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/sqlite/vacuum-into", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID   string `json:"connId"`
			Schema   string `json:"schema"`
			DestPath string `json:"destPath"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.SQLiteVacuumIntoCtx(r.Context(), body.ConnID, body.Schema, body.DestPath)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /api/sqlite/dbstat", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartDbstatCtx(r.Context(), body.ConnID, body.Schema)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /api/sqlite/pragma", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
			Name   string `json:"name"`
			Value  string `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.SQLiteSetPragmaCtx(r.Context(), body.ConnID, body.Schema, body.Name, body.Value)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/sqlite/affinity-scan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
			Table  string `json:"table"`
			Mode   string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartAffinityScanCtx(r.Context(), body.ConnID, body.Schema, body.Table, body.Mode)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /api/sqlite/rebuild-plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID  string             `json:"connId"`
			Request dba.RebuildRequest `json:"request"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanSQLiteRebuildCtx(r.Context(), body.ConnID, body.Request)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/plans/{id}/apply", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConfirmText string `json:"confirmText"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && r.ContentLength > 0 {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.ApplyPlanCtx(requestAuditCtx(r), r.PathValue("id"), body.ConfirmText)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, svc.ListJobs())
	})
	mux.HandleFunc("GET /api/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		job, err := svc.JobStatusCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /api/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"cancelled": svc.CancelJob(r.PathValue("id"))})
	})
	mux.HandleFunc("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		lim, _ := strconv.Atoi(q.Get("limit"))
		list, err := svc.ListAudit(store.AuditFilter{
			ConnID: q.Get("connId"),
			Env:    q.Get("env"),
			Risk:   q.Get("risk"),
			Action: q.Get("action"),
			Result: q.Get("result"),
			From:   q.Get("from"),
			To:     q.Get("to"),
			Query:  q.Get("query"),
			Limit:  lim,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("GET /api/audit/export", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		lim, _ := strconv.Atoi(q.Get("limit"))
		format := q.Get("format")
		if format == "" {
			format = "csv"
		}
		payload, err := svc.ExportAuditCtx(r.Context(), store.AuditFilter{
			ConnID: q.Get("connId"),
			Env:    q.Get("env"),
			Risk:   q.Get("risk"),
			Action: q.Get("action"),
			Result: q.Get("result"),
			From:   q.Get("from"),
			To:     q.Get("to"),
			Query:  q.Get("query"),
			Limit:  lim,
		}, format)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		ext := "csv"
		ctype := "text/csv; charset=utf-8"
		if strings.EqualFold(format, "jsonl") {
			ext = "jsonl"
			ctype = "application/x-ndjson; charset=utf-8"
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tablefold-audit.%s"`, ext))
		_, _ = w.Write([]byte(payload))
	})
	mux.HandleFunc("GET /api/audit/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"auditReadOnly": svc.GetAuditReadOnly()})
	})
	mux.HandleFunc("POST /api/audit/settings", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AuditReadOnly bool `json:"auditReadOnly"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"auditReadOnly": svc.SetAuditReadOnly(body.AuditReadOnly)})
	})

	// Phase 6: MySQL & PostgreSQL Deep DBA War-Room Routes
	mux.HandleFunc("GET /api/monitor/lock-graph", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := svc.LockGraphScopedCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/monitor/top-sql", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		winSec, _ := strconv.Atoi(q.Get("windowSec"))
		lim, _ := strconv.Atoi(q.Get("limit"))
		res, err := svc.TopStatementsCtx(r.Context(), monitor.TopSQLRequest{
			ConnID:     q.Get("connId"),
			OrderBy:    q.Get("orderBy"),
			WindowSec:  winSec,
			UseDelta:   q.Get("useDelta") == "true" || q.Get("useDelta") == "1",
			ResetBase:  q.Get("resetBase") == "true" || q.Get("resetBase") == "1",
			FoldShards: q.Get("foldShards") != "false" && q.Get("foldShards") != "0",
			Limit:      lim,
		})
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/monitor/top-sql", func(w http.ResponseWriter, r *http.Request) {
		var req monitor.TopSQLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.TopStatementsCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/monitor/deadlock", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.LatestDeadlockCtx(r.Context(), r.URL.Query().Get("connId"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/stats/storage", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := svc.StorageReportCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/stats/vacuum-progress", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := svc.VacuumProgressScopedCtx(r.Context(), q.Get("connId"), q.Get("schema"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mysql/ddl-precheck", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			Schema string `json:"schema"`
			SQL    string `json:"sql"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.PrecheckOnlineDDLCtx(r.Context(), body.ConnID, body.Schema, body.SQL)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mysql/partition-plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID  string                        `json:"connId"`
			Request dba.MySQLPartitionPlanRequest `json:"request"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanMySQLPartitionCtx(r.Context(), body.ConnID, body.Request)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/internals/settings/diff", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnA      string   `json:"connA"`
			ConnB      string   `json:"connB"`
			OnlyDiff   bool     `json:"onlyDiff"`
			IgnoreList []string `json:"ignoreList"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.CompareSettingsCtx(r.Context(), body.ConnA, body.ConnB, body.OnlyDiff, body.IgnoreList)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/internals/settings/diff", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var ignoreList []string
		if raw := strings.TrimSpace(q.Get("ignore")); raw != "" {
			ignoreList = strings.Split(raw, ",")
		}
		res, err := svc.CompareSettingsCtx(r.Context(), q.Get("connA"), q.Get("connB"), q.Get("onlyDiff") == "true" || q.Get("onlyDiff") == "1", ignoreList)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/internals/replication", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.ReplicationReportCtx(r.Context(), r.URL.Query().Get("connId"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/internals/replication/drop-slot-plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID   string `json:"connId"`
			SlotName string `json:"slotName"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanDropReplicationSlotCtx(r.Context(), body.ConnID, body.SlotName)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("GET /api/internals/privileges", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.PrivilegeMatrixCtx(r.Context(), r.URL.Query().Get("connId"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	// Phase 7: Object Inspector v2, 60k Shard Drift Audit, Schema Diff & CellInspector v2
	mux.HandleFunc("POST /api/query/cell", func(w http.ResponseWriter, r *http.Request) {
		var req dba.LoadCellRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.LoadCellFullCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/shard-audit", func(w http.ResponseWriter, r *http.Request) {
		var req dba.ShardAuditRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartShardAuditCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/dba/shard-audit/{id}", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.ShardAuditResultCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/shard-audit/{id}/baseline", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Baseline string `json:"baseline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.SwitchShardAuditBaselineCtx(r.Context(), r.PathValue("id"), body.Baseline)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/shard-audit/{id}/plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tables []string `json:"tables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.ShardAuditFixPlanCtx(r.Context(), r.PathValue("id"), body.Tables)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/dba/schema-diff", func(w http.ResponseWriter, r *http.Request) {
		var req dba.SchemaDiffRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartSchemaDiffCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/dba/schema-diff/{id}", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.SchemaDiffResultCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/schema-diff/{id}/plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ItemIDs   []string `json:"itemIds"`
			Direction string   `json:"direction"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.SchemaDiffPlanCtx(r.Context(), r.PathValue("id"), body.ItemIDs, body.Direction)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	// Phase 8: MongoDB Pro Endpoints
	mux.HandleFunc("POST /api/mongo/run", func(w http.ResponseWriter, r *http.Request) {
		var req mongoql.RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		out, err := svc.MongoRunCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /api/mongo/more", func(w http.ResponseWriter, r *http.Request) {
		var cur executor.KeysetCursor
		if err := json.NewDecoder(r.Body).Decode(&cur); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoLoadMoreCtx(r.Context(), cur)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/pipeline/preview", func(w http.ResponseWriter, r *http.Request) {
		var req mongoql.PipelinePreviewRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoPipelinePreviewCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/pipeline/parse", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DB   string `json:"db"`
			Code string `json:"code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoParsePipelineCtx(r.Context(), body.DB, body.Code)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/pipeline/format", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Collection string                  `json:"collection"`
			Stages     []mongoql.PipelineStage `json:"stages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"code": svc.MongoFormatPipeline(body.Collection, body.Stages),
		})
	})
	mux.HandleFunc("POST /api/mongo/schema-profile", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID     string `json:"connId"`
			DB         string `json:"db"`
			Collection string `json:"collection"`
			Size       int    `json:"size"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartSchemaProfileCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.Size)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/mongo/schema-profile/{id}", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.SchemaProfileResultCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/explain", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			DB     string `json:"db"`
			Script string `json:"script"`
			Mode   string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoExplainCtx(r.Context(), body.ConnID, body.DB, body.Script, body.Mode)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/generate-set", func(w http.ResponseWriter, r *http.Request) {
		var req mongoql.GenerateSetRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoGenerateSetCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	// Phase 10a: Redis / Valkey Endpoints
	mux.HandleFunc("POST /api/redis/run", func(w http.ResponseWriter, r *http.Request) {
		var req redisql.RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		out, err := svc.RedisRunCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /api/redis/view-key", func(w http.ResponseWriter, r *http.Request) {
		var req redisql.ViewKeyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.RedisViewKeyCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/redis/search-keys", func(w http.ResponseWriter, r *http.Request) {
		var req redisql.SearchKeysRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.RedisSearchKeysCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/redis/more", func(w http.ResponseWriter, r *http.Request) {
		var cur executor.KeysetCursor
		if err := json.NewDecoder(r.Body).Decode(&cur); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.RedisLoadMoreCtx(r.Context(), cur)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/redis/explain", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID string `json:"connId"`
			DB     string `json:"db"`
			Script string `json:"script"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.RedisExplainCtx(r.Context(), body.ConnID, body.DB, body.Script)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/redis/generate-mutation", func(w http.ResponseWriter, r *http.Request) {
		var req redisql.GenerateMutationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.RedisGenerateMutationCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/redis/keyspace", func(w http.ResponseWriter, r *http.Request) {
		connID := strings.TrimSpace(r.URL.Query().Get("connId"))
		if connID == "" {
			writeError(w, http.StatusBadRequest, "missing connId")
			return
		}
		res, err := svc.RedisKeyspaceCtx(r.Context(), connID)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/redis/key-profile", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID  string `json:"connId"`
			DB      string `json:"db"`
			Pattern string `json:"pattern"`
			Budget  int    `json:"budget"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartRedisKeyProfileCtx(r.Context(), body.ConnID, body.DB, body.Pattern, body.Budget)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/redis/key-profile/{id}", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.RedisKeyProfileResultCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/redis/bigkeys", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID  string `json:"connId"`
			DB      string `json:"db"`
			Pattern string `json:"pattern"`
			Budget  int    `json:"budget"`
			TopN    int    `json:"topN"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartRedisBigKeyScanCtx(r.Context(), body.ConnID, body.DB, body.Pattern, body.Budget, body.TopN)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/redis/bigkeys/{id}", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.RedisBigKeyScanResultCtx(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/redis/scan-state", func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.RedisScanStateCtx(r.Context(), r.URL.Query().Get("connId"), r.URL.Query().Get("db"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/saved-queries", func(w http.ResponseWriter, r *http.Request) {
		list, err := svc.ListSavedQueriesCtx(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /api/saved-queries", func(w http.ResponseWriter, r *http.Request) {
		var req store.SavedQueryRecord
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		saved, err := svc.SaveQueryCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)
	})
	mux.HandleFunc("DELETE /api/saved-queries/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := svc.DeleteSavedQueryCtx(r.Context(), r.PathValue("id")); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/snippets", func(w http.ResponseWriter, r *http.Request) {
		list, err := svc.ListSnippetsCtx(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /api/snippets", func(w http.ResponseWriter, r *http.Request) {
		var req store.SnippetRecord
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		saved, err := svc.SaveSnippetCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)
	})
	mux.HandleFunc("DELETE /api/snippets/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := svc.DeleteSnippetCtx(r.Context(), r.PathValue("id")); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/redis/config/plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID         string `json:"connId"`
			Name           string `json:"name"`
			Value          string `json:"value"`
			PersistRewrite bool   `json:"persistRewrite"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanRedisSettingCtx(r.Context(), body.ConnID, body.Name, body.Value, body.PersistRewrite)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/mongo/validator/precheck", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID        string `json:"connId"`
			DB            string `json:"db"`
			Collection    string `json:"collection"`
			ValidatorJSON string `json:"validatorJson"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoValidatorPrecheckCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.ValidatorJSON)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/validator/plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID        string `json:"connId"`
			DB            string `json:"db"`
			Collection    string `json:"collection"`
			ValidatorJSON string `json:"validatorJson"`
			Level         string `json:"level"`
			Action        string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.MongoValidatorPlanCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.ValidatorJSON, body.Level, body.Action)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/mongo/index/plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID     string `json:"connId"`
			DB         string `json:"db"`
			Collection string `json:"collection"`
			IndexName  string `json:"indexName"`
			Action     string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.MongoIndexActionPlanCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.IndexName, body.Action)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/mongo/doc/validate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID     string `json:"connId"`
			DB         string `json:"db"`
			Collection string `json:"collection"`
			DocEJSON   string `json:"docEjson"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoCheckDocValidatorCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.DocEJSON)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/collection/plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID     string                          `json:"connId"`
			DB         string                          `json:"db"`
			Collection string                          `json:"collection"`
			Action     string                          `json:"action"`
			Params     dba.MongoCollectionActionParams `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanMongoCollectionActionCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.Action, body.Params)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/mongo/index/create-plan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID     string                   `json:"connId"`
			DB         string                   `json:"db"`
			Collection string                   `json:"collection"`
			Spec       dba.MongoCreateIndexSpec `json:"spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanMongoCreateIndexCtx(r.Context(), body.ConnID, body.DB, body.Collection, body.Spec)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/mongo/generate-mutation", func(w http.ResponseWriter, r *http.Request) {
		var req mongoql.GenerateMongoMutationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoGenerateMutationCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/codegen", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DB     string                 `json:"db"`
			Script string                 `json:"script"`
			Lang   string                 `json:"lang"`
			Opts   mongoql.CodegenOptions `json:"opts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.MongoGenerateCodeCtx(r.Context(), body.DB, body.Script, body.Lang, body.Opts)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/mongo/watch/start", func(w http.ResponseWriter, r *http.Request) {
		var req dba.MongoWatchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		id, err := svc.StartMongoWatchCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"watchId": id})
	})
	mux.HandleFunc("POST /api/mongo/watch/stop", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			WatchID string `json:"watchId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		svc.StopMongoWatch(body.WatchID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/mongo/watch/poll", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			WatchID  string `json:"watchId"`
			AfterSeq int64  `json:"afterSeq"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.PollMongoWatch(body.WatchID, body.AfterSeq)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("GET /api/mongo/watch/stream", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, http.StatusInternalServerError, "streaming unsupported")
			return
		}
		watchID := strings.TrimSpace(r.URL.Query().Get("id"))
		ch, unsub, err := svc.SubscribeMongoWatch(watchID)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		defer unsub()

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, ": connected\n\n")
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg, open := <-ch:
				if !open {
					return
				}
				raw, merr := json.Marshal(msg)
				if merr != nil {
					continue
				}
				_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
				flusher.Flush()
			}
		}
	})
	mux.HandleFunc("GET /api/mongo/pins", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := svc.ListPinnedCollectionsCtx(r.Context(), q.Get("connId"), q.Get("db"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /api/mongo/pins", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ConnID     string `json:"connId"`
			DB         string `json:"db"`
			Collection string `json:"collection"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		pinned, err := svc.TogglePinCollectionCtx(r.Context(), body.ConnID, body.DB, body.Collection)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"pinned": pinned})
	})

	// Phase 9: Visual Table Designer, Privilege Editor, Dry-Run Import, Logical Backup/Restore
	mux.HandleFunc("GET /api/dba/table-design", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := svc.InspectTableForDesignerCtx(r.Context(), q.Get("connId"), q.Get("schema"), q.Get("table"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/table-design/preview", func(w http.ResponseWriter, r *http.Request) {
		var req dba.TableDesignRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.PreviewTableDesignCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/dba/table-design/plan", func(w http.ResponseWriter, r *http.Request) {
		var req dba.TableDesignRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanTableDesignCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/internals/privileges/plan", func(w http.ResponseWriter, r *http.Request) {
		var req dba.PrivilegeEditRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		plan, err := svc.PlanPrivilegeChangeCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	})
	mux.HandleFunc("POST /api/transfer/import/preview", func(w http.ResponseWriter, r *http.Request) {
		var req dba.ImportRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.PreviewImportCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/transfer/import/start", func(w http.ResponseWriter, r *http.Request) {
		var req dba.ImportRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartImportCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("POST /api/transfer/backup-cmd", func(w http.ResponseWriter, r *http.Request) {
		var req dba.BackupCommandRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := svc.BuildBackupCommandCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /api/transfer/backup/start", func(w http.ResponseWriter, r *http.Request) {
		var req dba.LogicalBackupRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartLogicalBackupCtx(r.Context(), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /api/transfer/backup/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		raw, err := svc.GetLogicalBackupJSONCtx(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.tfbak.json"`, id))
		_, _ = w.Write([]byte(raw))
	})
	mux.HandleFunc("POST /api/transfer/restore/start", func(w http.ResponseWriter, r *http.Request) {
		var req dba.LogicalRestoreRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		job, err := svc.StartLogicalRestoreCtx(requestAuditCtx(r), req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, job)
	})

	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, http.StatusInternalServerError, "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, ": connected\n\n")
		flusher.Flush()

		ch, unsub := svc.SubscribeJobEvents()
		defer unsub()
		connFilter := r.URL.Query().Get("connId")
		for {
			select {
			case <-r.Context().Done():
				return
			case ev, open := <-ch:
				if !open {
					return
				}
				if connFilter != "" && ev.Job.ConnID != connFilter {
					continue
				}
				raw, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw)
				flusher.Flush()
			}
		}
	})

	// Embedded SPA Static Assets
	distFS, err := fs.Sub(frontend.Assets, "dist")
	if err != nil {
		log.Fatalf("embedded frontend dist missing: %v", err)
	}
	fileServer := http.FileServer(http.FS(distFS))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if qTok := strings.TrimSpace(r.URL.Query().Get("token")); qTok != "" && authToken != "" {
			if tokensEqual(qTok, authToken) {
				setAuthCookie(w, r, authToken)
				u := *r.URL
				q := u.Query()
				q.Del("token")
				u.RawQuery = q.Encode()
				target := u.RequestURI()
				if target == "" {
					target = "/"
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
		}
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "" || clean == "." {
			clean = "index.html"
		}
		if _, err := fs.Stat(distFS, clean); err != nil {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
			return
		}
		fileServer.ServeHTTP(w, r)
	})

	return apiGuard(mux, authToken, svc.DefaultLocale)
}

func tokensEqual(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func setAuthCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "tf_token",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	})
}

func extractRequestToken(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if tok := strings.TrimSpace(r.Header.Get("X-TableFold-Token")); tok != "" {
		return tok
	}
	if c, err := r.Cookie("tf_token"); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func resolveRequestLocale(r *http.Request, fallback i18n.Locale) i18n.Locale {
	if hdr := strings.TrimSpace(r.Header.Get("X-TableFold-Locale")); hdr != "" {
		if loc, ok := i18n.NormalizeLocale(hdr); ok {
			return loc
		}
	}
	if accept := strings.TrimSpace(r.Header.Get("Accept-Language")); accept != "" {
		if loc, ok := i18n.MatchAcceptLanguage(accept); ok {
			return loc
		}
	}
	if fallback != "" {
		return fallback
	}
	return i18n.LocaleEN
}

func apiGuard(next http.Handler, authToken string, defaultLocaleFn func() i18n.Locale) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		fallback := i18n.LocaleEN
		if defaultLocaleFn != nil {
			fallback = defaultLocaleFn()
		}
		r = r.WithContext(i18n.WithLocale(r.Context(), resolveRequestLocale(r, fallback)))

		// 1. CSRF defense: reject cross-site fetches and mismatched Origin hosts.
		if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
			if !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "same-site") && !strings.EqualFold(sfs, "none") {
				writeError(w, http.StatusForbidden, "cross-site request blocked")
				return
			}
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(u.Host, r.Host) {
				writeError(w, http.StatusForbidden, "origin mismatch")
				return
			}
		}

		// 2. Require application/json on POST/PUT mutations to block form/text-plain simple-request CSRF.
		if (r.Method == http.MethodPost || r.Method == http.MethodPut) && r.ContentLength != 0 {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			if !strings.HasPrefix(ct, "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
		}

		// 3. Constant-time token verification (except login endpoint).
		if authToken != "" && r.URL.Path != "/api/auth/login" {
			got := extractRequestToken(r)
			if !tokensEqual(got, authToken) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":        "unauthorized",
					"authRequired": true,
				})
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
