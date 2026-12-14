package main

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
)

// clientsFor 在测试里可替换，生产就是 newYuqueClients。
var clientsFor = newYuqueClients

// YuqueConflict 表示远端被动过，需要确认后才能覆盖。
type YuqueConflict struct{ Msg string }

func (e *YuqueConflict) Error() string { return e.Msg }

func isPending(c Config, lib Library) bool { return lib.Name == c.Yuque.PendingLibrary }

func yuqueReady(c Config, lib Library) bool {
	hasAuth := c.Yuque.Token != "" || (c.Yuque.Session != "" && c.Yuque.Ctoken != "")
	return hasAuth && lib.Namespace != "" && lib.Slug != ""
}

// slugFinder 是可选能力：语雀库里已有同 slug 文档时接管它，避免 slug_exists 卡死。
type slugFinder interface {
	FindDocBySlug(ns, repo, slug string) (int64, error)
}

func isSlugExists(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "slug_exists") || strings.Contains(msg, "slug already exists")
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.TrimSpace(err.Error())
	return strings.HasPrefix(msg, "404 ") || strings.Contains(msg, `"status":404`) || strings.Contains(msg, `"status": 404`)
}

func findOrCreateDoc(client YuqueClient, ns, repo, title, body, slug string) (DocRef, error) {
	ref, err := client.CreateDoc(ns, repo, title, body, slug)
	if err == nil {
		ref.Created = true
		return ref, nil
	}
	if !isSlugExists(err) {
		return ref, err
	}
	finder, ok := client.(slugFinder)
	if !ok {
		return ref, err
	}
	id, ferr := finder.FindDocBySlug(ns, repo, slug)
	if ferr != nil || id <= 0 {
		return ref, err
	}
	log.Printf("语雀 slug 已存在，接管旧文档 ns=%s repo=%s slug=%s id=%d", ns, repo, slug, id)
	return DocRef{ID: id}, nil
}

// ensureTOC 建档/写回后兜底：不在目录里就插到顶部，失败只返回提示。
func ensureTOC(client YuqueClient, lib Library, docID int64, check bool) string {
	if client == nil {
		return ""
	}
	if check {
		nodes, err := client.GetTOC(lib.Namespace, lib.Slug)
		if err != nil {
			return "文档已建，但没加进语雀目录：" + err.Error()
		}
		for _, n := range nodes {
			if n.DocID == docID {
				return ""
			}
		}
	}
	if err := client.PrependTOC(lib.Namespace, lib.Slug, docID); err != nil {
		return "文档已建，但没加进语雀目录：" + err.Error()
	}
	return ""
}

type yuqueBinding struct {
	id   int64
	hash string
}

func hasLibraryCorrection(db queryRower, docID int64) (bool, error) {
	var corrected bool
	err := db.QueryRow("SELECT EXISTS (SELECT 1 FROM events WHERE document_id=? AND type='library_changed')", docID).Scan(&corrected)
	return corrected, err
}

func targetYuqueBinding(db queryRower, doc Document, lib Library) (yuqueBinding, error) {
	if doc.YuqueDocID.Valid {
		if !doc.YuqueLibraryID.Valid {
			return yuqueBinding{}, errInvalid("无法确定已关联文档所在的语雀库")
		}
		bound, err := getLibrary(db, doc.YuqueLibraryID.Int64)
		if err != nil {
			return yuqueBinding{}, err
		}
		if bound.Namespace == lib.Namespace && bound.Slug == lib.Slug {
			return yuqueBinding{doc.YuqueDocID.Int64, doc.YuqueBodyHash.String}, nil
		}
	}
	var binding yuqueBinding
	err := db.QueryRow(`SELECT json_extract(e.payload_json, '$.old_doc_id'),
		COALESCE(json_extract(e.payload_json, '$.old_body_hash'), '')
		FROM events e JOIN libraries l ON l.id=json_extract(e.payload_json, '$.old_library_id')
		WHERE e.document_id=? AND e.type='yuque_binding_changed' AND l.yuque_namespace=? AND l.yuque_slug=?
		ORDER BY e.id DESC LIMIT 1`, doc.ID, lib.Namespace, lib.Slug).Scan(&binding.id, &binding.hash)
	if err == sql.ErrNoRows {
		err = nil
	}
	return binding, err
}

func saveYuqueBinding(db *sql.DB, doc Document, lib Library, binding yuqueBinding, created bool) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE documents SET yuque_doc_id=?, yuque_library_id=?, yuque_body_hash=? WHERE id=?`, binding.id, lib.ID, nullable(binding.hash), doc.ID); err != nil {
		return err
	}
	if doc.YuqueDocID.Valid && doc.YuqueLibraryID.Valid && doc.YuqueDocID.Int64 != binding.id {
		if err := addEvent(tx, doc.ID, "yuque_binding_changed", map[string]any{
			"old_library_id": doc.YuqueLibraryID.Int64, "old_doc_id": doc.YuqueDocID.Int64,
			"old_body_hash": nullable(doc.YuqueBodyHash.String), "library_id": lib.ID, "doc_id": binding.id,
		}); err != nil {
			return err
		}
	}
	if created {
		if err := addEvent(tx, doc.ID, "created", map[string]any{"library": lib.Name, "doc_id": binding.id}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func markdownBody(remote RemoteDoc) bool {
	return (remote.Format == "" || remote.Format == "markdown") && remote.Body != nil && strings.TrimSpace(*remote.Body) != ""
}

func sameMarkdown(first, second string) bool {
	normalized := func(body string) string {
		return strings.TrimRight(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	}
	return normalized(first) == normalized(second)
}

func matchesDraft(body string, doc Document) bool {
	return sameMarkdown(body, doc.RawMD) || sameMarkdown(body, withSourceCite(doc.RawMD, doc.SourceURL))
}

func checkYuqueBody(remote RemoteDoc, binding yuqueBinding, doc Document, rendered string, force bool) (bool, error) {
	if markdownBody(remote) && sameMarkdown(*remote.Body, rendered) {
		return true, nil
	}
	if force {
		return false, nil
	}
	if remote.Format != "" && remote.Format != "markdown" {
		return false, &YuqueConflict{remoteConflictLake}
	}
	if !markdownBody(remote) {
		return false, &YuqueConflict{remoteConflictUnverified}
	}
	if binding.hash == "" {
		if !matchesDraft(*remote.Body, doc) {
			return false, &YuqueConflict{remoteConflictUnverified}
		}
	} else if contentHash(*remote.Body) != binding.hash {
		return false, &YuqueConflict{remoteConflictBody}
	}
	return false, nil
}

func readYuqueHash(client YuqueClient, lib Library, id int64, submitted string) string {
	if remote, err := client.GetDoc(lib.Namespace, lib.Slug, id); err == nil && markdownBody(remote) {
		return contentHash(*remote.Body)
	}
	return contentHash(submitted)
}

// writeBack 渲染 → 冲突检查 → 更新语雀 → 回读 → 兜底目录。
func writeBack(db *sql.DB, c Config, docID int64, anns []Annotation, force bool) ([]string, error) {
	return writeConfirmed(db, c, writeJob{docID: docID, anns: anns, force: force})
}

func writeConfirmed(db *sql.DB, c Config, job writeJob) ([]string, error) {
	docID, anns, force := job.docID, job.anns, job.force
	if yuqueB.blocked() {
		return nil, &YuqueError{"语雀限流中（429），词条已生成；等限流解除后点“写回”即可建档并进目录。"}
	}
	doc, err := getDocument(db, docID)
	if err != nil {
		return nil, err
	}
	if doc.FormulaState != "" {
		return nil, errInvalid(formulaReviewMessage)
	}
	if !doc.LibraryID.Valid {
		return nil, fmt.Errorf("文档未分类")
	}
	lib, err := getLibrary(db, doc.LibraryID.Int64)
	if err != nil {
		return nil, err
	}
	if lib.Namespace == "" || lib.Slug == "" {
		return nil, &YuqueError{"库「" + lib.Name + "」未配置 namespace/slug"}
	}
	client := clientsFor(c)
	if client == nil {
		return nil, &YuqueError{"未配置语雀 token"}
	}

	binding, err := targetYuqueBinding(db, doc, lib)
	if err != nil {
		return nil, err
	}
	if job.target != nil && (job.target.Owner != doc.OwnerID || job.target.Target != writeDestination(doc, lib, binding, job)) {
		return nil, &YuqueConflict{"文章或写回目标已变化，已停止写回，请重新审核"}
	}
	var warnings []string
	var active []Annotation
	var empty []string
	for _, a := range anns {
		if strings.TrimSpace(a.Explanation) == "" {
			empty = append(empty, a.Term)
			continue
		}
		active = append(active, a)
	}
	rendered, missing := renderMarkdown(withSourceCite(doc.RawMD, doc.SourceURL), active, c.AnnotateFirstParaOnly)
	rendered, imageNotes := localizeImages(c, doc, rendered)
	warnings = append(warnings, imageNotes...)

	slug := "kb-" + shortHash(doc.ContentHash)
	var remote RemoteDoc
	alreadyWritten := false
	if binding.id > 0 {
		remote, err = client.GetDoc(lib.Namespace, lib.Slug, binding.id)
		if isNotFound(err) {
			if job.target != nil && force {
				return nil, &YuqueConflict{"原语雀文档已不存在，请重新确认写回目标"}
			}
			addEvent(db, docID, "remote_missing", map[string]any{"old_doc_id": binding.id, "library_id": lib.ID})
			binding = yuqueBinding{}
		} else if err != nil {
			return nil, err
		} else if alreadyWritten, err = checkYuqueBody(remote, binding, doc, rendered, force); err != nil {
			return nil, err
		}
	}

	yuqueURL := fmt.Sprintf("https://www.yuque.com/%s/%s/kb-%s", lib.Namespace, lib.Slug, shortHash(doc.ContentHash))
	bk := backupConfig(c)
	backupNote := ""
	runBackup := func() {
		res := backupArticle(db, c, doc, lib.Name, rendered, yuqueURL, len(active))
		if res == nil && bk.Required {
			res = map[string]any{"status": "failed", "error": "未配置 GitHub 备份仓库"}
		}
		if res != nil && res["status"] == "failed" {
			backupNote = fmt.Sprintf("GitHub 备份失败：%v", res["error"])
			addEvent(db, docID, "backup_github", res)
		}
	}
	if bk.Enabled && bk.Order != "after" {
		runBackup()
		if bk.Required && backupNote != "" {
			return nil, &YuqueError{backupNote}
		}
	}
	created := false
	if binding.id <= 0 {
		ref, err := findOrCreateDoc(client, lib.Namespace, lib.Slug, doc.Title, rendered, slug)
		if err != nil {
			return nil, err
		}
		if ref.ID <= 0 {
			return nil, &YuqueError{"语雀返回了空文档 ID"}
		}
		binding.id, created = ref.ID, ref.Created
		if !created {
			remote, err = client.GetDoc(lib.Namespace, lib.Slug, binding.id)
			if err != nil {
				return nil, err
			}
			if alreadyWritten, err = checkYuqueBody(remote, binding, doc, rendered, force); err != nil {
				return nil, err
			}
		}
	}
	if !created && !alreadyWritten {
		if err := client.UpdateDoc(lib.Namespace, lib.Slug, binding.id, doc.Title, rendered); err != nil {
			return nil, err
		}
	}
	if alreadyWritten {
		binding.hash = contentHash(*remote.Body)
	} else if job.target != nil {
		confirmed, readErr := client.GetDoc(lib.Namespace, lib.Slug, binding.id)
		if readErr != nil || !markdownBody(confirmed) || !sameMarkdown(*confirmed.Body, rendered) {
			return nil, &YuqueConflict{"语雀写入后未能核对正文，已保留草稿，请核对远端内容"}
		}
		binding.hash = contentHash(*confirmed.Body)
	} else {
		binding.hash = readYuqueHash(client, lib, binding.id, rendered)
	}
	if err := saveYuqueBinding(db, doc, lib, binding, created); err != nil {
		return nil, err
	}

	if bk.Enabled && bk.Order == "after" {
		runBackup()
		if bk.Required && backupNote != "" {
			return nil, &YuqueError{backupNote}
		}
	}
	note := ensureTOC(client, lib, binding.id, !created)
	if err := finishWrite(db, docID, c.Retention.AutoArchiveWritten, job.target, map[string]any{
		"missing": missing, "terms": len(active), "doc_id": binding.id, "library_id": lib.ID,
	}); err != nil {
		return nil, err
	}
	warnings = append(warnings, missing...)
	for _, t := range empty {
		warnings = append(warnings, t+"（释义为空，已跳过）")
	}
	if note != "" {
		warnings = append(warnings, note)
	}
	if backupNote != "" {
		warnings = append(warnings, backupNote)
	}
	return warnings, nil
}

func finishWrite(db *sql.DB, docID int64, archive bool, target *confirmedWrite, payload map[string]any) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	status := "written"
	if target != nil {
		terms, err := listTerms(tx, docID)
		if err != nil {
			return err
		}
		if target.Draft != writeDigest(terms) {
			status = "terms_ready"
			archive = false
			payload["newer_draft"] = true
		}
		payload["draft"] = target.Draft
	}
	if _, err := tx.Exec("UPDATE documents SET status=?, error=NULL WHERE id=?", status, docID); err != nil {
		return err
	}
	if err := addEvent(tx, docID, "written_to_yuque", payload); err != nil {
		return err
	}
	if archive {
		result, err := tx.Exec("UPDATE documents SET retention_status='archived', archived_at=datetime('now'), deleted_at=NULL WHERE id=? AND retention_status='active'", docID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count > 0 {
			if err := addEvent(tx, docID, "retention_archived", map[string]any{"reason": "auto_archive_written"}); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec("DELETE FROM pending_writes WHERE document_id=?", docID); err != nil {
		return err
	}
	return tx.Commit()
}

// markFailed 失败收口：状态置 failed 并留错因。
func markFailed(db *sql.DB, docID int64, err error) {
	db.Exec("UPDATE documents SET status='failed', error=? WHERE id=?", truncate(err.Error(), 500), docID)
	addEvent(db, docID, "error", map[string]any{"error": truncate(err.Error(), 500)})
}

// shortHash 取前 10 位；异常短哈希也不会 panic。
func shortHash(h string) string {
	if len(h) > 10 {
		return h[:10]
	}
	return h
}
