package main

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
)

type directTarget struct {
	label, address, anchor, check string
	budget                        time.Duration
}
type definition struct{ text, origin string }

const hanBase = "https://zdic.net/hans/"

var hanWord = regexp.MustCompile("^[\\p{Han}]{2,4}$")
var targets = map[string]directTarget{
	"linear":      {"AWS 中文", "https://aws.amazon.com/cn/what-is/linear-regression/", "线性回归是", "预测", 2 * time.Second},
	"rl":          {"AWS 中文", "https://aws.amazon.com/cn/what-is/reinforcement-learning/", "强化学习", "决策", 2 * time.Second},
	"agent":       {"IBM 中文", "https://www.ibm.com/cn-zh/think/topics/reinforcement-learning", "强化学习", "智能体", 3500 * time.Millisecond},
	"transformer": {"AWS 中文", "https://aws.amazon.com/cn/what-is/transformers-in-artificial-intelligence/", "转换器是", "神经网络", 2 * time.Second},
	"backup":      {"AWS 中文", "https://aws.amazon.com/cn/compare/the-difference-between-incremental-differential-and-other-backups/", "增量备份仅", "数据", 2 * time.Second},
	"k8s":         {"Kubernetes 中文", "https://kubernetes.io/zh-cn/docs/concepts/overview/", "Kubernetes 是", "容器化", 3 * time.Second},
	"deployment":  {"Kubernetes 中文", "https://kubernetes.io/zh-cn/docs/concepts/workloads/controllers/deployment/", "一个 Deployment", "ReplicaSet", 3 * time.Second},
	"vue":         {"Vue 中文", "https://cn.vuejs.org/guide/introduction", "Vue", "JavaScript 框架", 4 * time.Second},
}

func originLabel(address string) string {
	for _, t := range targets {
		if address == t.address {
			return t.label
		}
	}
	if word, ok := strings.CutPrefix(address, hanBase); ok && hanWord.MatchString(word) {
		return "汉典"
	}
	return ""
}

func containsCue(s string, cues ...string) bool {
	for _, cue := range cues {
		if strings.Contains(s, cue) {
			return true
		}
	}
	return false
}

func directContext(word, paragraph string) string {
	left, right, found := strings.Cut(paragraph, word)
	if !found {
		return ""
	}
	const boundaries = "。！？!?；;\n"
	if index := strings.LastIndexAny(left, boundaries); index >= 0 {
		_, width := utf8.DecodeRuneInString(left[index:])
		left = left[index+width:]
	}
	if index := strings.IndexAny(right, boundaries); index >= 0 {
		right = right[:index]
	}
	return left + word + right
}

func routeDirect(word, sentence, library, kind string) directTarget {
	s := strings.ToLower(sentence)
	tech := containsCue(library, "编程", "数理", "浪潮", "研学", "技法")
	switch strings.ToLower(word) {
	case "线性回归", "linear regression":
		return targets["linear"]
	case "增量备份", "incremental backup":
		return targets["backup"]
	case "kubernetes", "k8s":
		return targets["k8s"]
	case "deployment":
		if !containsCue(s, "特殊标记", "输入前缀", "实验", "占位符") && containsCue(s, "pod", "replicaset", "集群", "副本", "kubernetes", "k8s") {
			return targets["deployment"]
		}
	case "vue.js", "vuejs":
		return targets["vue"]
	case "vue":
		if library == "编程" || containsCue(s, "框架", "组件", "前端", "javascript", "响应式", "vue.js") {
			return targets["vue"]
		}
	case "transformer", "transformers":
		if !containsCue(s, "变压器", "电压", "电力", "电影", "变形金刚") && containsCue(s, "模型", "注意力", "神经网络", "架构", "深度学习", "大语言", "编码器", "llm") {
			return targets["transformer"]
		}
	case "rl", "强化学习", "reinforcement learning":
		if strings.EqualFold(word, "rl") && !containsCue(s, "奖励", "回报", "强化学习", "reward") {
			return directTarget{}
		}
		if library == "数理" {
			return targets["agent"]
		}
		return targets["rl"]
	default:
		if !hanWord.MatchString(word) || containsCue(kind, "人名", "人物", "地名", "机构", "品牌", "专名", "产品", "缩写", "专业术语", "事件", "技术", "组织", "专有") || containsCue(word, "公司", "大学", "协会", "集团", "算法", "模型", "协议", "系统", "定理", "主义", "基金", "银行", "指数") {
			return directTarget{}
		}
		if word == "部署" && (tech || containsCue(s, "服务器", "容器", "上线", "代码", "集群", "应用", "云端")) {
			return directTarget{}
		}
		switch word {
		case "部署", "狭邪", "僭越", "矫枉过正", "祛魅":
		default:
			if kind == "术语" || !containsCue(kind, "成语", "古语", "词语", "俗语", "典故") && !containsCue(library, "文史", "冗谈", "奇偶", "技法", "研学", "功利") {
				return directTarget{}
			}
		}
		return directTarget{"汉典", hanBase + word, word, "", 1500 * time.Millisecond}
	}
	return directTarget{}
}

func parseDirect(t directTarget, reader io.Reader) string {
	page, err := goquery.NewDocumentFromReader(reader)
	if err != nil {
		return ""
	}
	page.Find("script,style,noscript,nav,footer,aside").Remove()
	if t.label == "汉典" {
		section := page.Find("#xxjs")
		if section.Find(".xxjs-reading__word").Length() != 1 || squash(section.Find(".xxjs-reading__word").Text()) != t.anchor {
			return ""
		}
		section.Find(".xxjs-pos-badge").Remove()
		var senses []string
		section.Find(".xxjs-item__def").Each(func(_ int, node *goquery.Selection) {
			value := strings.TrimRight(squash(node.Text()), "。；")
			if utf8.RuneCountInString(value) >= 2 && !containsCue(value, "参见", "见“", "同“", "……", "...", "登录", "暂无", "人名", "地名", "姓氏") {
				senses = append(senses, value)
			}
		})
		if len(senses) == 0 || len(senses) > 2 {
			return ""
		}
		value := t.anchor + "：" + strings.Join(senses, "；") + "。"
		if utf8.RuneCountInString(value) <= 180 {
			return value
		}
		return ""
	}
	answer := ""
	page.Find("p,li,td,.td-content > .lead").EachWithBreak(func(_ int, node *goquery.Selection) bool {
		text := squash(node.Text())
		start := strings.Index(text, t.anchor)
		if start < 0 {
			return true
		}
		value, _, ok := strings.Cut(text[start:], "。")
		if !ok || !strings.Contains(value, t.check) || utf8.RuneCountInString(value) > 180 || containsCue(value, "？", "?", "…", "...", "点击", "登录") {
			return true
		}
		if t.anchor == "Vue" && !strings.Contains(value, "用于构建用户界面") {
			return true
		}
		if t.anchor == "强化学习" && !strings.Contains(value, "是一种") {
			return true
		}
		answer = value + "。"
		return false
	})
	return answer
}

var directSlots = make(chan struct{}, 3)

type sourceHealth struct {
	failures int
	retry    time.Time
}

var healthMu sync.Mutex
var sourceStates = map[string]sourceHealth{}

func fetchDirect(client *http.Client, t directTarget) definition {
	ctx, cancel := context.WithTimeout(context.Background(), t.budget)
	defer cancel()
	select {
	case directSlots <- struct{}{}:
		defer func() { <-directSlots }()
	case <-ctx.Done():
		return definition{}
	}
	healthMu.Lock()
	state := sourceStates[t.label]
	healthMu.Unlock()
	if time.Now().Before(state.retry) {
		return definition{}
	}
	failed := true
	defer func() {
		healthMu.Lock()
		defer healthMu.Unlock()
		state := sourceStates[t.label]
		if failed {
			state.failures++
			if state.failures >= 3 {
				state = sourceHealth{retry: time.Now().Add(time.Minute)}
			}
		} else {
			state = sourceHealth{}
		}
		sourceStates[t.label] = state
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", t.address, nil)
	if err != nil || originLabel(t.address) == "" {
		return definition{}
	}
	req.Header.Set("User-Agent", bingUA)
	resp, err := client.Do(req)
	if err != nil {
		return definition{}
	}
	defer resp.Body.Close()
	failed = resp.StatusCode != 404 && resp.StatusCode != 200
	if resp.StatusCode != 200 {
		return definition{}
	}
	value := parseDirect(t, io.LimitReader(resp.Body, 4<<20))
	if value == "" || ctx.Err() != nil {
		return definition{}
	}
	return definition{value, t.address}
}

func batchDirect(items []Candidate, library string) []definition {
	out := make([]definition, len(items))
	if !cfg.Explain.Online {
		return out
	}
	client := httpClient(cfg.Explain.Proxy, 4*time.Second)
	defer client.CloseIdleConnections()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }
	return queryDirect(client, items, library)
}

func queryDirect(client *http.Client, items []Candidate, library string) []definition {
	out := make([]definition, len(items))
	groups := map[directTarget][]int{}
	var jobs []directTarget
	for i, item := range items {
		t := routeDirect(item.Term, directContext(item.Term, item.ContextSentence), library, item.Type)
		if t.address != "" {
			if groups[t] == nil {
				jobs = append(jobs, t)
			}
			groups[t] = append(groups[t], i)
		}
	}
	queue := make(chan directTarget, len(jobs))
	for _, job := range jobs {
		queue <- job
	}
	close(queue)
	var workers sync.WaitGroup
	for range min(3, len(jobs)) {
		workers.Go(func() {
			for job := range queue {
				result := fetchDirect(client, job)
				for _, i := range groups[job] {
					out[i] = result
				}
			}
		})
	}
	workers.Wait()
	return out
}

func candidateDefinitions(items []Candidate, doc Document) []definition {
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = item.Term
	}
	matches := bodyMatches(doc.RawMD, names)
	for i, item := range items {
		if line := matches[item.Term].Context; line != "" {
			items[i].ContextSentence = directContext(item.Term, line)
			continue
		}
		if item.ContextSentence == "" || !strings.Contains(item.ContextSentence, item.Term) || !strings.Contains(doc.RawMD, item.ContextSentence) {
			items[i].ContextSentence = sentenceFor(item.Term, doc.RawMD)
		}
	}
	return batchDirect(items, doc.LibraryName)
}

func lookupDirect(word, sentence, library string) definition {
	return batchDirect([]Candidate{{Term: word, ContextSentence: sentence}}, library)[0]
}

func explainTerm(word, sentence string, hit definition, llm *LLM) (string, map[string]any, error) {
	if hit.text != "" {
		return hit.text, map[string]any{"origin": hit.origin}, nil
	}
	if llm == nil {
		var err error
		llm, err = llmFromConfig("explain_model")
		if err != nil {
			return "", nil, err
		}
	}
	value, err := composeExplanation(word, sentence, nil, nil, llm)
	return value, map[string]any{"llm_fallback": true}, err
}

func explainSupplement(doc Document, parent Term, word, sentence string) (string, string, error) {
	hit := lookupDirect(word, sentence, doc.LibraryName)
	if hit.text != "" {
		if !strings.Contains(hit.text, word) {
			return word + "：" + hit.text, hit.origin, nil
		}
		return hit.text, hit.origin, nil
	}
	model, err := llmFromConfig("explain_model")
	if err != nil {
		return "", "", err
	}
	value, err := composeExtension(model, parent, word, sentence, doc.RawMD)
	return value, "model", err
}
