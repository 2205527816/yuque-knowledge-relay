package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestExtensionWriteSnapshot(t *testing.T) {
	for _, force := range []bool{false, true} {
		db := testDB(t)
		doc := seedDoc(t, db, "美国CPI变化。")
		seedReviewTerm(t, db, doc, "CPI")
		change := draftChange{ID: 1, Selected: true, Explanation: "CPI按一篮子商品计算", Extensions: []termExtension{{"一篮子", "", "一篮子是按权重选取的商品。", true, false, ""}, {"示例", "", "不要写入", false, false, ""}, {"权重", "一篮子", "权重是支出占比。", true, false, ""}}}
		if err := applyDraft(db, doc, 0, []draftChange{change}); err != nil {
			t.Fatal(err)
		}
		if force {
			db.Exec("UPDATE documents SET yuque_library_id=1,yuque_doc_id=70 WHERE id=1")
		}
		prepareSnapshot(t, db, force)
		change.Revision = 1
		change.Extensions[0].Explanation = "提交后的新手改"
		if err := applyDraft(db, doc, 0, []draftChange{change}); err != nil {
			t.Fatal(err)
		}
		jobs := loadPendingWrites(db)
		if len(jobs) != 1 || len(jobs[0].anns) != 1 {
			t.Fatal(jobs)
		}
		remote := &writebackTestYuque{docs: map[string]writebackTestDoc{}, calls: map[string]int{}, nextID: 72}
		if force {
			remote.docs["repo"] = writebackTestDoc{DocRef: DocRef{ID: 70}, Body: "已改"}
		}
		server := httptest.NewServer(remote)
		defer server.Close()
		var config Config
		config.Yuque.Token = "isolated"
		config.Yuque.BaseURL = server.URL
		config.Retention.AutoArchiveWritten = true
		processWriteJob(db, config, jobs[0])
		latest, _ := getDocument(db, doc)
		if latest.Status != "terms_ready" || latest.Retention != "active" || pendingWriteCount(db) != 0 {
			t.Fatal(latest.Status, latest.Error)
		}
		remote.mu.Lock()
		written := remote.docs["repo"].Body
		reads := remote.calls["GET repo docs"]
		remote.mu.Unlock()
		want := "CPI：CPI按一篮子商品计算。一篮子是按权重选取的商品。权重是支出占比。"
		if reads < 1 || !strings.Contains(written, want) || strings.Contains(written, "不要写入") || strings.Contains(written, "新手改") || strings.Count(written, "> ") != 1 {
			t.Fatal(written, reads)
		}
		var total int
		if err := db.QueryRow("SELECT count(*) FROM glossary").Scan(&total); err != nil || total != 0 {
			t.Fatal(total, err)
		}
	}
}

func TestExtensionSentence(t *testing.T) {
	for input, want := range map[string]string{
		"**一篮子**：CPI 计算中选定的一组商品与服务。它是统计上的样本组合。\n\n要点：\n- 价格": "一篮子是CPI 计算中选定的一组商品与服务。",
		"“一篮子”是指代表性商品。":   "一篮子是指代表性商品。",
		"「一篮子」：指一组商品":     "一篮子指一组商品。",
		"一篮子是按权重选取的一组商品。": "一篮子是按权重选取的一组商品。",
	} {
		got, err := extensionSentence("一篮子", input)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	for _, invalid := range []string{"", "CPI是一种指数。", "一篮子商品的价格上涨。", "一篮子是指。", "**一篮子**：", "一篮子是\n- 商品。", "一篮子是" + strings.Repeat("词", 200)} {
		if _, err := extensionSentence("一篮子", invalid); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestExtensionSelection(t *testing.T) {
	term := Term{Term: "CPI", Explanation: "涉及一篮子", Extensions: []termExtension{{Word: "一篮子", Explanation: "涉及权重"}}}
	if context, err := extensionContext(term, "权重", "一篮子", false); err != nil || context != "涉及权重" {
		t.Fatal(context, err)
	}
	for _, word := range []string{"权重", "CPI", "一篮子", "", strings.Repeat("词", 65)} {
		if _, err := extensionContext(term, word, "", false); err == nil {
			t.Fatal(word)
		}
	}
	db := testDB(t)
	doc := seedDoc(t, db, "CPI")
	seedReviewTerm(t, db, doc, "CPI")
	endpoint := "/docs/1/terms/1/extension"
	handler := reviewAction(db, extensionHandler(db))
	anon := httptest.NewRecorder()
	authMiddleware(db, handler).ServeHTTP(anon, httptest.NewRequest(http.MethodPost, endpoint, nil))
	if anon.Code != 401 {
		t.Fatal(anon.Code)
	}
	for _, scenario := range []struct {
		owner        int64
		id, versions string
		status       int
	}{{88, "1", `{"1":0}`, 404}, {0, "2", `{"2":0}`, 409}, {0, "1", `{"1":2}`, 409}} {
		request := reviewTestRequest(t, endpoint, doc, scenario.owner, url.Values{"draft_changes": {"[]"}, "confirmed_terms": {scenario.versions}, "confirmed_library": {"1"}, "word": {"原释义"}}, true)
		request.SetPathValue("termid", scenario.id)
		response := httptest.NewRecorder()
		handler(response, request)
		if response.Code != scenario.status {
			t.Fatal(scenario, response.Code)
		}
	}
}

func TestExtensionDraft(t *testing.T) {
	db := testDB(t)
	doc := seedDoc(t, db, "CPI增长")
	seedReviewTerm(t, db, doc, "CPI")
	first := termExtension{"一篮子", "", "一篮子涉及权重。", true, false, ""}
	second := termExtension{"权重", "一篮子", "权重是比重。", false, false, ""}
	edit := draftChange{ID: 1, Explanation: "涉及一篮子", Selected: true, Extensions: []termExtension{first, second}}
	if applyDraft(db, doc, 11, []draftChange{edit}) == nil {
		t.Fatal("foreign owner")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := applyDraft(db, doc, 0, []draftChange{edit}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(revision int64, want ...termExtension) {
		rows, err := listTerms(db, doc)
		if err != nil || len(rows) != 1 || rows[0].Revision != revision || !slices.Equal(rows[0].Extensions, want) {
			t.Fatalf("%v %+v", err, rows)
		}
	}
	check(1, first, second)
	edit.Extensions = []termExtension{first}
	if applyDraft(db, doc, 0, []draftChange{edit}) == nil {
		t.Fatal("stale replay")
	}
	edit.Revision = 1
	edit.Extensions = []termExtension{first, first}
	if applyDraft(db, doc, 0, []draftChange{edit}) == nil {
		t.Fatal("duplicate word")
	}
	check(1, first, second)
	edit.Extensions = nil
	edit.Selected = false
	if err := applyDraft(db, doc, 0, []draftChange{edit}); err != nil {
		t.Fatal(err)
	}
	check(2, first, second)
	edit.Revision = 2
	edit.Extensions = []termExtension{}
	if err := applyDraft(db, doc, 0, []draftChange{edit}); err != nil {
		t.Fatal(err)
	}
	check(3)
}
