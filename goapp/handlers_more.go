package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// previewHandler 返回预览区 HTML 片段（前端直接替换 innerHTML）。
func previewHandler(db *sql.DB, c Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		doc, ok := requireOwnedDocument(db, r, w, id)
		if !ok {
			return
		}
		if doc.FormulaState != "" {
			http.Error(w, formulaReviewMessage, http.StatusConflict)
			return
		}
		selected, explanations, err := parseTermForm(r)
		if err != nil {
			http.Error(w, "无法读取注释词表单", http.StatusBadRequest)
			return
		}
		terms, err := listTerms(db, id)
		if err != nil {
			http.Error(w, "读取注释失败", http.StatusInternalServerError)
			return
		}
		var anns []Annotation
		for _, t := range terms {
			if v, ok := explanations[t.ID]; ok {
				t.Explanation, t.Selected = v, selected[t.ID]
				if raw := r.PostForm.Get("extensions_" + strconv.FormatInt(t.ID, 10)); raw != "" {
					if json.Unmarshal([]byte(raw), &t.Extensions) != nil {
						http.Error(w, "无法预览补充释义", http.StatusBadRequest)
						return
					}
				}
			}
			if t.Selected && strings.TrimSpace(t.Explanation) != "" {
				anns = append(anns, t.annotation())
			}
		}
		rendered, missing := renderMarkdown(withSourceCite(doc.RawMD, doc.SourceURL), anns, c.AnnotateFirstParaOnly)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<article class="article">%s</article>`, markdownToHTML(rendered, doc.SourceURL))
		if len(missing) > 0 {
			fmt.Fprintf(w, `<p class="warn">未命中：%s</p>`, html.EscapeString(strings.Join(missing, "、")))
		}
	}
}

func sendTermCard(w http.ResponseWriter, r *http.Request, db *sql.DB, id int64, term string) bool {
	if r.PostForm.Get("local_term") != "1" {
		return false
	}
	terms, err := listTerms(db, id)
	if err == nil {
		for _, row := range terms {
			if row.Term == term {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				pages["doc"].ExecuteTemplate(w, "term-card", toViewTerm(row))
				return true
			}
		}
	}
	respondReviewAction(w, r, "", "", "无法读取最新词条，请刷新后核对")
	return true
}

// regenerateHandler 重新生成单词释义。
func regenerateHandler(db *sql.DB, c Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		docID, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		termID, _ := strconv.ParseInt(r.PathValue("termid"), 10, 64)
		doc, ok := requireOwnedDocument(db, r, w, docID)
		if !ok {
			return
		}
		var term string
		var revision int64
		err := db.QueryRow("SELECT term, revision FROM terms WHERE id=? AND document_id=?", termID, docID).Scan(&term, &revision)
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "词条不存在")
			return
		}
		if raw := r.PostForm.Get("confirmed_terms"); raw != "" {
			var expected map[int64]int64
			if json.Unmarshal([]byte(raw), &expected) != nil || expected[termID] != revision {
				redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", errDraftConflict.Error())
				return
			}
		}
		sentence := bodyMatches(doc.RawMD, []string{term})[term].Context
		if sentence == "" {
			sentence = sentenceFor(term, doc.RawMD)
		}
		explanation, sources, err := explainTerm(term, sentence, lookupDirect(term, sentence, doc.LibraryName), nil)
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "重新生成失败："+err.Error())
			return
		}
		raw, _ := json.Marshal(sources)
		result, err := db.Exec("UPDATE terms SET explanation=?, sources_json=?,explanation_edited=0,updated_at=datetime('now'),revision=revision+1 WHERE id=? AND document_id=? AND revision=? AND EXISTS(SELECT 1 FROM documents WHERE id=? AND owner_id=? AND library_id IS ? AND formula_state='')", explanation, string(raw), termID, docID, revision, docID, doc.OwnerID, doc.LibraryID)
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "保存生成的释义失败")
			return
		}
		if count, _ := result.RowsAffected(); count != 1 {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", errDraftConflict.Error())
			return
		}
		if sendTermCard(w, r, db, docID, term) {
			return
		}
		redirect(w, r, fmt.Sprintf("/docs/%d", docID), "释义已更新", "")
	}
}

func addTermHandler(db *sql.DB, c Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		docID, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		r.ParseMultipartForm(8 << 20)
		term := strings.TrimSpace(r.FormValue("term"))
		if term == "" {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "词不能为空")
			return
		}
		doc, ok := requireOwnedDocument(db, r, w, docID)
		if !ok {
			return
		}
		fail := func(message string) { respondReviewAction(w, r, fmt.Sprintf("/docs/%d", docID), "", message) }
		if !validExtensionWord(term) {
			fail("请输入不超过64个字的单行词语")
			return
		}
		rows, err := listTerms(db, docID)
		if err != nil {
			fail("读取注释失败")
			return
		}
		orderManualRows(doc.RawMD, rows)
		match := matchManual(doc.RawMD, term, rows)
		if match.Level == 0 {
			fail("未在当前文章正文或注释释义中找到该词语")
			return
		}
		if match.Level == 1 && !match.Existing {
			words := []string{}
			for _, row := range rows {
				words = append(words, row.Term)
			}
			positions := bodyMatches(doc.RawMD, words)
			for _, row := range rows {
				if place, found := positions[row.Term]; !found || place.Position > match.Position {
					match.Before = row.ID
					break
				}
			}
		}
		if r.PostForm.Get("locate") == "1" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(match)
			return
		}
		if raw := r.PostForm.Get("location"); raw != "" {
			var previous manualMatch
			current := match
			current.Context = ""
			if json.Unmarshal([]byte(raw), &previous) != nil || previous != current {
				fail(errDraftConflict.Error())
				return
			}
		}
		if match.Level > 1 {
			for _, parent := range rows {
				if parent.ID == match.Parent {
					if !match.Existing {
						if err := addSupplement(db, r, doc, parent, match, term); err != nil {
							fail(err.Error())
							return
						}
					}
					if !sendTermCard(w, r, db, docID, parent.Term) {
						redirect(w, r, fmt.Sprintf("/docs/%d", docID), "已定位："+term, "")
					}
					return
				}
			}
			fail(errDraftConflict.Error())
			return
		}
		if match.Existing && sendTermCard(w, r, db, docID, term) {
			return
		}
		para := match.Para
		explanation := strings.TrimSpace(r.FormValue("explanation"))
		sources := map[string]any{}
		if explanation == "" {
			expl, src, err := explainTerm(term, match.Context, lookupDirect(term, match.Context, doc.LibraryName), nil)
			if err != nil {
				fail("生成释义失败：" + err.Error())
				return
			}
			explanation, sources = expl, src
		}
		raw, _ := json.Marshal(sources)
		result, err := db.Exec(`INSERT INTO terms (document_id, term, type, importance, para_index, explanation, sources_json, selected, manual, explanation_edited, selection_edited)
   SELECT ?, ?, '手动', 1.0, ?, ?, ?, 1, 1,?,0 FROM documents WHERE id=? AND owner_id=? AND library_id IS ? AND formula_state=''
			ON CONFLICT(document_id,term) DO NOTHING`,
			docID, term, para, explanation, string(raw), strings.TrimSpace(r.FormValue("explanation")) != "", docID, doc.OwnerID, doc.LibraryID)
		if err != nil {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "保存新词失败")
			return
		}
		if sendTermCard(w, r, db, docID, term) {
			return
		}
		if count, _ := result.RowsAffected(); count == 0 {
			redirect(w, r, fmt.Sprintf("/docs/%d", docID), "", "词条已存在，保留原释义")
			return
		}
		redirect(w, r, fmt.Sprintf("/docs/%d", docID), "已添加："+term, "")
	}
}

// librarySettingsHandler 保存倍率（0.5–2）。
func librarySettingsHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		r.ParseMultipartForm(1 << 20)
		target := "/libraries"
		if r.FormValue("return_profile") == "1" {
			target = fmt.Sprintf("/libraries/%d/profile", id)
		}
		value, err := strconv.ParseFloat(r.FormValue("multiplier"), 64)
		if err != nil || value < 0.5 || value > 2 {
			redirect(w, r, target, "", "倍率必须在 0.5 到 2 之间")
			return
		}
		db.Exec("UPDATE libraries SET multiplier=? WHERE id=?", value, id)
		redirect(w, r, target, "已保存倍率", "")
	}
}

func profilePath(name string) string { return filepath.Join(profilesDir(), name+".md") }

// profilePageHandler 读写库档案（直接进分类提示词）。
func profilePageHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		lib, err := getLibrary(db, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		content := ""
		if raw, err := os.ReadFile(profilePath(lib.Name)); err == nil {
			content = string(raw)
		}
		libs := []Library{lib}
		renderRequest(w, r, "profile", pageData{
			Title:       lib.Name + " · 分类档案",
			Msg:         r.URL.Query().Get("msg"),
			Error:       r.URL.Query().Get("error"),
			Library:     &libs[0],
			LibraryName: lib.Name,
			Profile:     content,
			ProfileHTML: markdownToHTML(content, ""),
		})
	}
}

func profileSaveHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(r, w) {
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		lib, err := getLibrary(db, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		r.ParseMultipartForm(4 << 20)
		if err := os.MkdirAll(profilesDir(), 0o755); err != nil {
			redirect(w, r, fmt.Sprintf("/libraries/%d/profile", id), "", err.Error())
			return
		}
		if err := os.WriteFile(profilePath(lib.Name), []byte(r.FormValue("content")), 0o644); err != nil {
			redirect(w, r, fmt.Sprintf("/libraries/%d/profile", id), "", "保存失败："+err.Error())
			return
		}
		db.Exec("UPDATE libraries SET profile_version=profile_version+1 WHERE id=?", id)
		redirect(w, r, fmt.Sprintf("/libraries/%d/profile", id), "档案已保存", "")
	}
}
