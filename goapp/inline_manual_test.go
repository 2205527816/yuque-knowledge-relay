package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const motionWord = "prefers-reduced-motion"

func TestInlineManualPlacement(t *testing.T) {
	body := "## 标题 `prefers-reduced-motion`\n\n```js\nmatchMedia('(prefers-reduced-motion: reduce)')\n```\n\n窄屏和触屏设备不隐藏系统光标。尊重 `prefers-reduced-motion` 同时意味着用户选择减少动效。\n\n后文提到 prefers-reduced-motion。"
	match := matchManual(body, motionWord, []Term{{Term: "光标", Explanation: "相关 " + motionWord}})
	if match.Level != 1 || !strings.Contains(match.Context, "尊重") || match.Position != strings.Index(body, "尊重 `")+len("尊重 `") {
		t.Fatalf("wrong match %+v", match)
	}
	rendered, missing := renderMarkdown(body, []Annotation{{Term: "光标", Explanation: "指针"}, {Term: motionWord, Manual: true, Explanation: "减少动效"}}, true)
	if len(missing) != 0 || !strings.Contains(rendered, "尊重 ***`prefers-reduced-motion`*** 同时") || strings.Count(rendered, "> "+motionWord+"：") != 1 || strings.Index(rendered, "> 光标：") > strings.Index(rendered, "> "+motionWord+"：") {
		t.Fatal(rendered, missing)
	}
	html := string(markdownToHTML(rendered, ""))
	if !strings.Contains(html, "<code>"+motionWord+"</code>") || strings.Contains(html, "***") {
		t.Fatal(html)
	}
}
func TestInlineManualBoundaries(t *testing.T) {
	for _, body := range []string{"# `API`", "    API", "```\nAPI\n```", "`API_KEY`", "`OpenAPI`", "[文](https://host/API)", "![`API`](x)", "$API$"} {
		if matchManual(body, "API", nil).Level != 0 {
			t.Error(body)
		}
	}
	if matchManual("正文", "API", []Term{{ID: 3, Term: "接口", Explanation: "接口指 `API`。"}}).Level != 2 {
		t.Fatal("missing inline definition")
	}
	if len(locateTerms("正文 `API`", []string{"API"})) != 0 {
		t.Fatal("AI must skip code")
	}
	for _, body := range []string{"正文 `API`。", "正文 `` API ``。", "正文 `window.API()`。", "正文 `API 和 CSS`。"} {
		anns := []Annotation{{Term: "API", Manual: true, Explanation: "接口"}}
		if strings.Contains(body, "CSS") {
			anns = append(anns, Annotation{Term: "CSS", Manual: true, Explanation: "样式"})
		}
		result, missing := renderMarkdown(body, anns, true)
		if len(missing) != 0 || strings.Count(result, "***") != 2 || !strings.Contains(strings.ReplaceAll(result, "***", ""), body) || strings.Contains(string(markdownToHTML(result, "")), "***") {
			t.Error(result, missing)
		}
	}
}
func TestInlineManualRequestAndPreview(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "正文尊重 `prefers-reduced-motion` 设置。")
	form := url.Values{"term": {motionWord}, "explanation": {"减少动效"}, "locate": {"1"}, "draft_changes": {"[]"}, "confirmed_terms": {"{}"}, "confirmed_library": {"1"}, "local_term": {"1"}}
	handler := reviewAction(db, addTermHandler(db, testConfig()))
	post := func() string {
		response := httptest.NewRecorder()
		handler(response, reviewTestRequest(t, "/docs/1/terms/add", id, 0, form, true))
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	location := post()
	var placement manualMatch
	if json.Unmarshal([]byte(location), &placement) != nil || placement.Level != 1 {
		t.Fatal(location)
	}
	form.Del("locate")
	form.Set("location", location)
	post()
	rows, err := listTerms(db, id)
	if err != nil || len(rows) != 1 || !rows[0].Manual {
		t.Fatal(rows, err)
	}
	response := httptest.NewRecorder()
	previewHandler(db, testConfig())(response, reviewTestRequest(t, "/docs/1/preview", id, 0, url.Values{"term_ids": {fmt.Sprint(rows[0].ID)}}, false))
	html := response.Body.String()
	if !strings.Contains(html, "<code>"+motionWord+"</code>") || !strings.Contains(html, "减少动效") || !strings.Contains(html, "<strong>") {
		t.Fatal(html)
	}
}

func TestInlineManualNoSpaces(t *testing.T) {
	body := "使用`API`设置"
	rendered, _ := renderMarkdown(body, []Annotation{{Term: "API", Manual: true, Explanation: "接口"}}, true)
	html := string(markdownToHTML(rendered, ""))
	if !strings.Contains(html, "<strong>") || strings.Contains(html, "***") {
		t.Fatal(html)
	}
}
