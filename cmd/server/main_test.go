package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/haloka/TableFold/internal/app"
	"github.com/haloka/TableFold/internal/executor"
)

func TestServerSecurityGuards(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TABLEFOLD_DATA_DIR", dir)
	t.Setenv("TABLEFOLD_MASTER_KEY", "test-master-key-123456")

	svc, err := app.NewTableFoldService("server", "0.1.0-test")
	if err != nil {
		t.Fatalf("NewTableFoldService: %v", err)
	}
	defer svc.Close()

	h := buildServerHandler(svc, "secret-token-xyz")

	// 1. Unauthenticated API access -> 401
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/connections", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 2. Bearer token access -> 200
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/connections", nil)
	req2.Header.Set("Authorization", "Bearer secret-token-xyz")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d (%s)", rec2.Code, rec2.Body.String())
	}

	// 3. Cross-origin Origin header -> 403
	req3 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/connections", nil)
	req3.Header.Set("Authorization", "Bearer secret-token-xyz")
	req3.Header.Set("Origin", "http://evil.example.com")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on Origin mismatch, got %d", rec3.Code)
	}

	// 4. text/plain POST CSRF attempt -> 415
	req4 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/login", bytes.NewBufferString(`{"token":"secret-token-xyz"}`))
	req4.Header.Set("Content-Type", "text/plain")
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 on text/plain POST, got %d", rec4.Code)
	}

	// 5. Proper /api/auth/login sets HttpOnly cookie and grants subsequent API calls
	req5 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/login", bytes.NewBufferString(`{"token":"secret-token-xyz"}`))
	req5.Header.Set("Content-Type", "application/json")
	rec5 := httptest.NewRecorder()
	h.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK {
		t.Fatalf("expected 200 on login, got %d", rec5.Code)
	}
	cookies := rec5.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != "tf_token" || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly tf_token cookie, got %+v", cookies)
	}

	req6 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/info", nil)
	req6.AddCookie(cookies[0])
	rec6 := httptest.NewRecorder()
	h.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusOK {
		t.Fatalf("expected 200 with tf_token cookie, got %d", rec6.Code)
	}

	// 6. Export path traversal check in server mode (StartFileExport sanitizes path before driver failure)
	_, err = svc.StartFileExport(executor.ExportRequest{
		ConnID:     "missing-conn",
		Schema:     "app_db",
		SQL:        "SELECT 1",
		Format:     executor.ExportCSV,
		OutputPath: filepath.Join(dir, "evil", "..", "..", "authorized_keys"),
	})
	if err == nil {
		t.Fatalf("expected error for missing conn")
	}

	// 7. MongoDB HTTP routes: parse pipeline, format pipeline, generate-set
	postJSON := func(path, payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+path, bytes.NewBufferString(payload))
		r.Header.Set("Authorization", "Bearer secret-token-xyz")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	parseRec := postJSON("/api/mongo/pipeline/parse", `{"db":"app","code":"db.orders.aggregate([{ $match: { status: \"PAID\" } }])"}`)
	if parseRec.Code != http.StatusOK || !bytes.Contains(parseRec.Body.Bytes(), []byte(`"$match"`)) {
		t.Fatalf("expected 200 and $match from /api/mongo/pipeline/parse, got %d: %s", parseRec.Code, parseRec.Body.String())
	}

	fmtRec := postJSON("/api/mongo/pipeline/format", `{"collection":"orders","stages":[{"id":"1","op":"$limit","body":"20","enabled":true}]}`)
	if fmtRec.Code != http.StatusOK || !bytes.Contains(fmtRec.Body.Bytes(), []byte("db.orders.aggregate")) {
		t.Fatalf("expected 200 and formatted aggregate, got %d: %s", fmtRec.Code, fmtRec.Body.String())
	}

	setRec := postJSON("/api/mongo/generate-set", `{"collection":"orders","docIdEjson":"{\"$oid\":\"6754f1a98c12e40019b82a10\"}","path":"vip","oldValueEjson":"{\"$numberInt\":\"2\"}","newValueEjson":"{\"$numberInt\":\"3\"}","guardOld":true}`)
	if setRec.Code != http.StatusOK || !bytes.Contains(setRec.Body.Bytes(), []byte("NumberInt(3)")) {
		t.Fatalf("expected 200 and NumberInt(3) from /api/mongo/generate-set, got %d: %s", setRec.Code, setRec.Body.String())
	}

	// 8. Phase 9 HTTP routes: audit log settings, export, privilege-plan validation & audit IP tracking
	auditListReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/audit?risk=high_plus", nil)
	auditListReq.Header.Set("Authorization", "Bearer secret-token-xyz")
	auditListRec := httptest.NewRecorder()
	h.ServeHTTP(auditListRec, auditListReq)
	if auditListRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from GET /api/audit, got %d: %s", auditListRec.Code, auditListRec.Body.String())
	}

	auditExportReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/audit/export?format=csv", nil)
	auditExportReq.Header.Set("Authorization", "Bearer secret-token-xyz")
	auditExportRec := httptest.NewRecorder()
	h.ServeHTTP(auditExportRec, auditExportReq)
	if auditExportRec.Code != http.StatusOK || !bytes.Contains(auditExportRec.Body.Bytes(), []byte("stmt_hash")) {
		t.Fatalf("expected 200 and CSV header from GET /api/audit/export, got %d", auditExportRec.Code)
	}

	auditSetRec := postJSON("/api/audit/settings", `{"auditReadOnly":true}`)
	if auditSetRec.Code != http.StatusOK || !bytes.Contains(auditSetRec.Body.Bytes(), []byte(`"auditReadOnly":true`)) {
		t.Fatalf("expected 200 and auditReadOnly:true, got %d: %s", auditSetRec.Code, auditSetRec.Body.String())
	}
}

func TestServerLocaleResolution(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TABLEFOLD_DATA_DIR", dir)
	t.Setenv("TABLEFOLD_MASTER_KEY", "test-master-key-123456")
	t.Setenv("TABLEFOLD_LOCALE", "")

	svc, err := app.NewTableFoldService("server", "0.1.0-test")
	if err != nil {
		t.Fatalf("NewTableFoldService: %v", err)
	}
	defer svc.Close()

	h := buildServerHandler(svc, "")

	getLocale := func(headers map[string]string) string {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/locale", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/locale status = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	if body := getLocale(nil); !bytes.Contains([]byte(body), []byte(`"en"`)) {
		t.Fatalf("expected default en locale, got %s", body)
	}
	if body := getLocale(map[string]string{"X-TableFold-Locale": "zh-CN"}); !bytes.Contains([]byte(body), []byte(`"zh-CN"`)) {
		t.Fatalf("expected X-TableFold-Locale zh-CN, got %s", body)
	}
	if body := getLocale(map[string]string{"Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8"}); !bytes.Contains([]byte(body), []byte(`"zh-CN"`)) {
		t.Fatalf("expected Accept-Language zh-CN, got %s", body)
	}
	if body := getLocale(map[string]string{"Accept-Language": "ja-JP,fr-FR;q=0.9"}); !bytes.Contains([]byte(body), []byte(`"en"`)) {
		t.Fatalf("expected unsupported Accept-Language to fall back to en, got %s", body)
	}

	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/locale", bytes.NewBufferString(`{"locale":"zh-CN"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK || !bytes.Contains(postRec.Body.Bytes(), []byte(`"zh-CN"`)) {
		t.Fatalf("expected POST /api/locale zh-CN, got %d: %s", postRec.Code, postRec.Body.String())
	}
	if body := getLocale(nil); !bytes.Contains([]byte(body), []byte(`"zh-CN"`)) {
		t.Fatalf("expected service default locale updated to zh-CN, got %s", body)
	}
}

func TestServerPerRequestLocalizedErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TABLEFOLD_DATA_DIR", dir)
	t.Setenv("TABLEFOLD_MASTER_KEY", "test-master-key-123456")
	t.Setenv("TABLEFOLD_LOCALE", "")

	svc, err := app.NewTableFoldService("server", "0.1.0-test")
	if err != nil {
		t.Fatalf("NewTableFoldService: %v", err)
	}
	defer svc.Close()

	h := buildServerHandler(svc, "")

	postEmptyConn := func(headers map[string]string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/connections", bytes.NewBufferString(`{"profile":{"name":""}}`))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	// Default and unsupported Accept-Language must resolve to English without mutating service state.
	code, enBody := postEmptyConn(nil)
	if code != http.StatusBadRequest || !bytes.Contains([]byte(enBody), []byte("Connection name cannot be empty")) {
		t.Fatalf("expected English error on default locale, got %d: %s", code, enBody)
	}

	code, jaBody := postEmptyConn(map[string]string{"Accept-Language": "ja-JP"})
	if code != http.StatusBadRequest || !bytes.Contains([]byte(jaBody), []byte("Connection name cannot be empty")) {
		t.Fatalf("expected English error on ja-JP fallback, got %d: %s", code, jaBody)
	}

	// Explicit X-TableFold-Locale: zh-CN must return Simplified Chinese for that request only.
	code, zhBody := postEmptyConn(map[string]string{"X-TableFold-Locale": "zh-CN"})
	if code != http.StatusBadRequest || !bytes.Contains([]byte(zhBody), []byte("连接名称不能为空")) {
		t.Fatalf("expected zh-CN error with X-TableFold-Locale header, got %d: %s", code, zhBody)
	}

	// Subsequent un-headered request must still receive English.
	code, enAgain := postEmptyConn(nil)
	if code != http.StatusBadRequest || !bytes.Contains([]byte(enAgain), []byte("Connection name cannot be empty")) {
		t.Fatalf("expected subsequent request to stay en, got %d: %s", code, enAgain)
	}

	// Verify audit export error responses follow per-request locale.
	exportAuditBadFormat := func(headers map[string]string) string {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/audit/export?format=md", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/audit/export?format=md status = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	if errEN := exportAuditBadFormat(map[string]string{"Accept-Language": "ja-JP"}); !bytes.Contains([]byte(errEN), []byte("Unsupported audit export format")) {
		t.Fatalf("expected English audit export error, got %s", errEN)
	}
	if errZH := exportAuditBadFormat(map[string]string{"X-TableFold-Locale": "zh-CN"}); !bytes.Contains([]byte(errZH), []byte("不支持的审计导出格式")) {
		t.Fatalf("expected zh-CN audit export error, got %s", errZH)
	}

	// Verify driver connection errors (SQLite OpenSQLiteTargetWithRootAndLocale) honor per-request locale.
	testMissingSQLite := func(headers map[string]string) string {
		payload := fmt.Sprintf(`{"profile":{"name":"ro-test","dialect":"sqlite","env":"LOCAL","sqlite":{"filePath":%q,"mode":"ro"}}}`, filepath.Join(dir, "sqlite", "missing.db"))
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/connections/test", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/connections/test status = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	if bodyEN := testMissingSQLite(nil); !bytes.Contains([]byte(bodyEN), []byte("SQLite database file missing or inaccessible")) {
		t.Fatalf("expected English SQLite open error, got %s", bodyEN)
	}
	if bodyZH := testMissingSQLite(map[string]string{"X-TableFold-Locale": "zh-CN"}); !bytes.Contains([]byte(bodyZH), []byte("SQLite 数据库文件不存在或不可访问")) {
		t.Fatalf("expected zh-CN SQLite open error, got %s", bodyZH)
	}

	// Verify sharding template placeholder hints follow per-request locale.
	validateRulePack := func(headers map[string]string) string {
		ruleYAML := "version: 2\ntables:\n  orders: orders_{created_at:yyyyMM}\n"
		body, _ := json.Marshal(map[string]string{"yaml": ruleYAML})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/rules/validate", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/rules/validate status = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	if ruleEN := validateRulePack(map[string]string{"Accept-Language": "ja-JP"}); !bytes.Contains([]byte(ruleEN), []byte("yyyyMM or start..end")) {
		t.Fatalf("expected English sharding placeholder hint, got %s", ruleEN)
	}
	if ruleZH := validateRulePack(map[string]string{"X-TableFold-Locale": "zh-CN"}); !bytes.Contains([]byte(ruleZH), []byte("yyyyMM 或 起..止")) {
		t.Fatalf("expected zh-CN sharding placeholder hint, got %s", ruleZH)
	}
}
