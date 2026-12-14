package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func reviewTestRequest(t *testing.T, path string, id, owner int64, form url.Values, jsonResponse bool) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if jsonResponse {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for key, values := range form {
			for _, value := range values {
				if err := writer.WriteField(key, value); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		r = httptest.NewRequest(http.MethodPost, path, &body)
		r.Header.Set("Content-Type", writer.FormDataContentType())
		r.Header.Set("Accept", "application/json")
	}
	r.SetPathValue("id", fmt.Sprint(id))
	return r.WithContext(context.WithValue(r.Context(), authStateKey, &authState{User: &User{ID: owner}}))
}

func seedReviewTerm(t *testing.T, db *sql.DB, id int64, word string) string {
	t.Helper()
	result, err := db.Exec("INSERT INTO terms (document_id, term, explanation) VALUES (?, ?, '原释义')", id, word)
	if err != nil {
		t.Fatal(err)
	}
	termID, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("explanation_%d", termID)
}

func TestBackgroundSupplementNavigationAndTail(t *testing.T) {
	db := testDB(t)
	next := seedDoc(t, db, "队列第二篇")
	nextField := seedReviewTerm(t, db, next, "乙")
	skipped := seedDoc(t, db, "写回中")
	if err := persistWrite(db, skipped, false); err != nil {
		t.Fatal(err)
	}
	foreign := seedDoc(t, db, "其他用户")
	if _, err := db.Exec("UPDATE documents SET owner_id=9 WHERE id=?", foreign); err != nil {
		t.Fatal(err)
	}
	filtered := seedDoc(t, db, "不符合搜索")
	if _, err := db.Exec("UPDATE documents SET title='别的标题' WHERE id=?", filtered); err != nil {
		t.Fatal(err)
	}
	first := seedDoc(t, db, "队列第一篇")
	firstField := seedReviewTerm(t, db, first, "甲")
	path := fmt.Sprintf("/docs/%d/terms/double?lib_id=1&per_page=1&q=%%E6%%B5%%8B%%E8%%AF%%95&status=terms_ready", first)
	post := func(id, owner int64, path string, form url.Values, jsonResponse bool) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		doubleTermsHandler(db)(w, reviewTestRequest(t, path, id, owner, form, jsonResponse))
		return w
	}
	form := url.Values{firstField: {"刚修改的释义"}}
	w := post(first, 9, path, form, true)
	if w.Code != http.StatusNotFound {
		t.Fatalf("other account got %d", w.Code)
	}
	for range 2 {
		w := post(first, 0, path, form, true)
		var response struct{ URL string }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusAccepted {
			t.Fatalf("submit: %d %s (%v)", w.Code, w.Body.String(), err)
		}
		target, err := url.Parse(response.URL)
		if err != nil || target.Path != fmt.Sprintf("/docs/%d", next) || target.Query().Get("q") != "测试" ||
			target.Query().Get("status") != "terms_ready" || target.Query().Get("per_page") != "1" {
			t.Fatalf("next article lost ordering or filter: %s", response.URL)
		}
	}
	terms, err := listTerms(db, first)
	if err != nil || len(terms) != 1 || terms[0].Selected || terms[0].Explanation != "刚修改的释义" {
		t.Fatalf("saved draft before worker: %+v %v", terms, err)
	}
	if n := supplementCountForOwner(db, 0); n != 1 {
		t.Fatalf("pending count after duplicate = %d", n)
	}
	if n := supplementCountForOwner(db, 9); n != 0 {
		t.Fatalf("other owner's pending count = %d", n)
	}
	w = post(next, 0, strings.Replace(path, fmt.Sprintf("/%d/", first), fmt.Sprintf("/%d/", next), 1), url.Values{nextField: {"已清空"}}, false)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/?msg=") {
		t.Fatalf("last article: %d %s", w.Code, w.Header().Get("Location"))
	}
	progress := httptest.NewRecorder()
	progressHandler(db)(progress, httptest.NewRequest(http.MethodGet, "/api/progress", nil))
	if !strings.Contains(progress.Body.String(), "\"supplements\":2") {
		t.Fatalf("progress without a batch: %s", progress.Body.String())
	}
	// Reopen the same SQLite file to verify queued jobs survive process restarts.
	var filePath string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&filePath); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openDB(filepath.ToSlash(filePath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var completed []int64
	generate := func(db *sql.DB, doc Document, original []Term) ([]termRow, error) {
		completed = append(completed, doc.ID)
		if got, err := getDocument(db, doc.ID); err != nil || got.SupplementState != "queued" || len(original) != 1 {
			t.Fatalf("queued state during generation: %+v %v", got, err)
		}
		return []termRow{{term: "新词", explanation: "新释义"}}, nil
	}
	for range 2 {
		if ran, err := runNextTermSupplement(db, generate); !ran || err != nil {
			t.Fatalf("worker: ran=%v err=%v", ran, err)
		}
	}
	docs, err := listDocuments(db, listFilter{OwnerSet: true, OwnerID: 0, Retention: "active", Limit: 20})
	if err != nil || len(docs) != 4 || docs[2].ID != completed[0] || docs[3].ID != completed[1] || docs[3].TermCount != 2 {
		t.Fatalf("completed order %v, list %+v, err %v", completed, docs, err)
	}
	write := reviewTestRequest(t, fmt.Sprintf("/docs/%d/write", first), first, 0, form, false)
	if _, err := prepareReviewWrite(db, write, first); err == nil {
		t.Fatal("stale page submitted unreviewed new terms")
	}
	if pending, err := writePending(db, first); err != nil || pending {
		t.Fatalf("stale write accepted: pending=%v err=%v", pending, err)
	}
	w = post(first, 0, path, form, true)
	if w.Code != http.StatusConflict || supplementCountForOwner(db, 0) != 0 {
		t.Fatalf("stale retry after completion accepted: %d %s", w.Code, w.Body.String())
	}
}

func TestSupplementFailureIsRetryableAndPreservesDraft(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "一篇文章")
	field := seedReviewTerm(t, db, id, "旧词")
	post := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		doubleTermsHandler(db)(w, reviewTestRequest(t, fmt.Sprintf("/docs/%d/terms/double", id), id, 0, url.Values{field: {"手改释义"}}, false))
		return w
	}
	if w := post(); w.Code != http.StatusSeeOther {
		t.Fatalf("enqueue: %d", w.Code)
	}
	if ran, err := runNextTermSupplement(db, func(*sql.DB, Document, []Term) ([]termRow, error) {
		return nil, errors.New("模拟生成失败")
	}); !ran || err != nil {
		t.Fatalf("worker: ran=%v err=%v", ran, err)
	}
	doc, err := getDocument(db, id)
	if err != nil || doc.SupplementState != "failed" || doc.SupplementError != "模拟生成失败" || doc.Status != "terms_ready" {
		t.Fatalf("failed task lost its article state: %+v %v", doc, err)
	}
	terms, err := listTerms(db, id)
	if err != nil || len(terms) != 1 || terms[0].Selected || terms[0].Explanation != "手改释义" {
		t.Fatalf("draft lost on failure: %+v %v", terms, err)
	}
	if w := post(); w.Code != http.StatusSeeOther || supplementCountForOwner(db, 0) != 1 {
		t.Fatalf("retry: %d %s", w.Code, w.Header().Get("Location"))
	}
}

func TestLibraryChangeKeepsWrittenStateAndUnsubmittedTerms(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "旧词需要释义。")
	field := seedReviewTerm(t, db, id, "旧词")
	seedReviewTerm(t, db, id, "后台新增")
	if _, err := db.Exec("INSERT INTO libraries (id,name,yuque_namespace,yuque_slug) VALUES (2,'研学','ns','target')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE documents SET status='written', yuque_doc_id=7, yuque_library_id=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	stub := &pipeStub{createErr: errors.New("模拟远端失败")}
	withStub(t, stub)
	w := httptest.NewRecorder()
	path := fmt.Sprintf("/docs/%d/library?lib_id=1", id)
	form := url.Values{"library_id": {"2"}, field: {"手改释义"}}
	libraryHandler(db, testConfig())(w, reviewTestRequest(t, path, id, 0, form, false))
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther || location.Query().Get("lib_id") != "1" || location.Query().Get("error") != "" {
		t.Fatalf("library change: %d %s", w.Code, w.Header().Get("Location"))
	}
	doc, _ := getDocument(db, id)
	terms, _ := listTerms(db, id)
	if doc.LibraryID.Int64 != 2 || doc.Status != "written" || doc.YuqueLibraryID.Int64 != 1 || doc.YuqueDocID.Int64 != 7 || stub.created != 0 {
		t.Fatalf("library change modified the written document: %+v", doc)
	}
	if len(terms) != 2 || terms[0].Selected || terms[0].Explanation != "手改释义" || !terms[1].Selected {
		t.Fatalf("draft or newly added term was lost: %+v", terms)
	}
}

func TestWriteCanContinueBeforeBackgroundJob(t *testing.T) {
	db := testDB(t)
	next := seedDoc(t, db, "下一篇待审核")
	first := seedDoc(t, db, "当前审核的文章")
	field := seedReviewTerm(t, db, first, "已审阅词条")
	oldQueue := writeCh
	writeCh = make(chan writeJob, 2)
	t.Cleanup(func() { writeCh = oldQueue })
	form := url.Values{"write_intent": {"confirm"}, field: {"本次改的释义"}, "term_ids": {strings.TrimPrefix(field, "explanation_")}}
	w := httptest.NewRecorder()
	req := reviewTestRequest(t, fmt.Sprintf("/docs/%d/write?lib_id=1&per_page=1", first), first, 0, form, true)
	writeHandler(db, testConfig())(w, req)
	var response struct{ URL string }
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusAccepted {
		t.Fatalf("async write: %d %s (%v)", w.Code, w.Body.String(), err)
	}
	target, err := url.Parse(response.URL)
	if err != nil || target.Path != fmt.Sprintf("/docs/%d", next) || target.Query().Get("per_page") != "1" || target.Query().Get("lib_id") != "1" {
		t.Fatalf("next article lost filters: %s", response.URL)
	}
	select {
	case job := <-writeCh:
		if job.docID != first || len(job.anns) != 1 || job.anns[0].Explanation != "本次改的释义" {
			t.Fatalf("queued with wrong draft: %+v", job)
		}
	default:
		t.Fatal("response returned without queuing the write")
	}
	if pending, err := writePending(db, first); err != nil || !pending {
		t.Fatalf("write was not persisted: pending=%v err=%v", pending, err)
	}
	last := httptest.NewRecorder()
	writeHandler(db, testConfig())(last, reviewTestRequest(t, fmt.Sprintf("/docs/%d/write", next), next, 0, url.Values{"write_intent": {"confirm"}}, false))
	if last.Code != http.StatusSeeOther || !strings.HasPrefix(last.Header().Get("Location"), "/?done=1&") {
		t.Fatalf("native write of last article: %d %s", last.Code, last.Header().Get("Location"))
	}
}
