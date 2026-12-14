package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func prepareSnapshot(t *testing.T, db *sql.DB, force bool) writeJob {
	t.Helper()
	rows, err := listTerms(db, 1)
	if err != nil {
		t.Fatal(err)
	}
	versions := map[int64]int64{}
	for _, row := range rows {
		versions[row.ID] = row.Revision
	}
	raw, _ := json.Marshal(versions)
	values := url.Values{"draft_changes": {"[]"}, "confirmed_terms": {string(raw)}, "confirmed_library": {"1"}}
	if force {
		values.Set("force", "1")
	}
	request := reviewTestRequest(t, "/docs/1/write", 1, 0, values, true)
	job, err := prepareReviewWrite(db, request, 1)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestSnapshotReopenPreservesNewDraft(t *testing.T) {
	for _, force := range []bool{false, true} {
		db := testDB(t)
		body := "机器学习 $x^2$。"
		id := seedDoc(t, db, body)
		seedReviewTerm(t, db, id, "机器学习")
		db.Exec("UPDATE documents SET yuque_library_id=1,yuque_doc_id=70 WHERE id=1")
		prepareSnapshot(t, db, force)
		if err := applyDraft(db, 1, 0, []draftChange{{ID: 1, Explanation: "稍后修改", Selected: false}}); err != nil {
			t.Fatal(err)
		}
		var path string
		if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := initDB(db); err != nil {
			t.Fatal(err)
		}
		jobs := loadPendingWrites(db)
		if len(jobs) != 1 || jobs[0].target == nil || jobs[0].force != force {
			t.Fatal(jobs)
		}
		if force {
			body = "远端已编辑"
		}
		remote := &writebackTestYuque{docs: map[string]writebackTestDoc{"repo": {DocRef: DocRef{ID: 70}, Body: body}}, calls: map[string]int{}}
		server := httptest.NewServer(remote)
		defer server.Close()
		var config Config
		config.Yuque.Token = "test-only"
		config.Yuque.BaseURL = server.URL
		config.Retention.AutoArchiveWritten = true
		processWriteJob(db, config, jobs[0])
		doc, _ := getDocument(db, id)
		terms, _ := listTerms(db, id)
		if doc.Status != "terms_ready" || doc.Retention != "active" || pendingWriteCount(db) != 0 || terms[0].Selected || terms[0].Explanation != "稍后修改" {
			t.Fatal(doc, terms)
		}
		remote.mu.Lock()
		written := remote.docs["repo"].Body
		updates := remote.calls["PUT repo docs"]
		remote.mu.Unlock()
		if updates != 1 || !strings.Contains(written, "原释义") || strings.Contains(written, "稍后修改") {
			t.Fatal(written, updates)
		}
	}
}

func TestSnapshotRejectDrift(t *testing.T) {
	for _, mutation := range []string{"UPDATE documents SET owner_id=9", "UPDATE documents SET raw_md='已被改变'", "UPDATE libraries SET yuque_slug='elsewhere'", "UPDATE documents SET yuque_doc_id=91,yuque_library_id=1", "UPDATE pending_writes SET force=0", "UPDATE pending_writes SET annotations='[]'"} {
		t.Run(mutation, func(t *testing.T) {
			db := testDB(t)
			id := seedDoc(t, db, "词语")
			seedReviewTerm(t, db, id, "词语")
			prepareSnapshot(t, db, true)
			if _, err := db.Exec(mutation); err != nil {
				t.Fatal(err)
			}
			jobs := loadPendingWrites(db)
			if len(jobs) != 1 {
				t.Fatal(jobs)
			}
			stub := &pipeStub{}
			withStub(t, stub)
			processWriteJob(db, testConfig(), jobs[0])
			if stub.updated != "" || stub.created != 0 || pendingWriteCount(db) != 0 {
				t.Fatal("changed confirmation was used")
			}
		})
	}
}

func TestProtectRetryOnlyAddsMissing(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "机器学习产生分布漂移。")
	seedReviewTerm(t, db, id, "机器学习")
	if err := applyDraft(db, id, 0, []draftChange{{ID: 1, Explanation: "手写定义", Selected: false}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE documents SET status='failed',yuque_doc_id=71,yuque_library_id=1"); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		json.NewDecoder(r.Body).Decode(&request)
		answer := "生成定义"
		for _, message := range request.Messages {
			if strings.Contains(message.Content, "terms") {
				answer = `{"terms":[{"term":"机器学习"},{"term":"分布漂移"}]}`
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": answer}}}})
	}))
	defer model.Close()
	original := cfg
	defer func() { cfg = original }()
	cfg = testConfig()
	cfg.LLM.BaseURL = model.URL
	cfg.LLM.ExplainModel = "test"
	cfg.Limits.Floor = 2
	cfg.Limits.HardCap = 10
	for range 2 {
		if _, err := retryDocument(db, cfg, id); err != nil {
			t.Fatal(err)
		}
		rows, err := listTerms(db, id)
		if err != nil || len(rows) != 2 || rows[0].Selected || rows[0].Explanation != "手写定义" || rows[0].Revision != 1 || rows[1].Term != "分布漂移" {
			t.Fatal(rows, err)
		}
	}
}

func TestSnapshotRequiresReadback(t *testing.T) {
	db := testDB(t)
	seedDoc(t, db, "一个词")
	job := prepareSnapshot(t, db, false)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.Write([]byte(`{"data":{"id":1}}`))
			return
		}
		w.Write([]byte(`{"data":{"id":1,"format":"markdown","body":"错误正文"}}`))
	}))
	defer server.Close()
	var config Config
	config.Yuque.Token = "test-only"
	config.Yuque.BaseURL = server.URL
	config.Retention.AutoArchiveWritten = true
	processWriteJob(db, config, job)
	doc, _ := getDocument(db, 1)
	if doc.Status != "failed" || doc.Retention != "active" || !strings.Contains(doc.Error.String, "核对正文") {
		t.Fatal(doc)
	}
}
