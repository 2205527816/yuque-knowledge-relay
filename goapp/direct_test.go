package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLiveDirect(t *testing.T) {
	if os.Getenv("KR_LIVE_DIRECT") != "1" {
		t.Skip()
	}
	client := httpClient("", 4*time.Second)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	for _, word := range []string{"部署", "狭邪", "线性回归", "强化学习", "RL", "Transformer", "增量备份", "Kubernetes", "Deployment", "Vue"} {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			lib := "文史"
			if word == "RL" {
				lib = "数理"
			}
			target := routeDirect(word, "奖励 注意力 组件 Pod", lib, "")
			start := time.Now()
			hit := fetchDirect(client, target)
			t.Log(target.label, time.Since(start), hit.text)
			if !strings.HasSuffix(hit.text, "。") {
				t.Fail()
			}
		})
	}
}
func TestDirectRouting(t *testing.T) {
	for _, example := range []struct{ word, sentence, library, kind, label string }{
		{"Deployment", "Deployment 更新 Pod", "编程", "", "Kubernetes 中文"}, {"Deployment", "实验输入前缀 Deployment 提到 Pod", "编程", "", ""}, {"Deployment", "上线", "编程", "", ""}, {"RL", "RL 的奖励函数", "数理", "", "IBM 中文"}, {"RL", "RL 电路", "数理", "", ""}, {"Transformer", "电影模型", "娱乐", "", ""}, {"Transformer", "注意力机制", "浪潮", "", "AWS 中文"}, {"Vue", "组件", "SimpRead待定", "", "Vue 中文"}, {"部署", "部署服务器", "编程", "", ""}, {"狭邪", "狭邪", "文史", "术语", "汉典"}, {"某某", "某某", "文史", "人名", ""}, {"某某", "某某", "经营", "", ""}, {"强化学习", "强化学习", "人物", "", "AWS 中文"}} {
		if got := routeDirect(example.word, example.sentence, example.library, example.kind); got.label != example.label || got.budget > 4*time.Second {
			t.Errorf("%+v => %+v", example, got)
		}
	}
}
func TestDirectExtraction(t *testing.T) {
	target := routeDirect("僭越", "", "文史", "")
	page := "<section id=xxjs><div class=xxjs-reading__word>僭越</div><div class=xxjs-item__def><span class=xxjs-pos-badge>动</span>超越本分。</div></section><div class=xxjs-item__def>同音词。</div>"
	if got := parseDirect(target, strings.NewReader(page)); got != "僭越：超越本分。" {
		t.Fatal(got)
	}
	if parseDirect(target, strings.NewReader(strings.ReplaceAll(page, "僭越", "其他"))) != "" || parseDirect(targets["linear"], strings.NewReader("<p>线性回归是预测</p>")) != "" || originLabel("https://zdic.net.evil.invalid/hans/部署") != "" {
		t.Fatal("invalid source accepted")
	}
}
func TestDirectDedupAndFallback(t *testing.T) {
	var calls, models atomic.Int32
	client := &http.Client{Transport: searchTestTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.URL.String() != targets["k8s"].address {
			t.Error(req.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("<div class=td-content><div class=lead>Kubernetes 是一个用于管理容器化工作负载的开源平台。</div></div>"))}, nil
	})}
	hits := queryDirect(client, []Candidate{{Term: "k8s"}, {Term: "Kubernetes"}, {Term: "RL"}}, "编程")
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		models.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"content":"模型回退。"}}]}`)
	}))
	defer mock.Close()
	llm := newLLM(mock.URL, "", "fixture")
	for i, hit := range hits {
		value, source, err := explainTerm("测试", "", hit, llm)
		if err != nil || value == "" {
			t.Fatal(err)
		}
		if i < 2 && (models.Load() != 0 || source["origin"] != targets["k8s"].address) {
			t.Fatal(source)
		}
		if i == 2 && source["llm_fallback"] != true {
			t.Fatal(source)
		}
	}
	if calls.Load() != 1 || models.Load() != 1 {
		t.Fatal(calls.Load(), models.Load())
	}
}
func TestDirectTimeoutAndPause(t *testing.T) {
	var calls int
	client := &http.Client{Transport: searchTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	target := targets["vue"]
	target.budget = 5 * time.Millisecond
	defer delete(sourceStates, target.label)
	for range 4 {
		if fetchDirect(client, target).text != "" {
			t.Fatal("unexpected hit")
		}
	}
	if calls != 3 {
		t.Fatal(calls)
	}
}
func TestManualIgnoresExistingGlossary(t *testing.T) {
	db := testDB(t)
	doc := seedDoc(t, db, "正文中的新词语。")
	if _, err := db.Exec("INSERT INTO glossary(owner_id,term,library_id,explanation) VALUES(0,'新词语',1,'历史释义')"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"content":"全新释义。"}}]}`)
	}))
	defer mock.Close()
	old := cfg
	defer func() { cfg = old }()
	cfg.Explain.Online = false
	cfg.LLM.BaseURL = mock.URL
	cfg.LLM.ExplainModel = "fixture"
	handler := reviewAction(db, addTermHandler(db, testConfig()))
	form := url.Values{"local_term": {"1"}, "term": {"新词语"}, "draft_changes": {"[]"}, "confirmed_library": {"1"}, "confirmed_terms": {"{}"}, "locate": {"1"}}
	post := func() string {
		request := reviewTestRequest(t, "/docs/1/terms/add", doc, 0, form, true)
		response := httptest.NewRecorder()
		handler(response, request)
		if response.Code != 200 {
			t.Fatal(response.Body.String())
		}
		return response.Body.String()
	}
	location := post()
	form.Del("locate")
	form.Set("location", location)
	card := post()
	if calls.Load() != 1 || !strings.Contains(card, "全新释义") || strings.Contains(card, "历史释义") {
		t.Fatal(card)
	}
	var oldValue string
	if err := db.QueryRow("SELECT explanation FROM glossary").Scan(&oldValue); err != nil || oldValue != "历史释义" {
		t.Fatal(oldValue, err)
	}
}
func TestLiveDirectFlow(t *testing.T) {
	if os.Getenv("KR_LIVE_DIRECT") != "1" {
		t.Skip()
	}
	db := testDB(t)
	doc := seedDoc(t, db, `# Deployment 实验输入前缀

Deployment 为 Pod 提供更新。另一个实验正在进行。`)
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"terms\":[{\"term\":\"Deployment\",\"importance\":1}]}"}}]}`)
	}))
	defer mock.Close()
	old := cfg
	defer func() { cfg = old }()
	cfg.Explain.Online = true
	cfg.LLM.BaseURL = mock.URL
	cfg.LLM.ExplainModel = "fixture"
	c := testConfig()
	c.Limits.Floor = 1
	c.Limits.HardCap = 1
	if count, err := prepareTerms(db, c, doc, nil); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	rows, err := listTerms(db, doc)
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Explanation, "ReplicaSet") || len(rows[0].Extensions) != 0 || toViewTerm(rows[0]).Origin != targets["deployment"].address || calls.Load() != 1 {
		t.Fatal(rows, err, calls.Load())
	}
	if _, err = db.Exec("update terms set explanation='这是狭邪的语境。'"); err != nil {
		t.Fatal(err)
	}
	cfg.LLM.BaseURL = ""
	cfg.LLM.ExplainModel = ""
	handler := reviewAction(db, addTermHandler(db, c))
	form := url.Values{"local_term": {"1"}, "term": {"狭邪"}, "draft_changes": {"[]"}, "confirmed_library": {"1"}, "confirmed_terms": {`{"1":0}`}, "locate": {"1"}}
	post := func() string {
		request := reviewTestRequest(t, "/docs/1/terms/add", doc, 0, form, true)
		response := httptest.NewRecorder()
		handler(response, request)
		if response.Code != 200 {
			t.Fatal(response.Body.String())
		}
		return response.Body.String()
	}
	location := post()
	form.Del("locate")
	form.Set("location", location)
	card := post()
	rows, err = listTerms(db, doc)
	if err != nil || len(rows[0].Extensions) != 1 || rows[0].Extensions[0].Origin != hanBase+"狭邪" || calls.Load() != 1 {
		t.Fatal(card, err, calls.Load())
	}
}
