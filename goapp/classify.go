package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const classifySystem = "你是中文知识库中转站的二级分类器。十五个语雀库按六个同图标中类组织。先比较六个中类领头库的主要方法，再在选中的中类内部比较同级小类。不要把十五个库当成平面标签竞争。先判断中类，再判断同中类小类。只要非领头库与文章正文或明确语境存在实际关联，即使只是次要线索，也优先归入该非领头库，不要求它成为全文主轴或达到高小类置信度。只有同中类所有非领头库都没有实际关联时，才回落领头库。孤立关键词不能单独构成关联。中类无法确认时进入待定。输出必须符合指定 JSON 结构。"

type Profile struct {
	Name        string
	Description string
}

type TaxonomyGroup struct {
	Name    string
	Leader  string
	Members []string
}

var classificationGroups = []TaxonomyGroup{
	{Name: "文史", Leader: "文史", Members: []string{"文史", "策论", "四方"}},
	{Name: "时评", Leader: "时评", Members: []string{"时评", "浪潮"}},
	{Name: "数理", Leader: "数理", Members: []string{"数理", "编程"}},
	{Name: "技法", Leader: "技法", Members: []string{"技法", "人物"}},
	{Name: "娱乐", Leader: "娱乐", Members: []string{"娱乐", "冗谈", "奇偶"}},
	{Name: "研学", Leader: "研学", Members: []string{"研学", "功利", "经营"}},
}

type classificationScore struct {
	Library string  `json:"library"`
	Score   float64 `json:"score"`
	Reason  string  `json:"reason"`
}

type classificationConfidence struct {
	Middle  float64 `json:"middle"`
	Library float64 `json:"library"`
}

type ClassificationResult struct {
	MiddleClass   string
	Library       string
	MiddleReason  string
	LibraryReason string
	Fallback      string
	Confidence    classificationConfidence
	Scores        map[string]float64
}

func classificationGroup(name string) (TaxonomyGroup, bool) {
	for _, group := range classificationGroups {
		if group.Name == name {
			return group, true
		}
	}
	return TaxonomyGroup{}, false
}

func taxonomyText(profiles []Profile) string {
	byName := make(map[string]Profile, len(profiles))
	for _, profile := range profiles {
		byName[profile.Name] = profile
	}
	var builder strings.Builder
	for _, group := range classificationGroups {
		builder.WriteString("## 中类：")
		builder.WriteString(group.Name)
		builder.WriteString("（领头库：")
		builder.WriteString(group.Leader)
		builder.WriteString("）\n")
		builder.WriteString("先用领头库的定位判断文章是否采用这一中类的方法，再在同中类小类中分流。\n")
		builder.WriteString("同中类小类：")
		builder.WriteString(strings.Join(group.Members, "、"))
		for _, name := range group.Members {
			profile, ok := byName[name]
			if !ok {
				continue
			}
			builder.WriteString("\n### 小类：")
			builder.WriteString(profile.Name)
			builder.WriteString("\n")
			builder.WriteString(strings.TrimSpace(profile.Description))
		}
		builder.WriteString("\n\n")
	}
	return strings.TrimSpace(builder.String())
}

func classificationExcerpt(body string, limit int) string {
	if limit <= 0 {
		return body
	}
	runes := []rune(body)
	if len(runes) <= limit {
		return body
	}
	head := limit * 55 / 100
	middle := limit * 25 / 100
	if head < 1 {
		head = 1
	}
	if middle < 1 {
		middle = 1
	}
	tail := limit - head - middle
	if tail < 1 {
		tail = 1
	}
	middleStart := (len(runes) - middle) / 2
	return string(runes[:head]) + "\n\n[正文中段]\n\n" + string(runes[middleStart:middleStart+middle]) + "\n\n[正文结尾]\n\n" + string(runes[len(runes)-tail:])
}

func classifyMessages(title, body string, profiles []Profile, bodyChars int) []map[string]string {
	user := "文章标题：" + title + "\n\n" +
		"文章正文（抽取开头、中段和结尾，合计约 " + itoa(bodyChars) + " 字）：\n" + classificationExcerpt(body, bodyChars) + "\n\n" +
		"分类树与库档案：\n" + taxonomyText(profiles) + "\n\n" +
		"分类要求：\n" +
		"1. 先比较六个中类的领头库，只确定文章采用的主要方法。\n" +
		"2. 选定中类后，只比较该中类列出的同级小类。\n" +
		"3. 只要非领头小类与正文或明确语境沾边，就优先选择最贴近的非领头库，不要求它是全文主轴或达到高置信度。\n" +
		"4. 只有所有非领头小类都没有实际关联时，才选择该中类领头库；中类无法确认时使用 pending。\n" +
		"5. 标题、人物名、地点名、AI、代码、政策等关键词可以辅助判断沾边，但孤立关键词不能单独决定归类。\n" +
		"6. 古典按语、六字提要和文章体裁不能单独决定归类。\n\n" +
		"输出必须是合法 JSON，格式如下：\n" +
		"{\"middle_class\":\"六个领头库之一\",\"library\":\"最终库名或空\",\"middle_reason\":\"不超过40字\",\"library_reason\":\"不超过40字\",\"confidence\":{\"middle\":0.00,\"library\":0.00},\"fallback\":\"leaf|leader|pending\",\"scores\":[{\"library\":\"库名\",\"score\":0.00,\"reason\":\"不超过20字\"}]}\n" +
		"middle_class 必须是六个领头库之一。fallback 为 leaf 时 library 必须属于该中类的非领头小类，fallback 为 leader 时 library 必须等于该中类领头库，fallback 为 pending 时 library 必须为空。scores 必须覆盖全部十五个正式库，分数范围为 0 到 1，保留两位小数。scores 仅用于记录各库的兼容分，不代表十五个库平面竞争。"
	return []map[string]string{
		{"role": "system", "content": classifySystem},
		{"role": "user", "content": user},
	}
}

func parseScoreItems(items []classificationScore, names []string) (map[string]float64, error) {
	known := map[string]bool{}
	for _, name := range names {
		known[name] = true
	}
	scores := map[string]float64{}
	for _, item := range items {
		name := strings.TrimSpace(item.Library)
		if !known[name] {
			return nil, errInvalid("未知库名：" + name)
		}
		if _, exists := scores[name]; exists {
			return nil, errInvalid("重复库名：" + name)
		}
		if item.Score < 0 || item.Score > 1 {
			return nil, errInvalid(name + " 的分数越界")
		}
		scores[name] = item.Score
	}
	var missing []string
	for _, name := range names {
		if _, exists := scores[name]; !exists {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, errInvalid("缺少库：" + strings.Join(missing, "、"))
	}
	return scores, nil
}

func parseScores(raw string, names []string) (map[string]float64, error) {
	body, ok := extractJSON(raw)
	if !ok {
		return nil, errInvalid("输出中没有 JSON 对象")
	}
	var object struct {
		Scores []classificationScore `json:"scores"`
	}
	if err := json.Unmarshal([]byte(body), &object); err == nil && object.Scores != nil {
		return parseScoreItems(object.Scores, names)
	}
	var items []classificationScore
	if err := json.Unmarshal([]byte(body), &items); err != nil {
		return nil, errInvalid("scores 不是数组")
	}
	return parseScoreItems(items, names)
}

func parseClassification(raw string, names []string) (ClassificationResult, error) {
	body, ok := extractJSON(raw)
	if !ok {
		return ClassificationResult{}, errInvalid("输出中没有 JSON 对象")
	}
	var payload struct {
		MiddleClass   string                   `json:"middle_class"`
		Library       string                   `json:"library"`
		MiddleReason  string                   `json:"middle_reason"`
		LibraryReason string                   `json:"library_reason"`
		Confidence    classificationConfidence `json:"confidence"`
		Fallback      string                   `json:"fallback"`
		Scores        []classificationScore    `json:"scores"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return ClassificationResult{}, errInvalid("分类结果不是 JSON 对象")
	}
	if payload.Fallback != "leaf" && payload.Fallback != "leader" && payload.Fallback != "pending" {
		return ClassificationResult{}, errInvalid("fallback 必须是 leaf、leader 或 pending")
	}
	if payload.Confidence.Middle < 0 || payload.Confidence.Middle > 1 || payload.Confidence.Library < 0 || payload.Confidence.Library > 1 {
		return ClassificationResult{}, errInvalid("confidence 越界")
	}
	scores, err := parseScoreItems(payload.Scores, names)
	if err != nil {
		return ClassificationResult{}, err
	}
	group, ok := classificationGroup(strings.TrimSpace(payload.MiddleClass))
	if !ok {
		return ClassificationResult{}, errInvalid("未知中类：" + strings.TrimSpace(payload.MiddleClass))
	}
	library := strings.TrimSpace(payload.Library)
	fallback := payload.Fallback
	if payload.Fallback == "pending" {
		if library != "" {
			return ClassificationResult{}, errInvalid("pending 结果不能带最终库")
		}
	} else if !containsString(group.Members, library) {
		return ClassificationResult{}, errInvalid("最终库不属于所选中类：" + library)
	} else if payload.Fallback == "leader" && library != group.Leader {
		return ClassificationResult{}, errInvalid("leader 回落必须选择领头库：" + group.Leader)
	} else if payload.Fallback == "leaf" && library == group.Leader {
		fallback = "leader"
	}
	return ClassificationResult{
		MiddleClass:   group.Name,
		Library:       library,
		MiddleReason:  strings.TrimSpace(payload.MiddleReason),
		LibraryReason: strings.TrimSpace(payload.LibraryReason),
		Fallback:      fallback,
		Confidence:    payload.Confidence,
		Scores:        scores,
	}, nil
}

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func resolveClassification(result ClassificationResult, threshold float64) string {
	if result.Fallback == "pending" || result.Confidence.Middle < threshold {
		return ""
	}
	group, ok := classificationGroup(result.MiddleClass)
	if !ok {
		return ""
	}
	if result.Fallback == "leader" {
		return group.Leader
	}
	if result.Fallback == "leaf" && containsString(group.Members, result.Library) {
		return result.Library
	}
	return group.Leader
}

func pickLibrary(scores map[string]float64, threshold float64) string {
	best := -1.0
	var bestName []string
	for name, score := range scores {
		if score > best {
			best, bestName = score, []string{name}
		} else if score == best {
			bestName = append(bestName, name)
		}
	}
	if best < threshold || len(bestName) != 1 {
		return ""
	}
	return bestName[0]
}

func loadProfiles(dir string) ([]Profile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Profile
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		out = append(out, Profile{
			Name:        strings.TrimSuffix(entry.Name(), ".md"),
			Description: string(raw),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
