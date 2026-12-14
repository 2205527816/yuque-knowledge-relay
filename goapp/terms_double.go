package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
)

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

func doubleTermsHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if _, ok := requireOwnedDocument(db, r, w, id); !ok {
			return
		}
		selected, explanations, err := parseTermForm(r)
		var target string
		if err == nil {
			target, err = queueTermSupplement(db, r, id, selected, explanations)
		}
		if err != nil {
			respondReviewAction(w, r, reviewArticleURL(r, id), "", "无法提交倍增："+err.Error())
			return
		}
		respondReviewAction(w, r, target, "已提交倍增，后台将继续补充注释词", "")
	}
}

func queueTermSupplement(db *sql.DB, r *http.Request, id int64, selected map[int64]bool, explanations map[int64]string) (string, error) {
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	doc, err := getDocumentForOwner(tx, id, ownerID(r))
	if err != nil {
		return "", err
	}
	if doc.SupplementState != "queued" {
		if pending, err := writePending(tx, id); err != nil {
			return "", err
		} else if pending {
			return "", errors.New("文章还有待处理的写回任务")
		}
		if doc.Status != "pending_class" && doc.Status != "terms_ready" {
			return "", errors.New("当前文章状态不能补充注释词")
		}
		if !doc.LibraryID.Valid {
			return "", errors.New("文章还没有知识库，暂时不能生成释义")
		}
		terms, err := listTerms(tx, id)
		if err != nil {
			return "", err
		}
		if len(terms) == 0 {
			return "", errors.New("当前没有注释词，请先完成初始抽词")
		}
		if formMissingTerms(explanations, terms) {
			return "", errors.New("注释词已更新，请核对最新词条后再提交")
		}
		if _, err := tx.Exec(`INSERT INTO term_supplements (document_id, status, revision, queued_at)
			VALUES (?, 'queued', ?, strftime('%Y-%m-%d %H:%M:%f','now'))
			ON CONFLICT(document_id) DO UPDATE SET status='queued', revision=excluded.revision,
			queued_at=excluded.queued_at, error='' `, id, supplementRevision(doc, terms)); err != nil {
			return "", err
		}
	}
	if err := saveTermsInTx(tx, id, selected, explanations); err != nil {
		return "", err
	}
	// Resolve the next document before the worker can move this one to the tail.
	target, err := nextReviewURL(tx, r, id)
	if errors.Is(err, sql.ErrNoRows) {
		target = "/"
	} else if err != nil {
		return "", err
	}
	return target, tx.Commit()
}

// The revision excludes selection and explanation edits, which can be saved
// while AI runs. Changes to the article, library or words invalidate the job.
func supplementRevision(doc Document, terms []Term) string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%d %d %t %q %q %q %q\n", doc.OwnerID, doc.LibraryID.Int64, doc.LibraryID.Valid,
		doc.Status, doc.Retention, doc.Title, doc.RawMD)
	for _, term := range terms {
		fmt.Fprintf(hash, "%d %q\n", term.ID, term.Term)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func supplementCountForOwner(db *sql.DB, owner int64) int {
	var count int
	db.QueryRow(`SELECT COUNT(*) FROM term_supplements s JOIN documents d ON d.id=s.document_id
		WHERE d.owner_id=? AND s.status='queued' `, owner).Scan(&count)
	return count
}

func startTermSupplementWorker(db *sql.DB) {
	go func() {
		for {
			processed, err := runNextTermSupplement(db, generateSupplementTerms)
			if err != nil {
				log.Printf("后台倍增任务：%v", err)
			}
			if !processed || err != nil {
				time.Sleep(time.Second)
			}
		}
	}()
}

func runNextTermSupplement(db *sql.DB, generate func(*sql.DB, Document, []Term) ([]termRow, error)) (bool, error) {
	var id int64
	var revision string
	err := db.QueryRow(`SELECT document_id, revision FROM term_supplements
		WHERE status='queued' ORDER BY queued_at, document_id LIMIT 1`).Scan(&id, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := processTermSupplement(db, id, revision, generate); err != nil {
		log.Printf("后台倍增失败 doc=%d: %v", id, err)
		_, err = db.Exec("UPDATE term_supplements SET status='failed', error=? WHERE document_id=? AND status='queued' AND revision=?",
			truncate(err.Error(), 250), id, revision)
		return true, err
	}
	return true, nil
}

func processTermSupplement(db *sql.DB, id int64, revision string, generate func(*sql.DB, Document, []Term) ([]termRow, error)) error {
	doc, err := getDocument(db, id)
	if err != nil {
		return err
	}
	terms, err := listTerms(db, id)
	if err != nil {
		return err
	}
	changed := errors.New("文章、分类或原有注释词已变化，请重新提交倍增")
	if supplementRevision(doc, terms) != revision {
		return changed
	}
	rows, err := generate(db, doc, terms)
	if err != nil {
		return err
	}
	if len(rows) != len(terms) {
		return fmt.Errorf("生成了 %d 个新词，未达到所需的 %d 个", len(rows), len(terms))
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := getDocumentForOwner(tx, id, doc.OwnerID)
	if err != nil {
		return err
	}
	currentTerms, err := listTerms(tx, id)
	if err != nil {
		return err
	}
	writing, err := writePending(tx, id)
	if err != nil {
		return err
	}
	if current.SupplementState != "queued" || supplementRevision(current, currentTerms) != revision || writing {
		return changed
	}
	for _, row := range rows {
		if _, err := tx.Exec("INSERT INTO terms (document_id, term, type, importance, para_index, explanation, sources_json, selected, manual, explanation_edited, selection_edited) VALUES (?,?,?,?,?,?,?,1,0,0,0)",
			id, row.term, row.typ, row.importance, row.paraIndex, row.explanation, row.sourcesJSON); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE term_supplements SET status='done', error='',
		tail_position=(SELECT COALESCE(MAX(tail_position),0)+1 FROM term_supplements)
		WHERE document_id=?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	addEvent(db, id, "terms_doubled", map[string]any{"before": len(terms), "added": len(rows), "after": len(terms) + len(rows)})
	return nil
}

func generateSupplementTerms(db *sql.DB, doc Document, terms []Term) ([]termRow, error) {
	needed := len(terms)
	existing := make([]string, 0, needed)
	for _, term := range terms {
		existing = append(existing, term.Term)
	}
	llm, err := llmFromConfig("explain_model")
	if err != nil {
		return nil, err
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
		return nil, errors.New(detail)
	}

	rows := make([]termRow, 0, needed)
	hits := candidateDefinitions(picked[:needed], doc)
	for i, candidate := range picked[:needed] {
		explanation, sources, explainErr := explainTerm(candidate.Term, candidate.ContextSentence, hits[i], llm)
		if explainErr != nil {
			return nil, fmt.Errorf("生成「%s」的释义失败：%w", candidate.Term, explainErr)
		}
		rawSources, _ := json.Marshal(sources)
		rows = append(rows, termRow{
			term: candidate.Term, typ: candidate.Type, importance: candidate.Importance,
			paraIndex: candidate.ParaIndex, explanation: explanation, sourcesJSON: string(rawSources),
		})
	}

	return rows, nil
}
