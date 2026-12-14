package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportAndRetryRequireWriteButton(t *testing.T) {
	db := testDB(t)
	oldRoot, oldCfg, oldClients, oldQueue := rootDir, cfg, clientsFor, writeCh
	t.Cleanup(func() { rootDir, cfg, clientsFor, writeCh = oldRoot, oldCfg, oldClients, oldQueue })
	rootDir = t.TempDir()
	if err := os.Mkdir(profilesDir(), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range testLibraryNames() {
		if err := os.WriteFile(filepath.Join(profilesDir(), name+".md"), []byte("测试库"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model    string
			Messages []map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		answer := "测试释义。"
		if input.Model == "classify" {
			answer = testClassificationJSON("数理", "编程", "leaf", 0.90, 0.86)
		} else if strings.Contains(input.Messages[1]["content"], "context_sentence") {
			answer = `{"terms":[{"term":"测试词","importance":1}]}`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": answer}}}})
	}))
	defer mock.Close()
	cfg = testConfig()
	cfg.Classify.BodyChars = 200
	cfg.Limits.Floor = 1
	cfg.Limits.HardCap = 1
	cfg.LLM.BaseURL = mock.URL
	cfg.LLM.ClassifyModel = "classify"
	cfg.LLM.ExplainModel = "explain"
	writeCh = make(chan writeJob, 2)
	stub := &pipeStub{}
	stub.remote = RemoteDoc{ID: 100, Format: "markdown", Body: &stub.createdBody}
	calls := 0
	clientsFor = func(Config) YuqueClient { calls++; return stub }
	path := filepath.Join(rootDir, "新文章.md")
	if err := os.WriteFile(path, []byte("一篇包含测试词的文章。"), 0600); err != nil {
		t.Fatal(err)
	}
	id, created, err := importFile(db, cfg, path)
	if err != nil || !created {
		t.Fatal(err)
	}
	checkLocal := func() {
		t.Helper()
		doc, err := getDocument(db, id)
		if err != nil || doc.YuqueDocID.Valid || doc.Status != "terms_ready" || calls != 0 || len(writeCh) != 0 || pendingWriteCount(db) != 0 {
			t.Fatal(doc, err, calls)
		}
	}
	if err := processDocument(db, cfg, id); err != nil {
		t.Fatal(err)
	}
	checkLocal()
	if _, err := retryDocument(db, cfg, id); err != nil {
		t.Fatal(err)
	}
	checkLocal()
	rows, err := listTerms(db, id)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	form := url.Values{"draft_changes": {"[]"}, "confirmed_terms": {fmt.Sprintf(`{"%d":%d}`, rows[0].ID, rows[0].Revision)}, "confirmed_library": {"1"}}
	post := func(action string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := reviewTestRequest(t, "/docs/1/"+action, id, 0, form, true)
		reviewAction(db, handler)(response, request)
		return response
	}
	if res := post("save", saveHandler(db)); res.Code >= 400 {
		t.Fatal(res.Body.String())
	}
	checkLocal()
	if res := post("write", writeHandler(db, cfg)); res.Code < 400 || !strings.Contains(res.Body.String(), "未确认写回") {
		t.Fatal(res.Body.String())
	}
	checkLocal()
	form.Set("write_intent", "confirm")
	if res := post("write", writeHandler(db, cfg)); res.Code != 202 || len(writeCh) != 1 {
		t.Fatal(res.Code, res.Body.String())
	}
	processWriteJob(db, cfg, <-writeCh)
	doc, err := getDocument(db, id)
	if err != nil || doc.Status != "written" || stub.created != 1 || stub.prepended != 1 || !strings.Contains(stub.createdBody, "测试释义") {
		t.Fatal(err, doc, stub)
	}
}
