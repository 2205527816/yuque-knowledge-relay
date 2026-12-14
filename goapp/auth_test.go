package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthMiddlewareChallengesWithoutBasic(t *testing.T) {
	db := testDB(t)
	called := false
	handler := authMiddleware(db, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 %d", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("缺少 Basic challenge")
	}
	if called {
		t.Fatal("未登录请求不应进入页面处理器")
	}
	if strings.Contains(rec.Body.String(), "登录知识库中转站") {
		t.Fatal("不应渲染全屏登录页面")
	}
}

func TestBasicAuthCreatesCurrentSessionAndCSRFState(t *testing.T) {
	db := testDB(t)
	password := "BasicPassword123!"
	if _, err := createUser(db, "sample_admin", password, "admin"); err != nil {
		t.Fatal(err)
	}
	called := false
	handler := authMiddleware(db, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		user := currentUser(r)
		if user == nil || user.Username != "sample_admin" {
			t.Fatalf("当前用户未注入: %+v", user)
		}
		if state := currentAuth(r); state == nil || state.CSRFToken == "" || state.CSRFHash == "" {
			t.Fatal("当前请求缺少 CSRF 状态")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth("sample_admin", password)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || !called {
		t.Fatalf("Basic 登录未进入页面: code=%d called=%v", rec.Code, called)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) < 2 {
		t.Fatalf("应设置会话和 CSRF Cookie，实际 %d 个", len(cookies))
	}
}

func TestBasicAuthCanUseSeparateEdgePassword(t *testing.T) {
	t.Setenv("KB_BASIC_AUTH_USERNAME", "sample_admin")
	t.Setenv("KB_BASIC_AUTH_PASSWORD", "PopupPassword123!")
	db := testDB(t)
	if _, err := createUser(db, "sample_admin", "AdminPassword123!", "admin"); err != nil {
		t.Fatal(err)
	}
	called := false
	handler := authMiddleware(db, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if currentUser(r) == nil || currentUser(r).Role != "admin" {
			t.Fatal("弹窗凭据未映射到管理员账户")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/admin/settings", nil)
	req.SetBasicAuth("sample_admin", "PopupPassword123!")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || !called {
		t.Fatalf("分离弹窗密码后未建立会话: code=%d called=%v", rec.Code, called)
	}
}

func TestLegacyIngestKeyMapsToAdminOwner(t *testing.T) {
	t.Setenv("KB_LEGACY_INGEST_KEY", "legacy-test-key")
	t.Setenv("KB_LEGACY_INGEST_USER", "sample_admin")
	db := testDB(t)
	user, err := createUser(db, "sample_admin", "AdminPassword123!", "admin")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/ingest/simpread", nil)
	req.Header.Set("X-Ingest-Key", "legacy-test-key")
	got, ok := legacyIngestUser(db, req)
	if !ok || got == nil || got.ID != user.ID || got.Role != "admin" {
		t.Fatalf("旧 token 未映射到管理员: user=%+v ok=%v", got, ok)
	}
}

func TestBasicAuthStateChangingRequestRequiresCSRF(t *testing.T) {
	db := testDB(t)
	password := "BasicPassword123!"
	if _, err := createUser(db, "sample_admin", password, "admin"); err != nil {
		t.Fatal(err)
	}
	called := false
	handler := authMiddleware(db, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	req := httptest.NewRequest(http.MethodPost, "/admin/settings", strings.NewReader(""))
	req.SetBasicAuth("sample_admin", password)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("无 CSRF 的 POST 应返回 403，实际 %d", rec.Code)
	}
	if called {
		t.Fatal("CSRF 失败不应进入页面处理器")
	}
}

func TestLoginCompatibilityRouteDoesNotRenderPage(t *testing.T) {
	if err := loadTemplates(); err != nil {
		t.Fatal(err)
	}
	if _, ok := pages["login"]; ok {
		t.Fatal("login 模板不应再加入运行时模板集合")
	}
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	rec := httptest.NewRecorder()
	loginChallengeHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("兼容入口应返回 401，实际 %d", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("兼容入口缺少 Basic challenge")
	}
	if strings.Contains(rec.Body.String(), "登录知识库中转站") {
		t.Fatal("兼容入口不应渲染全屏登录页面")
	}
}

func TestQueueSummaryScopesOwner(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(`INSERT INTO documents (owner_id, title, raw_md, content_hash, units, status, library_id)
		VALUES (1, '用户一文章', '正文一', 'owner-one-queue-hash', 1, 'terms_ready', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO documents (owner_id, title, raw_md, content_hash, units, status, library_id)
		VALUES (2, '用户二文章', '正文二', 'owner-two-queue-hash', 1, 'terms_ready', 1)`); err != nil {
		t.Fatal(err)
	}
	summary := queueSummary(db, 1)
	if summary.Total != 1 || summary.NextTitle != "用户一文章" {
		t.Fatalf("队列统计未按 owner 隔离: %+v", summary)
	}
}

func TestPublicAdminRecovery(t *testing.T) {
	db := testDB(t)
	for _, role := range []string{"admin", "user"} {
		if _, err := createUser(db, "sample_"+role, "TestOnlyBefore123!", role); err != nil {
			t.Fatal(err)
		}
	}
	if err := resetUserPassword(db, "sample_admin", "TestOnlyAfter123!"); err != nil {
		t.Fatal(err)
	}
	if err := resetUserPassword(db, "sample_user", "TestOnlyAfter123!"); err == nil {
		t.Fatal("password recovery must not promote a user")
	}
	if err := resetUserPassword(db, "unknown", "TestOnlyAfter123!"); err == nil {
		t.Fatal("expected missing account to be rejected")
	}
}

func TestLegacyIngestRequiresExplicitOwner(t *testing.T) {
	db := testDB(t)
	if _, err := createUser(db, "sample_admin", "TestOnlyBefore123!", "admin"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KB_ADMIN_USERNAME", "sample_admin")
	t.Setenv("KB_LEGACY_INGEST_USER", "")
	t.Setenv("KB_LEGACY_INGEST_KEY", "fixture-only")
	req := httptest.NewRequest(http.MethodPost, "/ingest/simpread", nil)
	req.Header.Set("X-Ingest-Key", "fixture-only")
	if _, ok := legacyIngestUser(db, req); ok {
		t.Fatal("legacy webhook without an owner must be rejected")
	}
}
