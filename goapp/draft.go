package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

type draftChange struct {
	Extensions  []termExtension
	ID          int64
	Revision    int64
	Selected    bool
	Explanation string
}

var errDraftConflict = errors.New("注释已在其他页面更新。当前编辑仍保留，请核对后再提交。")

const editTermSQL = `UPDATE terms SET
 explanation_edited=CASE WHEN COALESCE(explanation,'')<>?1 THEN 1 ELSE explanation_edited END,
 selection_edited=CASE WHEN selected<>?2 THEN 1 ELSE selection_edited END,
 updated_at=datetime('now'), explanation=?1,selected=?2,revision=revision+1
 WHERE id=?3 AND document_id=?4`

func applyDraft(db *sql.DB, docID, owner int64, changes []draftChange) error {
	if len(changes) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := getDocumentForOwner(tx, docID, owner); err != nil {
		return err
	}
	seen := make(map[int64]bool)
	for _, change := range changes {
		if seen[change.ID] || change.Revision < 0 {
			return errDraftConflict
		}
		seen[change.ID] = true
		result, err := tx.Exec(editTermSQL+" AND revision=?5", change.Explanation, change.Selected, change.ID, docID, change.Revision)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			var replay bool
			err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM terms WHERE document_id=? AND id=? AND revision=? AND explanation=? AND selected=?)", docID, change.ID, change.Revision+1, change.Explanation, change.Selected).Scan(&replay)
			if err != nil || !replay {
				return errDraftConflict
			}
		}
		if change.Extensions != nil {
			if err := saveExtensions(tx, change, count == 0); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func reviewAction(db *sql.DB, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		doc, ok := requireOwnedDocument(db, r, w, id)
		if !ok {
			return
		}
		target := reviewArticleURL(r, id)
		if err := r.ParseMultipartForm(32 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			http.Error(w, "表单读取失败", 400)
			return
		}
		raw := r.PostForm.Get("draft_changes")
		if raw == "" {
			if doc.FormulaState != "" && (strings.HasSuffix(r.URL.Path, "/retry") || strings.HasSuffix(r.URL.Path, "/retention")) {
				next(w, r)
				return
			}
			respondReviewAction(w, r, target, "", "审核页已升级，请保留当前编辑并刷新后再提交")
			return
		}
		var changes []draftChange
		if err := json.Unmarshal([]byte(raw), &changes); err != nil || changes == nil || doc.FormulaState != "" {
			respondReviewAction(w, r, target, "", "草稿格式或文章状态已变化，请重新核对")
			return
		}
		if err := applyDraft(db, id, doc.OwnerID, changes); err != nil {
			if errors.Is(err, errDraftConflict) && r.Header.Get("Accept") == "application/json" {
				rows, readErr := listTerms(db, id)
				if readErr == nil {
					requested := map[int64]int64{}
					for _, change := range changes {
						requested[change.ID] = change.Revision
					}
					var conflicts []draftChange
					for _, row := range rows {
						if revision, ok := requested[row.ID]; ok && row.Revision != revision {
							conflicts = append(conflicts, draftChange{ID: row.ID, Revision: row.Revision, Explanation: row.Explanation, Selected: row.Selected, Extensions: row.Extensions})
						}
					}
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(http.StatusConflict)
					json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "conflicts": conflicts})
					return
				}
			}
			respondReviewAction(w, r, target, "", "草稿未保存："+err.Error())
			return
		}
		w.Header().Set("X-Draft-Saved", "1")
		for field := range r.PostForm {
			if field == "term_ids" || strings.HasPrefix(field, "explanation_") {
				r.PostForm.Del(field)
			}
		}
		next(w, r)
	}
}

func checkReviewVersion(tx *sql.Tx, r *http.Request, id int64, terms []Term) error {
	if r.PostForm.Get("draft_changes") == "" {
		return nil
	}
	var expected map[int64]int64
	if err := json.Unmarshal([]byte(r.PostForm.Get("confirmed_terms")), &expected); err != nil || len(expected) != len(terms) {
		return errDraftConflict
	}
	for _, term := range terms {
		if revision, ok := expected[term.ID]; !ok || revision != term.Revision {
			return errDraftConflict
		}
	}
	var library string
	if err := tx.QueryRow("SELECT COALESCE(library_id,'') FROM documents WHERE id=?", id).Scan(&library); err != nil {
		return err
	}
	if library != r.PostForm.Get("confirmed_library") {
		return errors.New("知识库有变化，请核对分类后再写回")
	}
	return nil
}
