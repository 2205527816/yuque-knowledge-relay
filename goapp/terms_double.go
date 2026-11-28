package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

var doubleTermsActive sync.Map

func normalizedTermKey(term string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(term)) {
		if unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func termsOverlap(a, b string) bool {
	a = normalizedTermKey(a)
	b = normalizedTermKey(b)
	return a != "" && b != "" && (strings.Contains(a, b) || strings.Contains(b, a))
}

func supplementTermsMessages(title, body string, existing []string, count, bodyChars, budget int) []map[string]string {
	runes := []rune(body)
	if len(runes) > bodyChars {
		runes = runes[:bodyChars]
	}
	var blocked strings.Builder
	for i, term := range existing {
		if i > 0 {
			blocked.WriteString("、")
		}
		blocked.WriteString(term)
	}
	user := "文章标题：" + title + "\n\n文章正文：\n" + string(runes) + "\n\n" +
		"已有注释词（禁止重复，也不要生成与其包含关系明显的词）：" + blocked.String() + "\n\n" +
		"请从正文中补充最多 " + itoa(budget) + " 个新的候选词，最终需要留下 " + itoa(count) + " 个。\n" +
		"只选择会影响普通读者理解的专业术语、人名、机构名、作品名、技术概念、历史事件或背景概念。\n" +
		"term 必须与正文中的原词完全一致，不能创造正文中不存在的词，不能使用已有注释词的同义改写。\n" +
		"输出格式：\n" +
		"{\"terms\":[{\"term\":\"原词\",\"type\":\"术语\",\"importance\":0.00,\"context_sentence\":\"所在原句\"}]}\n" +
		"importance 为 0 到 1，按重要度从高到低排列，只输出 JSON。"
	return []map[string]string{
		{"role": "system", "content": termsSystem},
		{"role": "user", "content": user},
	}
}

func selectSupplementCandidates(body string, candidates []Candidate, existing []string, n int) []Candidate {
	if n <= 0 {
		return nil
	}
	blocked := make(map[string]bool, len(existing))
	for _, term := range existing {
		blocked[normalizedTermKey(term)] = true
	}
	filtered := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		candidate.Term = strings.TrimSpace(candidate.Term)
		key := normalizedTermKey(candidate.Term)
		if key == "" || blocked[key] {
			continue
		}
		overlap := false
		for _, old := range existing {
			if termsOverlap(candidate.Term, old) {
				overlap = true
				break
			}
		}
		if !overlap {
			filtered = append(filtered, candidate)
		}
	}
	return selectCandidates(body, filtered, n)
}

func doubleTermsHandler(db *sql.DB, c Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		docID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if _, loaded := doubleTermsActive.LoadOrStore(docID, struct{}{}); loaded {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "这篇文章正在补充注释词，请稍候")
			return
		}
		defer doubleTermsActive.Delete(docID)

		doc, ok := requireOwnedDocument(db, r, w, docID)
		if !ok {
			return
		}
		if doc.Status != "pending_class" && doc.Status != "terms_ready" {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "当前文章状态不能补充注释词")
			return
		}

		selected, explanations := parseTermForm(r)
		if len(selected) > 0 || len(explanations) > 0 {
			saveTerms(db, docID, selected, explanations)
		}
		terms, err := listTerms(db, docID)
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "读取现有注释词失败："+err.Error())
			return
		}
		needed := len(terms)
		if needed == 0 {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "当前没有注释词，先完成初始抽词")
			return
		}
		if !doc.LibraryID.Valid {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "文章还没有知识库，暂时不能生成释义")
			return
		}

		existing := make([]string, 0, len(terms))
		for _, term := range terms {
			existing = append(existing, term.Term)
		}
		llm, err := llmFromConfig("explain_model")
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", err.Error())
			return
		}

		var picked []Candidate
		var lastErr error
		for attempt := 0; attempt < 2 && len(picked) < needed; attempt++ {
			budget := needed*3 + 4
			if attempt > 0 {
				budget = needed*5 + 8
			}
			raw, chatErr := llm.Chat(supplementTermsMessages(doc.Title, doc.RawMD, existing, needed, 12000, budget), "", 0)
			if chatErr != nil {
				lastErr = chatErr
				continue
			}
			candidates, parseErr := parseCandidates(raw)
			if parseErr != nil {
				lastErr = parseErr
				continue
			}
			picked = selectSupplementCandidates(doc.RawMD, candidates, existing, needed)
			if len(picked) < needed {
				lastErr = fmt.Errorf("只找到 %d 个有效新词，需要 %d 个", len(picked), needed)
			}
		}
		if len(picked) < needed {
			detail := "正文中可补充的有效注释词不足"
			if lastErr != nil {
				detail += "：" + lastErr.Error()
			}
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", detail)
			return
		}

		rows := make([]termRow, 0, needed)
		for _, candidate := range picked[:needed] {
			context := candidate.ContextSentence
			if context == "" {
				context = sentenceFor(candidate.Term, doc.RawMD)
			}
			explanation, sources, _, explainErr := explainOneForOwner(db, doc.OwnerID, candidate.Term, context, doc.LibraryID, llm, true)
			if explainErr != nil {
				redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "补充注释词失败："+explainErr.Error())
				return
			}
			rawSources, _ := json.Marshal(sources)
			rows = append(rows, termRow{
				term: candidate.Term, typ: candidate.Type, importance: candidate.Importance,
				paraIndex: candidate.ParaIndex, explanation: explanation, sourcesJSON: string(rawSources),
			})
		}

		current, err := listTerms(db, docID)
		if err != nil || len(current) != needed {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "文章注释词在生成期间发生变化，请刷新后重试")
			return
		}
		tx, err := db.Begin()
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "保存补充注释词失败："+err.Error())
			return
		}
		defer tx.Rollback()
		for _, row := range rows {
			if _, err := tx.Exec("INSERT INTO terms (document_id, term, type, importance, para_index, explanation, sources_json, selected, manual) VALUES (?,?,?,?,?,?,?,1,0)", docID, row.term, row.typ, row.importance, row.paraIndex, row.explanation, row.sourcesJSON); err != nil {
				redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "保存补充注释词失败："+err.Error())
				return
			}
		}
		if err := tx.Commit(); err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "保存补充注释词失败："+err.Error())
			return
		}
		addEvent(db, docID, "terms_doubled", map[string]any{
			"before": needed,
			"added":  len(rows),
			"after":  needed + len(rows),
		})
		redirect(w, r, fmt.Sprintf("/docs/%d", docID), fmt.Sprintf("已补充 %d 个注释词，当前共 %d 个", len(rows), needed+len(rows)), "")
	}
}
