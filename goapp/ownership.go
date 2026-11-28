package main

import (
	"database/sql"
	"net/http"
	"strconv"
)

func requireOwnedDocument(db *sql.DB, r *http.Request, w http.ResponseWriter, id int64) (Document, bool) {
	doc, err := getDocumentForOwner(db, id, ownerID(r))
	if err != nil {
		http.NotFound(w, r)
		return Document{}, false
	}
	return doc, true
}

func ownedDocumentIDs(db *sql.DB, ids []int64, owner int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		var found int64
		if db.QueryRow("SELECT id FROM documents WHERE id=? AND owner_id=?", id, owner).Scan(&found) == nil {
			out = append(out, found)
		}
	}
	return out
}

func pendingWriteCountForOwner(db *sql.DB, owner int64) int {
	var count int
	if db.QueryRow(`SELECT COUNT(*) FROM pending_writes pw
		JOIN documents d ON d.id=pw.document_id WHERE d.owner_id=?`, owner).Scan(&count) != nil {
		return 0
	}
	return count
}

func nextDocURLForOwner(db *sql.DB, current, owner int64) (string, bool) {
	var id int64
	err := db.QueryRow(`SELECT id FROM documents WHERE id<? AND owner_id=? AND retention_status='active'
		AND status IN ('terms_ready','pending_class','failed')
		AND (status='failed' OR NOT EXISTS (SELECT 1 FROM pending_writes pw WHERE pw.document_id=documents.id))
		ORDER BY id DESC LIMIT 1`, current, owner).Scan(&id)
	if err != nil {
		return "/?done=1", false
	}
	return "/docs/" + strconv.FormatInt(id, 10), true
}
