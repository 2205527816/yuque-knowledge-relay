package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type writebackTestDoc struct {
	DocRef
	Slug string `json:"slug"`
	Body string `json:"body"`
}

type writebackTestYuque struct {
	mu     sync.Mutex
	docs   map[string]writebackTestDoc
	calls  map[string]int
	nextID int64
}

func (remote *writebackTestYuque) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(path) < 4 || path[0] != "repos" || path[1] != "ns" {
		http.NotFound(w, r)
		return
	}
	repo := path[2]
	remote.calls[r.Method+" "+repo+" "+path[3]]++
	respond := func(data any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	if path[3] == "toc" {
		respond([]TOCNode{{DocID: remote.docs[repo].ID}})
		return
	}
	current, exists := remote.docs[repo]
	if len(path) == 4 {
		if r.Method == http.MethodGet {
			respond([]docListItem{{ID: current.ID, Slug: current.Slug}})
			return
		}
		if r.Method == http.MethodPost {
			if exists {
				http.Error(w, "slug_exists", http.StatusBadRequest)
				return
			}
			var posted writebackTestDoc
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				http.Error(w, "invalid body", http.StatusBadRequest)
				return
			}
			remote.nextID++
			posted.ID = remote.nextID
			remote.docs[repo] = posted
			respond(posted.DocRef)
			return
		}
	}
	if len(path) != 5 || !exists || path[4] != strconv.FormatInt(current.ID, 10) {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		respond(RemoteDoc{ID: current.ID, Format: "markdown", Body: &current.Body})
	case http.MethodPut:
		var posted writebackTestDoc
		if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		current.Body = posted.Body
		remote.docs[repo] = current
		respond(current.DocRef)
	case http.MethodDelete:
		delete(remote.docs, repo)
		respond(current.DocRef)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (fixture *writebackFixture) waitForWrite(t *testing.T, status string, attempts int) Document {
	t.Helper()
	var doc Document
	var queued int
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		doc, err = getDocument(fixture.db, fixture.docID)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.db.QueryRow("SELECT COALESCE((SELECT attempts FROM pending_writes WHERE document_id=?), -1)", fixture.docID).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if doc.Status == status && queued == attempts {
			return doc
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("write queue did not reach %s with attempts=%d: got %s attempts=%d error=%v", status, attempts, doc.Status, queued, doc.Error)
	return Document{}
}

func (fixture *writebackFixture) events(t *testing.T, name string) int {
	t.Helper()
	var count int
	if err := fixture.db.QueryRow("SELECT COUNT(*) FROM events WHERE document_id=? AND type=?", fixture.docID, name).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestLibraryCorrectionAndWritebackAcceptance(t *testing.T) {
	fixture := newWritebackFixture(t, false)
	fixture.submit(t, "/library", http.StatusSeeOther)
	doc, err := getDocument(fixture.db, fixture.docID)
	if err != nil || doc.LibraryID.Int64 != 2 || doc.YuqueLibraryID.Int64 != 1 || doc.YuqueDocID.Int64 != 70 || doc.YuqueBodyHash.Valid || doc.Status != "terms_ready" || doc.Retention != "active" {
		t.Fatalf("unexpected state after local correction: %+v, %v", doc, err)
	}
	terms, err := listTerms(fixture.db, fixture.docID)
	if err != nil || len(terms) != 2 || !terms[0].Selected || terms[0].Explanation != "人工核对后的释义" || terms[1].Selected || terms[1].Explanation != "这条释义已经取消勾选" {
		t.Fatalf("review form did not round-trip: %+v, %v", terms, err)
	}
	response, err := fixture.client.Get(fixture.articleURL(""))
	if err != nil {
		t.Fatal(err)
	}
	page, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(page), `value="2" selected`) ||
		!strings.Contains(string(page), "/ns/repo/kb-"+shortHash(doc.ContentHash)) || strings.Contains(string(page), "/ns/target/kb-") || !strings.Contains(string(page), terms[0].Explanation) {
		t.Fatalf("article page did not distinguish local classification from the Yuque binding: HTTP %d, %v", response.StatusCode, readErr)
	}
	if fixture.yuque.total() != 0 || fixture.backupCalls.Load() != 0 || fixture.events(t, "library_changed") != 1 {
		t.Fatal("local classification contacted Yuque or backup or missed its local event")
	}
	t.Logf("验收一 改类 POST=303 页面回读=200 分类库=%d 语雀实际库=%d 旧文档=%d 哈希=NULL 勾选=1/2 手改释义=%q 语雀调用=%d 备份调用=%d",
		doc.LibraryID.Int64, doc.YuqueLibraryID.Int64, doc.YuqueDocID.Int64, terms[0].Explanation, fixture.yuque.total(), fixture.backupCalls.Load())

	fixture.submit(t, "/write", http.StatusAccepted)
	doc = fixture.waitForWrite(t, "written", -1)
	if doc.YuqueLibraryID.Int64 != 2 || doc.YuqueDocID.Int64 != 101 || doc.Retention != "active" || fixture.events(t, "written_to_yuque") != 1 || fixture.events(t, "retention_archived") != 0 {
		t.Fatalf("ordinary write did not complete against the final classification: %+v", doc)
	}
	old, err := fixture.yuqueClient.GetDoc("ns", "repo", 70)
	if err != nil || old.Body == nil || *old.Body != fixture.body || fixture.yuque.count(http.MethodDelete, "repo", "docs") != 0 || fixture.yuque.count(http.MethodPut, "repo", "docs") != 0 {
		t.Fatalf("old draft was modified or removed: %+v, %v", old, err)
	}
	actual, err := fixture.yuqueClient.GetDoc("ns", "target", 101)
	expected, _ := renderMarkdown(fixture.body, []Annotation{{Term: "机器学习", Explanation: terms[0].Explanation}}, false)
	if err != nil || actual.Body == nil || *actual.Body != expected || !strings.Contains(*actual.Body, terms[0].Explanation) || strings.Contains(*actual.Body, terms[1].Explanation) ||
		!doc.YuqueBodyHash.Valid || doc.YuqueBodyHash.String != contentHash(*actual.Body) {
		t.Fatalf("Yuque readback differs from the selected annotations: %+v, %v", actual, err)
	}
	var oldLibrary, oldDoc, writtenLibrary, writtenDoc int64
	if err := fixture.db.QueryRow(`SELECT json_extract(payload_json,'$.old_library_id'), json_extract(payload_json,'$.old_doc_id')
		FROM events WHERE document_id=? AND type='yuque_binding_changed'`, fixture.docID).Scan(&oldLibrary, &oldDoc); err != nil || oldLibrary != 1 || oldDoc != 70 {
		t.Fatalf("old binding was not recorded: %d/%d %v", oldLibrary, oldDoc, err)
	}
	if err := fixture.db.QueryRow(`SELECT json_extract(payload_json,'$.library_id'), json_extract(payload_json,'$.doc_id')
		FROM events WHERE document_id=? AND type='written_to_yuque'`, fixture.docID).Scan(&writtenLibrary, &writtenDoc); err != nil || writtenLibrary != 2 || writtenDoc != 101 {
		t.Fatalf("successful write event points to the wrong binding: %d/%d %v", writtenLibrary, writtenDoc, err)
	}
	var backupStatus string
	if err := fixture.db.QueryRow("SELECT status FROM backups WHERE document_id=?", fixture.docID).Scan(&backupStatus); err != nil || backupStatus != "succeeded" || fixture.backupWrites.Load() != 1 {
		t.Fatalf("required backup receipt: %s, %v", backupStatus, err)
	}
	t.Logf("验收二 普通写回 POST=202 目标库=%d 目标文档=%d 正文和选中注释回读一致 旧文档=%d 原样保留 status=%s retention=%s written_to_yuque=1 队列=0 备份=%s 正文哈希=%s",
		doc.YuqueLibraryID.Int64, doc.YuqueDocID.Int64, oldDoc, doc.Status, doc.Retention, backupStatus, doc.YuqueBodyHash.String)
}

func TestLibraryWritebackRetryAndArchiveAcceptance(t *testing.T) {
	fixture := newWritebackFixture(t, true)
	fixture.submit(t, "/library", http.StatusSeeOther)
	fixture.backupFails.Store(true)
	fixture.submit(t, "/write", http.StatusAccepted)
	failed := fixture.waitForWrite(t, "failed", 1)
	if failed.Retention != "active" || failed.YuqueDocID.Int64 != 101 || failed.YuqueLibraryID.Int64 != 2 ||
		!failed.YuqueBodyHash.Valid || fixture.events(t, "written_to_yuque") != 0 || fixture.events(t, "retention_archived") != 0 {
		t.Fatalf("failed required backup wrongly completed the write: %+v", failed)
	}
	fixture.backupFails.Store(false)
	fixture.submit(t, "/write", http.StatusAccepted)
	doc := fixture.waitForWrite(t, "written", -1)
	var archivedAt sql.NullString
	if err := fixture.db.QueryRow("SELECT archived_at FROM documents WHERE id=?", fixture.docID).Scan(&archivedAt); err != nil || !archivedAt.Valid {
		t.Fatalf("archival timestamp missing: %v", err)
	}
	if doc.Retention != "archived" || doc.YuqueDocID.Int64 != failed.YuqueDocID.Int64 || fixture.yuque.count(http.MethodPost, "target", "docs") != 1 ||
		fixture.yuque.count(http.MethodPut, "target", "docs") != 0 || fixture.backupWrites.Load() != 2 ||
		fixture.events(t, "written_to_yuque") != 1 || fixture.events(t, "retention_archived") != 1 {
		t.Fatalf("retry did not reuse the target and archive only after success: %+v", doc)
	}
	t.Logf("验收二 备份失败后 status=%s retention=%s 尝试次数=1 未产生成功事件 重试目标文档=%d 建档=1 重复更新=0 成功后 status=%s retention=%s 队列=0",
		failed.Status, failed.Retention, doc.YuqueDocID.Int64, doc.Status, doc.Retention)
}

func TestLibraryWritebackHistoricalTargetsAcceptance(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		baseline  any
		remote    string
		wantError string
	}{
		{name: "NULL历史建档稿", remote: "机器学习改善啤酒酿造。"},
		{name: "缺基线且正文不符", remote: "这份正文无法确认来源。", wantError: remoteConflictUnverified},
		{name: "有基线且正文被改", baseline: contentHash("机器学习改善啤酒酿造。"), remote: "语雀正文已有人工修改。", wantError: remoteConflictBody},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newWritebackFixture(t, true)
			fixture.yuque.mu.Lock()
			fixture.yuque.docs["target"] = writebackTestDoc{
				DocRef: DocRef{ID: 99}, Slug: "kb-" + shortHash(contentHash(fixture.body)), Body: scenario.remote,
			}
			fixture.yuque.mu.Unlock()
			if _, err := fixture.db.Exec("UPDATE documents SET library_id=2, yuque_doc_id=99, yuque_library_id=2, yuque_body_hash=? WHERE id=?", scenario.baseline, fixture.docID); err != nil {
				t.Fatal(err)
			}
			fixture.submit(t, "/write", http.StatusAccepted)
			if scenario.wantError != "" {
				doc := fixture.waitForWrite(t, "failed", -1)
				if doc.Error.String != scenario.wantError || doc.Retention != "active" || fixture.yuque.count(http.MethodPut, "target", "docs") != 0 ||
					fixture.backupCalls.Load() != 0 || fixture.events(t, "written_to_yuque") != 0 {
					t.Fatalf("conflict was not stopped before writing: %+v", doc)
				}
				t.Logf("验收二 %s 普通写回已拦截 语雀正文更新=0 备份调用=0 归档=0 提示=%q", scenario.name, doc.Error.String)
				return
			}
			doc := fixture.waitForWrite(t, "written", -1)
			actual, err := fixture.yuqueClient.GetDoc("ns", "target", 99)
			if err != nil || actual.Body == nil || !strings.Contains(*actual.Body, "人工核对后的释义") || doc.YuqueDocID.Int64 != 99 ||
				fixture.yuque.count(http.MethodPost, "target", "docs") != 0 || fixture.yuque.count(http.MethodPut, "target", "docs") != 1 ||
				doc.YuqueBodyHash.String != contentHash(*actual.Body) || doc.Retention != "archived" {
				t.Fatalf("matching historical draft was not updated in place: %+v, %v", doc, err)
			}
			t.Logf("验收二 历史哈希=NULL 在目标文档=%d 原位普通写回 新建=0 更新=1 回读含人工释义 已归档", doc.YuqueDocID.Int64)
		})
	}
}

func TestYuqueBindingMigrationAndSubsequentCorrection(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	oldSchema := strings.Replace(schema, "    yuque_library_id INTEGER REFERENCES libraries(id),\n", "", 1)
	if _, err := db.Exec(oldSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO libraries (id,name,yuque_namespace,yuque_slug) VALUES
		(1,'编程','ns','repo'), (2,'研学','ns','target')`); err != nil {
		t.Fatal(err)
	}
	id := seedDoc(t, db, "机器学习改善啤酒酿造。")
	if _, err := db.Exec("UPDATE documents SET status='failed', retention_status='archived', yuque_doc_id=70 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	if changed, err := changeLibrary(db, testConfig(), id, 2, nil, nil); err != nil || !changed {
		t.Fatalf("classification after upgrading: %v, %v", changed, err)
	}
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	doc, err := getDocument(db, id)
	if err != nil || doc.LibraryID.Int64 != 2 || doc.YuqueLibraryID.Int64 != 1 || doc.YuqueDocID.Int64 != 70 ||
		doc.YuqueBodyHash.Valid || doc.Status != "failed" || doc.Retention != "archived" {
		t.Fatalf("migration rebound the Yuque draft or changed the historical state: %+v, %v", doc, err)
	}
	t.Logf("旧库迁移回读 分类库=%d 语雀实际库=%d 旧文档=%d 哈希仍为NULL 状态=%s/%s", doc.LibraryID.Int64, doc.YuqueLibraryID.Int64, doc.YuqueDocID.Int64, doc.Status, doc.Retention)
}

func TestCorrectedDraftWaitsForExplicitYuqueWrite(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习改善啤酒酿造。")
	if _, err := db.Exec("INSERT INTO libraries (id,name,yuque_namespace,yuque_slug) VALUES (2,'研学','ns','target')"); err != nil {
		t.Fatal(err)
	}
	stub := &pipeStub{}
	withStub(t, stub)
	if changed, err := changeLibrary(db, testConfig(), id, 2, nil, nil); !changed || err != nil {
		t.Fatalf("local correction was rejected: %v", err)
	}
	if stub.created != 0 {
		t.Fatal("unexpected remote creation")
	}
	if _, err := writeBack(db, testConfig(), id, nil, false); err != nil || stub.created != 1 {
		t.Fatalf("explicit write did not create the corrected draft: %v", err)
	}
}

func TestLibraryWritebackReusesRetainedTarget(t *testing.T) {
	fixture := newWritebackFixture(t, false)
	if _, err := fixture.db.Exec("UPDATE documents SET yuque_body_hash=? WHERE id=?", contentHash(fixture.body), fixture.docID); err != nil {
		t.Fatal(err)
	}
	fixture.submit(t, "/library", http.StatusSeeOther)
	fixture.submit(t, "/write", http.StatusAccepted)
	fixture.waitForWrite(t, "written", -1)
	fixture.yuque.mu.Lock()
	old := fixture.yuque.docs["repo"]
	old.Body = "初稿后来在语雀人工改过。"
	fixture.yuque.docs["repo"] = old
	fixture.yuque.mu.Unlock()
	fixture.form.Set("library_id", "1")
	fixture.submit(t, "/library", http.StatusSeeOther)
	fixture.submit(t, "/write", http.StatusAccepted)
	doc := fixture.waitForWrite(t, "failed", -1)
	if doc.Error.String != remoteConflictBody || doc.YuqueLibraryID.Int64 != 2 || doc.YuqueDocID.Int64 != 101 ||
		fixture.yuque.count(http.MethodPost, "repo", "docs") != 0 || fixture.yuque.count(http.MethodPut, "repo", "docs") != 0 {
		t.Fatalf("returning to the original library ignored its saved baseline or changed the active binding: %+v", doc)
	}
	t.Logf("验收二 改回旧库时复用旧绑定的哈希 发现真实远端改动 建档=0 更新=0 原绑定仍指向目标文档=%d", doc.YuqueDocID.Int64)
}

func (remote *writebackTestYuque) count(method, repo, resource string) int {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	return remote.calls[method+" "+repo+" "+resource]
}

func (remote *writebackTestYuque) total() int {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	var total int
	for _, count := range remote.calls {
		total += count
	}
	return total
}

type writebackFixture struct {
	db           *sql.DB
	docID        int64
	body         string
	form         url.Values
	ui           *httptest.Server
	client       *http.Client
	yuque        *writebackTestYuque
	yuqueClient  *YuqueAPI
	backupCalls  atomic.Int32
	backupWrites atomic.Int32
	backupFails  atomic.Bool
}

func newWritebackFixture(t *testing.T, autoArchive bool) *writebackFixture {
	t.Helper()
	fixture := &writebackFixture{db: testDB(t), body: "机器学习改善啤酒酿造。"}
	fixture.docID = seedDoc(t, fixture.db, fixture.body)
	user, err := createUser(fixture.db, "review_tester", "LocalReviewTest123!", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.Exec("INSERT INTO libraries (id,name,yuque_namespace,yuque_slug) VALUES (2,'研学','ns','target')"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.Exec("UPDATE documents SET owner_id=?, yuque_doc_id=70, yuque_library_id=1 WHERE id=?", user.ID, fixture.docID); err != nil {
		t.Fatal(err)
	}
	main := seedReviewTerm(t, fixture.db, fixture.docID, "机器学习")
	extra := seedReviewTerm(t, fixture.db, fixture.docID, "啤酒")
	fixture.form = url.Values{
		"library_id": {"2"}, "term_ids": {strings.TrimPrefix(main, "explanation_")},
		main: {"人工核对后的释义"}, extra: {"这条释义已经取消勾选"},
	}
	fixture.yuque = &writebackTestYuque{
		docs:  map[string]writebackTestDoc{"repo": {DocRef: DocRef{ID: 70}, Slug: "kb-" + shortHash(contentHash(fixture.body)), Body: fixture.body}},
		calls: map[string]int{}, nextID: 100,
	}
	yuqueServer := httptest.NewServer(fixture.yuque)
	t.Cleanup(yuqueServer.Close)
	fixture.yuqueClient = newYuqueAPI(yuqueServer.URL, "fixture-token")
	backupServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.backupCalls.Add(1)
		if r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		fixture.backupWrites.Add(1)
		if fixture.backupFails.Load() {
			http.Error(w, "test backup permission denied", http.StatusForbidden)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"sha": "test-backup"}})
	}))
	t.Cleanup(backupServer.Close)
	oldAPIBase := githubAPIBase
	githubAPIBase = backupServer.URL
	t.Cleanup(func() { githubAPIBase = oldAPIBase })
	t.Setenv("GITHUB_TOKEN", "fixture-token")

	var c Config
	c.Yuque.Token = "fixture-token"
	c.Yuque.BaseURL = yuqueServer.URL
	c.Backup = map[string]any{"enabled": true, "repo": "owner/repo", "required": true, "order": "after"}
	c.Retention.AutoArchiveWritten = autoArchive
	mux := http.NewServeMux()
	mux.Handle("GET /docs/{id}", docHandler(fixture.db))
	mux.Handle("POST /docs/{id}/library", libraryHandler(fixture.db, c))
	mux.Handle("POST /docs/{id}/write", writeHandler(fixture.db, c))
	fixture.ui = httptest.NewTLSServer(authMiddleware(fixture.db, mux))
	t.Cleanup(fixture.ui.Close)
	fixture.client = fixture.ui.Client()
	fixture.client.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	fixture.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	login, err := http.NewRequest(http.MethodGet, fixture.articleURL(""), nil)
	if err != nil {
		t.Fatal(err)
	}
	login.SetBasicAuth(user.Username, "LocalReviewTest123!")
	response, err := fixture.client.Do(login)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("article login failed: %d", response.StatusCode)
	}
	for _, cookie := range response.Cookies() {
		if cookie.Name == csrfCookieName {
			fixture.form.Set("_csrf", cookie.Value)
		}
	}
	if fixture.form.Get("_csrf") == "" {
		t.Fatal("missing CSRF cookie")
	}
	resetWriteWorker()
	startWriteWorker(fixture.db, c)
	queue, worker := writeCh, writeWorker
	t.Cleanup(func() {
		close(queue)
		worker.Wait()
		resetWriteWorker()
	})
	return fixture
}

func (fixture *writebackFixture) articleURL(action string) string {
	return fmt.Sprintf("%s/docs/%d%s", fixture.ui.URL, fixture.docID, action)
}

func (fixture *writebackFixture) submit(t *testing.T, action string, want int) {
	t.Helper()
	if action == "/write" {
		fixture.form.Set("write_intent", "confirm")
		defer fixture.form.Del("write_intent")
	}
	request, err := http.NewRequest(http.MethodPost, fixture.articleURL(action), strings.NewReader(fixture.form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if action == "/write" {
		request.Header.Set("Accept", "application/json")
	}
	response, err := fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("%s returned %d, want %d: %s", action, response.StatusCode, want, body)
	}
	if action == "/library" {
		location, err := response.Location()
		if err != nil || location.Query().Get("msg") != "已保存草稿并改分类" {
			t.Fatalf("the classification was not saved: %s", response.Header.Get("Location"))
		}
	}
}
