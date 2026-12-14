package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
)

// importFile 解析并入库；先按 source_url，再按 content_hash 去重。
func importFile(db *sql.DB, c Config, path string) (int64, bool, error) {
	return importFileForOwner(db, c, path, 0)
}

func importFileForOwner(db *sql.DB, c Config, path string, ownerID int64) (int64, bool, error) {
	doc, err := parseFile(path)
	if err != nil {
		return 0, false, err
	}
	var existing int64
	if doc.SourceURL != "" {
		if err := db.QueryRow("SELECT id FROM documents WHERE owner_id=? AND source_url=?", ownerID, doc.SourceURL).Scan(&existing); err == nil {
			return existing, false, nil
		}
	}
	if err := db.QueryRow("SELECT id FROM documents WHERE owner_id=? AND content_hash=?", ownerID, doc.ContentHash).Scan(&existing); err == nil {
		return existing, false, nil
	}
	units := countUnits(doc.BodyMD)
	minutes := c.Processing.DeadlineMinutes
	if minutes <= 0 {
		minutes = 10
	}
	res, err := db.Exec(`INSERT INTO documents (owner_id, source_url, title, author, published_at, raw_md, formula_state, content_hash, units, status, deadline_at)
		VALUES (?,?,?,?,?,?,?,?,?, 'imported', datetime('now', ?))`,
		ownerID, nullable(doc.SourceURL), doc.Title, nullable(doc.Author), nullable(doc.PublishedAt),
		doc.BodyMD, doc.FormulaState, doc.ContentHash, units, fmt.Sprintf("+%d minutes", minutes))
	if err != nil {
		return 0, false, err
	}
	id, _ := res.LastInsertId()
	addEvent(db, id, "imported", map[string]any{"title": doc.Title, "owner_id": ownerID})
	return id, true, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type termRow struct {
	term        string
	typ         string
	importance  float64
	paraIndex   int
	explanation string
	sourcesJSON string
}

// classifyDocument 给 15 个库打分并入库；两次校验失败进待定（不算失败）。
func classifyDocument(db *sql.DB, c Config, docID int64) (string, error) {
	doc, err := getDocument(db, docID)
	if err != nil {
		return "", err
	}
	if doc.FormulaState == formulaSourceMissing {
		return "", fmt.Errorf("%s：归档中缺少完整的 LaTeX 原式", formulaReviewMessage)
	}
	var repairs []formulaRepair
	if doc.FormulaState == formulaRepairNeeded {
		repairs = findFormulaRepairs(doc.RawMD)
		if len(repairs) == 0 {
			return "", errInvalid(formulaReviewMessage)
		}
	}
	libs, err := listLibraries(db)
	if err != nil {
		return "", err
	}
	profiles, err := loadProfiles(profilesDir())
	if err != nil {
		return "", err
	}
	// 只给正式库打分；待定库是兜底，不进提示词也不参与校验。
	scored := make([]Profile, 0, len(profiles))
	names := make([]string, 0, len(profiles))
	pendingID := int64(0)
	for _, p := range profiles {
		if p.Name == c.Yuque.PendingLibrary {
			continue
		}
		scored = append(scored, p)
		names = append(names, p.Name)
	}
	profiles = scored
	for _, l := range libs {
		if l.Name == c.Yuque.PendingLibrary {
			pendingID = l.ID
		}
	}
	llm, err := llmFromConfig("classify_model")
	if err != nil {
		return "", err
	}
	messages := classifyMessages(doc.Title, doc.RawMD, profiles, c.Classify.BodyChars)
	if len(repairs) != 0 {
		if err := attachFormulaRepairs(messages, repairs); err != nil {
			return "", err
		}
	}
	var classification ClassificationResult
	var classErr, formulaErr error
	classValid := false
	formulaValid := len(repairs) == 0
	body := doc.RawMD
	for attempt := 0; attempt < 2; attempt++ {
		raw, err := llm.Chat(messages, "", 0)
		if err != nil {
			if !formulaValid {
				return "", fmt.Errorf("%s：分类模型请求失败：%w", formulaReviewMessage, err)
			}
			return "", err
		}
		if !classValid {
			classification, classErr = parseClassification(raw, names)
			classValid = classErr == nil
		}
		if !formulaValid {
			body, formulaErr = applyFormulaRepairs(doc.RawMD, repairs, raw)
			formulaValid = formulaErr == nil
		}
		if classValid && formulaValid {
			break
		}
	}
	if formulaErr != nil {
		return "", formulaErr
	}
	units := doc.Units
	if len(repairs) != 0 {
		units = countUnits(body)
	}
	if classErr != nil {
		_, err := db.Exec("UPDATE documents SET library_id=?, scores_json='{}', status='pending_class', error=?, "+
			"raw_md=?, units=?, formula_state='' WHERE id=?",
			pendingID, "分类结果两次校验失败："+classErr.Error(), body, units, docID)
		if err != nil {
			return "", err
		}
		addEvent(db, docID, "classification_failed", map[string]any{"error": classErr.Error()})
		return c.Yuque.PendingLibrary, nil
	}
	scores := classification.Scores
	picked := resolveClassification(classification, c.Classify.Threshold)
	libID := pendingID
	status := "pending_class"
	if picked != "" {
		for _, l := range libs {
			if l.Name == picked {
				libID = l.ID
			}
		}
		status = "classified"
	}
	raw, _ := json.Marshal(scores)
	if _, err := db.Exec("UPDATE documents SET library_id=?, scores_json=?, status=?, error=NULL, "+
		"raw_md=?, units=?, formula_state='' WHERE id=?", libID, string(raw), status, body, units, docID); err != nil {
		return "", err
	}
	addEvent(db, docID, "classified", map[string]any{
		"middle_class":   classification.MiddleClass,
		"library":        picked,
		"middle_reason":  classification.MiddleReason,
		"library_reason": classification.LibraryReason,
		"fallback":       classification.Fallback,
		"confidence":     classification.Confidence,
		"scores":         scores,
	})
	return picked, nil
}

// prepareTerms 抽词→释义，全部成功后一个事务写入，避免半成品可见。
func prepareTerms(db *sql.DB, c Config, docID int64, progress func(done, total int, term string)) (int, error) {
	doc, err := getDocument(db, docID)
	if err != nil {
		return 0, err
	}
	lib, err := getLibrary(db, doc.LibraryID.Int64)
	if err != nil {
		return 0, err
	}
	n := recommendedCount(doc.Units, lib.Multiplier, c.Limits.Density, c.Limits.Floor, c.Limits.HardCap)
	llm, err := llmFromConfig("explain_model")
	if err != nil {
		return 0, err
	}
	messages := termsMessages(doc.Title, doc.RawMD, n+3, 12000)
	var candidates []Candidate
	for attempt := 0; attempt < 2; attempt++ {
		raw, err := llm.Chat(messages, "", 0)
		if err != nil {
			return 0, err
		}
		candidates, err = parseCandidates(raw)
		if err == nil {
			break
		}
	}
	if candidates == nil {
		return 0, errInvalid("候选词结果两次校验失败")
	}
	picked := selectCandidates(doc.RawMD, candidates, n)
	rows := make([]termRow, 0, len(picked))
	hits := candidateDefinitions(picked, doc)
	for i, cand := range picked {
		explanation, sources, err := explainTerm(cand.Term, cand.ContextSentence, hits[i], llm)
		if err != nil {
			return 0, err
		}
		raw, _ := json.Marshal(sources)
		rows = append(rows, termRow{
			term: cand.Term, typ: cand.Type, importance: cand.Importance,
			paraIndex: cand.ParaIndex, explanation: explanation, sourcesJSON: string(raw),
		})
		if progress != nil {
			progress(i+1, len(picked), cand.Term)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, row := range rows {
		if _, err := tx.Exec(`INSERT INTO terms (document_id, term, type, importance, para_index, explanation, sources_json, selected, manual, explanation_edited, selection_edited)
			VALUES (?,?,?,?,?,?,?,1,0,0,0)
			ON CONFLICT(document_id, term) DO NOTHING`,
			docID, row.term, row.typ, row.importance, row.paraIndex, row.explanation, row.sourcesJSON); err != nil {
			return 0, err
		}
	}
	status := "terms_ready"
	if isPending(c, lib) {
		status = "pending_class"
	}
	if _, err := tx.Exec("UPDATE documents SET status=?, error=NULL WHERE id=?", status, docID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	addEvent(db, docID, "terms_generated", map[string]any{"count": len(rows), "limit": n})
	return len(rows), nil
}

// processDocument 导入后的完整流程：分类 → 抽词，阶段进度写全。
func processDocument(db *sql.DB, c Config, docID int64) error {
	unlock := lockYuqueDocument(docID, true)
	defer unlock()
	corrected, err := hasLibraryCorrection(db, docID)
	if err != nil {
		return err
	}
	setStage(db, docID, "classifying", 20, "AI 分类")
	if !corrected {
		if _, err := classifyDocument(db, c, docID); err != nil {
			markFailed(db, docID, err)
			return err
		}
	}
	doc, err := getDocument(db, docID)
	if err != nil {
		markFailed(db, docID, err)
		return err
	}
	setStage(db, docID, "extracting", 45, "抽取候选词")
	_, err = prepareTerms(db, c, docID, func(done, total int, term string) {
		setStage(db, docID, "explaining", 45+50*done/maxInt(total, 1), termDetail(done, total, term))
	})
	if err != nil {
		markFailed(db, docID, err)
		return err
	}
	stage := "待审核"
	if doc.Status == "pending_class" {
		stage = "待归类"
	}
	setStage(db, docID, "done", 100, stage)
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func termDetail(done, total int, term string) string {
	return itoa(done) + "/" + itoa(total) + " " + term
}

// retryDocument 重跑一篇：重置状态 → 分类（缺失时）→ 抽词。
func retryDocument(db *sql.DB, c Config, docID int64) (string, error) {
	unlock := lockYuqueDocument(docID, false)
	if unlock == nil {
		return "", errInvalid("文章正在处理、改分类或写回")
	}
	defer unlock()
	pending, err := writePending(db, docID)
	if err != nil {
		return "", err
	}
	if pending {
		return "", errInvalid("文章还有待处理的写回任务")
	}
	db.Exec("UPDATE documents SET status='imported', error=NULL WHERE id=?", docID)
	doc, err := getDocument(db, docID)
	if err != nil {
		return "", err
	}
	if !doc.LibraryID.Valid || doc.FormulaState != "" {
		if _, err := classifyDocument(db, c, docID); err != nil {
			markFailed(db, docID, err)
			return "", err
		}
	}
	if _, err := prepareTerms(db, c, docID, nil); err != nil {
		markFailed(db, docID, err)
		return "", err
	}
	doc, err = getDocument(db, docID)
	if err != nil {
		return "", err
	}
	status := doc.Status
	setStage(db, docID, "done", 100, pick(statusLabels, status))
	return status, nil
}

// saveTerms 保存勾选与释义编辑。
func saveTerms(db *sql.DB, docID int64, selected map[int64]bool, explanations map[int64]string) error {
	if len(explanations) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveTermsInTx(tx, docID, selected, explanations); err != nil {
		return err
	}
	return tx.Commit()
}

// Only update the terms present on this page. A background job may have added others.
func saveTermsInTx(tx *sql.Tx, docID int64, selected map[int64]bool, explanations map[int64]string) error {
	for id, explanation := range explanations {
		if _, err := tx.Exec(editTermSQL, explanation, selected[id], id, docID); err != nil {
			return err
		}
	}
	return nil
}

// failOverdue 把超过 deadline 仍停在中间态的文章收口为 failed（对应 Python 的 fail_overdue）。
func failOverdue(db *sql.DB, c Config) int {
	res, err := db.Exec(`UPDATE documents SET status='failed', error='处理超时，已自动标记失败',
		stage='failed', stage_pct=100, stage_detail='超时'
		WHERE deadline_at IS NOT NULL AND deadline_at < datetime('now')
		AND status IN ('imported','classified','created')`)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}
