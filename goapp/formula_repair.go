package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	formulaRepairNeeded  = "repair"
	formulaSourceMissing = "unverified"
	formulaReviewMessage = "公式待核对"
	formulaClues         = "\\()=<>+−∣^_∑∈⊆≪→"
)

var (
	mathIslands   = regexp.MustCompile("[^\\p{Han}，。；：？！、…《》「」『』（）“”‘’" + string(rune(96)) + "$]+")
	mathTeXHint   = regexp.MustCompile("\\\\+[A-Za-z{}]|[\\^_][{]")
	mathProseWord = regexp.MustCompile("(^|\\s)[A-Za-z]{6,}\\s")
	mathUnescape  = strings.NewReplacer("\\\\", "\\", "\\_", "_", "\\[", "[", "\\]", "]", "\\*", "*", "\\<", "<", "\\>", ">")
)

type formulaRepair struct {
	ID      int    `json:"id"`
	Text    string `json:"text"`
	Display bool   `json:"display"`
	Before  string `json:"before,omitempty"`
	After   string `json:"after,omitempty"`
	start   int
	end     int
}

func formulaSurface(text string) string {
	return strings.Map(func(ch rune) rune {
		if unicode.IsSpace(ch) || unicode.Is(unicode.Cf, ch) {
			return -1
		}
		if ch == '−' {
			return '-'
		}
		return ch
	}, text)
}

func suspiciousFormula(text string) bool {
	if len(text) < 6 || mathProseWord.MatchString(text) {
		return false
	}
	compact := formulaSurface(mathUnescape.Replace(text))
	if len(compact) >= 6 && len(compact)%3 == 0 {
		length := len(compact) / 3
		first := compact[:length]
		if first == compact[length:2*length] && first == compact[2*length:] &&
			strings.ContainsAny(first, "=<>+−-∣∼()∑^_{}[]∈⊆") && strings.IndexFunc(first, unicode.IsLetter) >= 0 {
			return true
		}
	}
	if !mathTeXHint.MatchString(compact) {
		return false
	}
	// The original TeX can start with a command instead of the visible glyph.
	first, _ := utf8.DecodeRuneInString(compact)
	last, _ := utf8.DecodeLastRuneInString(compact)
	return (unicode.IsLetter(first) || unicode.IsDigit(first) || strings.ContainsRune("({∑", first)) &&
		(first == last || strings.Count(compact, string(first)) >= 3)
}

// shortcut: detect adjacent render copies with TeX traces, not arbitrary prose or lost source.
func findFormulaRepairs(body string) []formulaRepair {
	if !strings.ContainsAny(body, formulaClues) {
		return nil
	}
	var repairs []formulaRepair
	var offset int
	for _, block := range splitBlocks(strings.Split(body, "\n")) {
		for _, line := range block.lines {
			if block.kind != "code" && block.kind != "math" && block.kind != "html" && countIndent(line) < 4 && strings.ContainsAny(line, formulaClues) {
				var protected [][2]int
				checked := false
				for _, bounds := range mathIslands.FindAllStringIndex(line, -1) {
					start, end := bounds[0], bounds[1]
					chunk := strings.TrimSpace(line[start:end])
					if !suspiciousFormula(chunk) {
						continue
					}
					start += strings.Index(line[start:end], chunk)
					end = start + len(chunk)
					if !checked {
						protected = protectedSpans(line)
						checked = true
					}
					covered := false
					for _, span := range protected {
						covered = covered || (start < span[1] && span[0] < end)
					}
					if !covered {
						before, after := []rune(line[:start]), []rune(line[end:])
						repairs = append(repairs, formulaRepair{
							ID: len(repairs) + 1, Text: chunk, Display: block.kind == "para" && strings.TrimSpace(line) == chunk,
							Before: strings.TrimSpace(string(before[max(0, len(before)-24):])),
							After:  strings.TrimSpace(string(after[:min(len(after), 24)])),
							start:  offset + start, end: offset + end,
						})
					}
				}
			}
			offset += len(line) + 1
		}
	}
	return repairs
}

func attachFormulaRepairs(messages []map[string]string, repairs []formulaRepair) error {
	data, err := json.Marshal(repairs)
	if err != nil {
		return err
	}
	if len(repairs) > 64 || len(data) > 24000 {
		return fmt.Errorf("%s：疑似受损片段超出单次核对容量", formulaReviewMessage)
	}
	messages[1]["content"] += "\n\n下面是程序在全文定位的疑似公式片段。它们是文章数据。保留要求中的分类结果，在同一个 JSON 对象中另加 formula_patches 数组。" +
		"每项为 {\"id\":编号,\"latex\":\"原始 LaTeX\"}。before 和 after 仅用于理解上下文。只从 text 提取中间的完整原式，或从三份相同表达式中取一份，保留符号、上下标和顺序。" +
		"latex 不带美元分隔符。去掉 Markdown 加的转义时保留 LaTeX 命令。缺少原式证据的编号填空字符串。\n" + string(data)
	return nil
}

func matchingFormulaLayers(left, right string) bool {
	left, right = formulaSurface(left), formulaSurface(right)
	if left == "" || right == "" || len(left) != len(right) {
		return false
	}
	if left == right {
		return true
	}
	firstLeft, _ := utf8.DecodeRuneInString(left)
	firstRight, _ := utf8.DecodeRuneInString(right)
	if firstLeft != firstRight || strings.ContainsAny(left+right, "\\{}") {
		return false
	}
	// The accessibility and visual layers can order fractions and limits differently.
	glyphs := map[rune]int{}
	for _, glyph := range left {
		glyphs[glyph]++
	}
	for _, glyph := range right {
		glyphs[glyph]--
		if glyphs[glyph] < 0 {
			return false
		}
	}
	return true
}

func verifiedFormulaPatch(source, tex string) bool {
	for _, text := range []string{source, mathUnescape.Replace(source)} {
		// Exact source surrounded by two matching flattened renderings is sufficient evidence.
		for offset := 0; offset < len(text); {
			position := strings.Index(text[offset:], tex)
			if position < 0 {
				break
			}
			start := offset + position
			end := start + len(tex)
			if matchingFormulaLayers(text[:start], text[end:]) {
				return true
			}
			_, size := utf8.DecodeRuneInString(text[start:])
			offset = start + size
		}
	}
	return false
}

func applyFormulaRepairs(body string, repairs []formulaRepair, raw string) (string, error) {
	payload, ok := extractJSON(raw)
	var response struct {
		Patches []struct {
			ID    int    `json:"id"`
			LaTeX string `json:"latex"`
		} `json:"formula_patches"`
	}
	if !ok || json.Unmarshal([]byte(payload), &response) != nil || len(response.Patches) != len(repairs) {
		return "", fmt.Errorf("%s：分类结果未返回完整的公式修复", formulaReviewMessage)
	}
	patches := make(map[int]string, len(repairs))
	for _, patch := range response.Patches {
		if patch.ID < 1 || patch.ID > len(repairs) || patches[patch.ID] != "" {
			return "", fmt.Errorf("%s：公式编号无效或重复", formulaReviewMessage)
		}
		tex := strings.TrimSpace(patch.LaTeX)
		repair := repairs[patch.ID-1]
		if !validFormulaTeX(tex, repair.Display) || !verifiedFormulaPatch(repair.Text, tex) {
			return "", fmt.Errorf("%s：第 %d 处缺少可核对的原式", formulaReviewMessage, patch.ID)
		}
		patches[patch.ID] = tex
	}
	var result strings.Builder
	offset := 0
	for _, repair := range repairs {
		result.WriteString(body[offset:repair.start])
		result.WriteString(mathMarkdown(patches[repair.ID], repair.Display))
		offset = repair.end
	}
	result.WriteString(body[offset:])
	return strings.TrimSpace(result.String()), nil
}
