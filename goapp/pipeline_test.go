package main

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := initDB(db); err != nil {
		t.Fatal(err)
	}
	if len(pages) == 0 {
		if err := loadTemplates(); err != nil {
			t.Fatal(err)
		}
	}
	db.Exec("INSERT INTO libraries (id,name,yuque_namespace,yuque_slug) VALUES (1,'编程','ns','repo')")
	t.Cleanup(func() { db.Close() })
	return db
}

func seedDoc(t *testing.T, db *sql.DB, body string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO documents (title, raw_md, content_hash, units, status, library_id)
		VALUES ('测试', ?, ?, 10, 'terms_ready', 1)`, body, contentHash(body))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func testConfig() Config {
	var c Config
	c.Yuque.Session = "sess"
	c.Yuque.Ctoken = "ctok"
	c.Yuque.PendingLibrary = "待定"
	return c
}

type pipeStub struct {
	remote      RemoteDoc
	getErr      error
	createErr   error
	created     int
	prepended   int
	updated     string
	updateErr   error
	createdBody string
}

func (s *pipeStub) CreateDoc(ns, repo, title, body, slug string) (DocRef, error) {
	s.createdBody = body
	s.created++
	if s.createErr != nil {
		return DocRef{}, s.createErr
	}
	return DocRef{ID: 100}, nil
}
func (s *pipeStub) GetDoc(ns, repo string, id int64) (RemoteDoc, error) {
	if s.getErr != nil {
		return RemoteDoc{}, s.getErr
	}
	return s.remote, nil
}
func (s *pipeStub) UpdateDoc(ns, repo string, id int64, title, body string) error {
	s.updated = body
	return s.updateErr
}
func (s *pipeStub) DeleteDoc(ns, repo string, id int64) error { return nil }
func (s *pipeStub) GetTOC(ns, repo string) ([]TOCNode, error) {
	return []TOCNode{{DocID: 100}}, nil
}
func (s *pipeStub) PrependTOC(ns, repo string, id int64) error { s.prepended++; return nil }

func withStub(t *testing.T, stub *pipeStub) {
	t.Helper()
	old := clientsFor
	clientsFor = func(Config) YuqueClient { return stub }
	t.Cleanup(func() { clientsFor = old; yuqueB.reset() })
}

func TestExplicitWriteSetsIDAndTOC(t *testing.T) {
	db := testDB(t)
	body := "机器学习很重要。"
	id := seedDoc(t, db, body)
	stub := &pipeStub{remote: RemoteDoc{ID: 100, Format: "markdown", Body: &body}}
	withStub(t, stub)

	if _, err := writeBack(db, testConfig(), id, nil, false); err != nil {
		t.Fatal(err)
	}
	doc, _ := getDocument(db, id)
	if !doc.YuqueDocID.Valid || doc.YuqueDocID.Int64 != 100 || doc.Status != "written" {
		t.Fatalf("数据库状态不对: %+v", doc)
	}
	if stub.created != 1 || stub.prepended != 1 {
		t.Fatalf("接口调用次数不对: create=%d toc=%d", stub.created, stub.prepended)
	}
}

func TestWriteBackCreatesAnnotatedDocOnFirstWrite(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习很重要。")
	stub := &pipeStub{remote: RemoteDoc{ID: 100, Format: "markdown"}}
	withStub(t, stub)

	if _, err := writeBack(db, testConfig(), id, []Annotation{{Term: "机器学习", Explanation: "从数据学规律"}}, false); err != nil {
		t.Fatalf("首次写回失败: %v", err)
	}
	doc, _ := getDocument(db, id)
	if doc.Status != "written" || !strings.Contains(stub.createdBody, "***机器学习***") {
		t.Fatalf("首次写回没有带注释: status=%s created=%s", doc.Status, stub.createdBody)
	}
}

func TestWriteBackRecreatesDeletedRemoteDoc(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习很重要。")
	db.Exec("UPDATE documents SET yuque_doc_id=100, yuque_library_id=1, yuque_body_hash=? WHERE id=?", contentHash("原始正文"), id)
	stub := &pipeStub{getErr: &YuqueError{`404 {"status":404,"message":"Not Found"}`}}
	withStub(t, stub)

	if _, err := writeBack(db, testConfig(), id, []Annotation{{Term: "机器学习", Explanation: "从数据学规律"}}, false); err != nil {
		t.Fatalf("远端删除后重建失败: %v", err)
	}
	doc, _ := getDocument(db, id)
	if doc.Status != "written" || !doc.YuqueDocID.Valid || !strings.Contains(stub.createdBody, "***机器学习***") {
		t.Fatalf("远端删除后未带注释重建: status=%s created=%s", doc.Status, stub.createdBody)
	}
}

func TestWriteBackDetectsRemoteEdit(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习很重要。")
	db.Exec("UPDATE documents SET yuque_doc_id=100, yuque_library_id=1, yuque_body_hash=? WHERE id=?", contentHash("原始正文"), id)
	changed := "用户改过的正文"
	stub := &pipeStub{remote: RemoteDoc{ID: 100, Format: "markdown", Body: &changed}}
	withStub(t, stub)

	_, err := writeBack(db, testConfig(), id, []Annotation{{Term: "机器学习", Explanation: "从数据学规律"}}, false)
	if _, ok := err.(*YuqueConflict); !ok {
		t.Fatalf("应报冲突，得到 %v", err)
	}

	if _, err := writeBack(db, testConfig(), id, []Annotation{{Term: "机器学习", Explanation: "从数据学规律"}}, true); err != nil {
		t.Fatalf("强制覆盖失败: %v", err)
	}
	doc, _ := getDocument(db, id)
	if doc.Status != "written" || !strings.Contains(stub.updated, "***机器学习***") {
		t.Fatalf("写回结果不对: status=%s body=%s", doc.Status, stub.updated)
	}
}

func TestWriteBackRequiresConfirmationWhenBodyIsUnavailable(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习很重要。")
	db.Exec("UPDATE documents SET yuque_doc_id=100, yuque_library_id=1, yuque_body_hash=? WHERE id=?", contentHash("完全不同的正文"), id)
	stub := &pipeStub{remote: RemoteDoc{ID: 100, Format: "markdown", Body: nil}}
	withStub(t, stub)
	anns := []Annotation{{Term: "机器学习", Explanation: "释义"}}
	if _, err := writeBack(db, testConfig(), id, anns, false); err == nil || err.Error() != remoteConflictUnverified || stub.updated != "" {
		t.Fatalf("缺少语雀正文时应等待确认，得到 %v", err)
	}
	if _, err := writeBack(db, testConfig(), id, anns, true); err != nil || stub.updated == "" {
		t.Fatalf("人工确认后写回失败: %v", err)
	}
}

func TestExplicitWriteTripsBreaker(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习很重要。")
	yuqueB.reset()
	stub := &pipeStub{createErr: &YuqueError{"429 Too Many Requests"}}
	oldClients := clientsFor
	clientsFor = func(Config) YuqueClient { return breakerGuard{inner: stub} }
	t.Cleanup(func() { clientsFor = oldClients; yuqueB.reset() })

	if _, err := writeBack(db, testConfig(), id, nil, false); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatal(err)
	}
	if !yuqueB.blocked() {
		t.Fatal("应按 429 熔断")
	}
	before := stub.created
	if _, err := writeBack(db, testConfig(), id, nil, false); err == nil || !strings.Contains(err.Error(), "限流") {
		t.Fatal(err)
	}
	if stub.created != before {
		t.Fatal("熔断期内不应再调语雀")
	}
}
