package main

import (
	"database/sql"
	"net/http"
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

// nextReviewURL uses the same filtering and ordering as the article list,
// across pages. Pending supplements stay visible in the list but are skipped here.
func nextReviewURL(db queryRower, r *http.Request, current int64) (string, error) {
	filter, queue := reviewQueue(r)
	where, args := buildWhere(filter)
	args = append(args, current, current)
	var id int64
	err := db.QueryRow("SELECT d.id FROM documents d"+supplementJoin+where+`
		AND d.retention_status='active' AND d.status IN ('terms_ready','pending_class','failed')
		AND (d.status='failed' OR NOT EXISTS (SELECT 1 FROM pending_writes pw WHERE pw.document_id=d.id))
		AND COALESCE(s.status,'')<>'queued'
		AND (COALESCE(s.tail_position,0), -d.id) >
		    (COALESCE((SELECT tail_position FROM term_supplements WHERE document_id=?),0), -?)`+
		reviewQueueOrder+" LIMIT 1", args...).Scan(&id)
	if err != nil {
		return "", err
	}
	return reviewDocURL(id, queue, ""), nil
}
