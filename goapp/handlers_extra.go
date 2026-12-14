package main

import (
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reHTMLContent = regexp.MustCompile(`(?i)^\s*(<!doctype|<html)`)

func changeLibrary(db *sql.DB, c Config, docID, newLibID int64, selected map[int64]bool, explanations map[int64]string) (bool, error) {
	unlock := lockYuqueDocument(docID, false)
	if unlock == nil {
		return false, errInvalid("文章正在改分类或写回")
	}
	defer unlock()

	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	doc, err := getDocumentForOwner(tx, docID, -1)
	if err != nil {
		return false, err
	}
	if doc.FormulaState != "" {
		return false, errInvalid(formulaReviewMessage)
	}
	if newLibID <= 0 {
		return false, errInvalid("请选择知识库")
	}
	newLib, err := getLibrary(tx, newLibID)
	if err != nil {
		return false, err
	}
	if err := saveTermsInTx(tx, docID, selected, explanations); err != nil {
		return false, err
	}
	if doc.LibraryID.Valid && doc.LibraryID.Int64 == newLib.ID {
		return false, tx.Commit()
	}
	pending, err := writePending(tx, docID)
	if err != nil {
		return false, err
	}
	if pending {
		return false, errInvalid("文章还有待处理的写回任务")
	}

	status := doc.Status
	if status == "terms_ready" || status == "pending_class" {
		status = "terms_ready"
		if isPending(c, newLib) {
			status = "pending_class"
		}
	}
	docError := doc.Error
	if isWriteConflict(docError.String) {
		docError = sql.NullString{}
	}
	if _, err := tx.Exec("UPDATE documents SET library_id=?, status=?, error=? WHERE id=?", newLib.ID, status, docError, doc.ID); err != nil {
		return false, err
	}
	if err := addEvent(tx, doc.ID, "library_changed", map[string]any{"from": doc.LibraryName, "to": newLib.Name}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func libraryHandler(db *sql.DB, c Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if _, ok := requireOwnedDocument(db, r, w, id); !ok {
			return
		}
		target := reviewArticleURL(r, id)
		selected, explanations, err := parseTermForm(r)
		if err != nil {
			redirect(w, r, target, "", "保存草稿失败："+err.Error())
			return
		}
		libID, _ := strconv.ParseInt(r.PostForm.Get("library_id"), 10, 64)
		changed, err := changeLibrary(db, c, id, libID, selected, explanations)
		if err != nil {
			if saveErr := saveTerms(db, id, selected, explanations); saveErr != nil {
				redirect(w, r, target, "", "保存草稿失败："+saveErr.Error())
			} else {
				redirect(w, r, target, "", "草稿已保存，改分类失败："+err.Error())
			}
			return
		}
		msg := "已保存草稿"
		if changed {
			msg = "已保存草稿并改分类"
		}
		redirect(w, r, target, msg, "")
	}
}

// simpreadHandler 接收 SimpRead Webhook：JSON（content/html/markdown）或原始正文。
func simpreadHandler(db *sql.DB, c Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, valid := webhookUser(db, r)
		if !valid {
			user, valid = legacyIngestUser(db, r)
		}
		if !valid {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid ingest key"})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "read"})
			return
		}
		var payload map[string]any
		hasJSON := json.Unmarshal(raw, &payload) == nil
		content := ""
		if hasJSON {
			for _, key := range []string{"content", "html", "markdown"} {
				if v, ok := payload[key].(string); ok && strings.TrimSpace(v) != "" {
					content = v
					break
				}
			}
		} else {
			content = string(raw)
		}
		content = strings.TrimSpace(content)
		if content == "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "empty content"})
			return
		}
		if len(content) > 10<<20 {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "too large"})
			return
		}
		title, srcURL := "", ""
		if hasJSON {
			title, _ = payload["title"].(string)
			srcURL, _ = payload["url"].(string)
		}
		isHTML := reHTMLContent.MatchString(content)
		ext := ".md"
		if isHTML {
			ext = ".html"
		}
		sum := sha1.Sum([]byte(content))
		name := fmt.Sprintf("simpread-%s-%s%s", time.Now().Format("20060102-150405"), hex.EncodeToString(sum[:4]), ext)
		var header strings.Builder
		header.WriteString("---\n")
		if title != "" {
			header.WriteString("title: " + strings.ReplaceAll(title, "\n", " ") + "\n")
		}
		if srcURL != "" {
			header.WriteString("url: " + srcURL + "\n")
		}
		header.WriteString("---\n\n")
		os.MkdirAll(inboxDir(), 0o755)
		path := filepath.Join(inboxDir(), name)
		if err := os.WriteFile(path, []byte(header.String()+content), 0o644); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "write"})
			return
		}
		batchID := startBatchWithSourceOwner(db, c, []string{path}, "simpread", user.ID)
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "file": name, "batch_id": batchID})
	}
}
