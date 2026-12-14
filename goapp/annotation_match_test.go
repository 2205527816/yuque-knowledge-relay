package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestManualPriority(t *testing.T) {
	rows := []Term{{ID: 1, Term: "甲", Explanation: "涉及目标", Edited: true}, {ID: 2, Term: "乙", Explanation: "涉及例子", Extensions: []termExtension{{Word: "例子", Explanation: "例子是有关目标的事物"}}}, {ID: 3, Term: "丙", Explanation: "也涉及目标"}, {ID: 4, Term: "丁", Explanation: "涉及目标"}}
	for _, scenario := range []struct {
		body         string
		count, level int
		parent       int64
	}{{"正文目标", 4, 1, 0}, {"# 目标", 4, 2, 3}, {"## 目标", 2, 3, 2}, {"目标\n===", 1, 4, 1}, {"[文](https://example.com/目标)", 0, 0, 0}, {"![目标](image)", 0, 0, 0}, {"<img alt='目标'>", 0, 0, 0}, {"# 目标", 0, 0, 0}, {"## 目标", 0, 0, 0}, {"标题\n---", 0, 0, 0}} {
		result := matchManual(scenario.body, "目标", rows[:scenario.count])
		if result.Level != scenario.level || result.Parent != scenario.parent {
			t.Errorf("%+v %+v", scenario, result)
		}
	}
	for _, body := range []string{"普通目标", "- 列表目标", "> 引用目标", "| 名称 |\n|---|\n|目标|", "[目标](url)"} {
		rendered, missing := renderMarkdown(body, []Annotation{{Term: "目标", Manual: true, Explanation: "主释义", Extensions: []string{"次级解释。"}}}, true)
		if len(missing) > 0 || !strings.Contains(rendered, "***目标***") || !strings.Contains(rendered, "主释义。次级解释。") || strings.Contains(rendered, "***次级") {
			t.Error(body, rendered, missing)
		}
	}
	if matchManual("", "例子", []Term{{Term: "甲", Extensions: rows[1].Extensions}}).Level != 0 {
		t.Fatal("matched name")
	}
	if matchManual("", "目标", []Term{{Term: "甲", Extensions: []termExtension{{Word: "子", Explanation: "变化目标", Edited: true}}}}).Level != 4 {
		t.Fatal("edited child")
	}
}
func TestManualFiveLevels(t *testing.T) {
	db := testDB(t)
	doc := seedDoc(t, db, "正文主词")
	seedReviewTerm(t, db, doc, "主词")
	if _, err := db.Exec("update terms set explanation='涉及甲词'"); err != nil {
		t.Fatal(err)
	}
	words := []string{"甲词", "乙词", "丙词", "丁词", "戊词", "己词"}
	mock := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct{ Messages []struct{ Content string } }
		json.NewDecoder(request.Body).Decode(&payload)
		var input map[string]string
		json.Unmarshal([]byte(payload.Messages[1].Content), &input)
		for index, word := range words[:5] {
			if input["待解释词"] == word {
				fmt.Fprintf(writer, `{"choices":[{"message":{"content":"%s是含有%s的解释。"}}]}`, word, words[index+1])
				return
			}
		}
		writer.WriteHeader(400)
	}))
	defer mock.Close()
	old := cfg
	defer func() { cfg = old }()
	cfg.LLM.BaseURL = mock.URL
	cfg.LLM.ExplainModel = "fixture"
	handler := reviewAction(db, addTermHandler(db, testConfig()))
	for index, word := range words[:5] {
		form := url.Values{"local_term": {"1"}, "term": {word}, "draft_changes": {"[]"}, "confirmed_library": {"1"}, "confirmed_terms": {fmt.Sprintf(`{"1":%d}`, index)}, "locate": {"1"}}
		post := func() string {
			request := reviewTestRequest(t, "/docs/1/terms/add", doc, 0, form, true)
			response := httptest.NewRecorder()
			handler(response, request)
			if response.Code != 200 {
				t.Fatal(index, response.Code, response.Body.String())
			}
			return response.Body.String()
		}
		location := post()
		form.Del("locate")
		form.Set("location", location)
		card := post()
		if !strings.Contains(card, word) || strings.Contains(card, "extend-word") {
			t.Fatal(card)
		}
		rows, err := listTerms(db, doc)
		if err != nil || len(rows[0].Extensions) != index+1 || rows[0].Revision != int64(index+1) {
			t.Fatal(err, rows)
		}
		if !matchManual("正文主词", word, rows).Existing {
			t.Fatal("duplicate", word)
		}
	}
}

func TestManualMigrationAndEdits(t *testing.T) {
	db := testDB(t)
	doc := seedDoc(t, db, "正文主词")
	seedReviewTerm(t, db, doc, "主词")
	if _, err := db.Exec("ALTER TABLE term_extensions DROP COLUMN origin; ALTER TABLE term_extensions DROP COLUMN edited"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO term_extensions(term_id,position,word,source_word,explanation,selected) VALUES(1,0,'子词','','子词是原解释',1)"); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := initDB(db); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := listTerms(db, doc)
	if err != nil || len(rows) != 1 || len(rows[0].Extensions) != 1 || rows[0].Extensions[0].Edited {
		t.Fatal(err, rows)
	}
	change := draftChange{ID: 1, Selected: true, Explanation: "涉及子词和主改词", Extensions: rows[0].Extensions}
	change.Extensions[0].Explanation = "子词是含有次改词的解释"
	change.Extensions[0].Edited = true
	if err = applyDraft(db, doc, 0, []draftChange{change}); err != nil {
		t.Fatal(err)
	}
	rows, err = listTerms(db, doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"主改词", "次改词"} {
		if matchManual("正文主词", word, rows).Level != 4 {
			t.Fatal(word, rows)
		}
	}
	change.Revision = 1
	change.Extensions[0].Edited = false
	change.Extensions[0].Explanation = "子词是重生成结果"
	if err = applyDraft(db, doc, 0, []draftChange{change}); err != nil {
		t.Fatal(err)
	}
	rows, err = listTerms(db, doc)
	if err != nil || matchManual("正文主词", "重生成", rows).Level != 3 || matchManual("正文主词", "次改词", rows).Level != 0 {
		t.Fatal(rows, err)
	}
}
