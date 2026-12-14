package main

import (
	"database/sql"
	"encoding/json"
	"strings"
)

type Library struct {
	ID         int64
	Name       string
	Namespace  string
	Slug       string
	Multiplier float64
}

type Document struct {
	ID              int64
	OwnerID         int64
	SourceURL       string
	Title           string
	Author          string
	RawMD           string
	FormulaState    string
	ContentHash     string
	Units           int
	Status          string
	LibraryID       sql.NullInt64
	YuqueDocID      sql.NullInt64
	YuqueLibraryID  sql.NullInt64
	YuqueBodyHash   sql.NullString
	ScoresJSON      string
	Error           sql.NullString
	CreatedAt       string
	Retention       string
	Stage           sql.NullString
	DeadlineAt      sql.NullString
	LibraryName     string
	TermCount       int
	SelectedCount   int
	AnnotatedCount  int
	TopScore        float64
	HasScore        bool
	Badge           string
	SupplementState string
	SupplementError string
}

type Term struct {
	Edited      bool
	Extensions  []termExtension `json:",omitempty"`
	Revision    int64
	ID          int64
	DocumentID  int64
	Term        string
	Type        string
	Importance  float64
	ParaIndex   int
	Explanation string
	SourcesJSON string
	Selected    bool
	Manual      bool
}

func listLibraries(db *sql.DB) ([]Library, error) {
	rows, err := db.Query("SELECT id, name, yuque_namespace, yuque_slug, multiplier FROM libraries ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Library
	for rows.Next() {
		var l Library
		if err := rows.Scan(&l.ID, &l.Name, &l.Namespace, &l.Slug, &l.Multiplier); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func getLibrary(db queryRower, id int64) (Library, error) {
	var l Library
	err := db.QueryRow("SELECT id, name, yuque_namespace, yuque_slug, multiplier FROM libraries WHERE id=?", id).
		Scan(&l.ID, &l.Name, &l.Namespace, &l.Slug, &l.Multiplier)
	return l, err
}

const docColumns = `d.id, d.owner_id, COALESCE(d.source_url,''), d.title, COALESCE(d.author,''), d.raw_md, d.formula_state,
	d.content_hash, d.units, d.status, d.library_id, d.yuque_doc_id, d.yuque_library_id, d.yuque_body_hash,
	COALESCE(d.scores_json,''), d.error, d.created_at, d.retention_status, d.stage, d.deadline_at,
	COALESCE(l.name,''), COALESCE(s.status,''), COALESCE(s.error,'')`

const supplementJoin = " LEFT JOIN term_supplements s ON s.document_id=d.id"
const reviewQueueOrder = " ORDER BY COALESCE(s.tail_position,0), d.id DESC"

type queryRower interface {
	QueryRow(string, ...any) *sql.Row
}

func scanDoc(rows interface{ Scan(...any) error }) (Document, error) {
	var d Document
	err := rows.Scan(&d.ID, &d.OwnerID, &d.SourceURL, &d.Title, &d.Author, &d.RawMD, &d.FormulaState, &d.ContentHash, &d.Units,
		&d.Status, &d.LibraryID, &d.YuqueDocID, &d.YuqueLibraryID, &d.YuqueBodyHash, &d.ScoresJSON, &d.Error,
		&d.CreatedAt, &d.Retention, &d.Stage, &d.DeadlineAt, &d.LibraryName, &d.SupplementState, &d.SupplementError)
	return d, err
}

// getDocument 保持流水线和旧测试的无范围调用，网页请求使用 getDocumentForOwner。
func getDocument(db *sql.DB, id int64) (Document, error) {
	return getDocumentForOwner(db, id, -1)
}

func getDocumentForOwner(db queryRower, id, ownerID int64) (Document, error) {
	query := "SELECT " + docColumns + " FROM documents d LEFT JOIN libraries l ON l.id=d.library_id" + supplementJoin + " WHERE d.id=?"
	args := []any{id}
	if ownerID >= 0 {
		query += " AND d.owner_id=?"
		args = append(args, ownerID)
	}
	return scanDoc(db.QueryRow(query, args...))
}

// listDocuments 对应 index 的筛选：用户、库、保留状态、搜索词、分页。
type listFilter struct {
	OwnerID   int64
	OwnerSet  bool
	LibID     int64
	Retention string
	Query     string
	Status    string
	Limit     int
	Offset    int
}

func buildWhere(f listFilter) (string, []any) {
	var where []string
	var params []any
	if f.OwnerSet {
		where = append(where, "d.owner_id=?")
		params = append(params, f.OwnerID)
	}
	if f.LibID > 0 {
		where = append(where, "d.library_id=?")
		params = append(params, f.LibID)
	}
	if f.Retention != "all" {
		where = append(where, "d.retention_status=?")
		params = append(params, f.Retention)
	}
	if f.Retention == "active" {
		where = append(where, "d.status IN ('pending_class','failed','terms_ready')")
	}
	if f.Status == "processing" {
		where = append(where, "d.status IN ('imported','classified','created')")
	} else if f.Status != "" {
		where = append(where, "d.status=?")
		params = append(params, f.Status)
	}
	if f.Query != "" {
		where = append(where, "(d.title LIKE ? OR COALESCE(d.source_url,'') LIKE ?)")
		like := "%" + f.Query + "%"
		params = append(params, like, like)
	}
	if len(where) == 0 {
		return "", params
	}
	return " WHERE " + strings.Join(where, " AND "), params
}

func countDocuments(db *sql.DB, f listFilter) (int, error) {
	where, params := buildWhere(f)
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM documents d"+where, params...).Scan(&n)
	return n, err
}

func listDocuments(db *sql.DB, f listFilter) ([]Document, error) {
	where, params := buildWhere(f)
	q := "SELECT " + docColumns + `, 
		(SELECT COUNT(*) FROM terms t WHERE t.document_id=d.id),
		(SELECT COUNT(*) FROM terms t WHERE t.document_id=d.id AND t.selected=1),
		(SELECT COUNT(*) FROM terms t WHERE t.document_id=d.id AND TRIM(COALESCE(t.explanation,'')) <> '')
		FROM documents d LEFT JOIN libraries l ON l.id=d.library_id` + supplementJoin + where +
		reviewQueueOrder + " LIMIT ? OFFSET ?"
	params = append(params, f.Limit, f.Offset)
	rows, err := db.Query(q, params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Document
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.OwnerID, &d.SourceURL, &d.Title, &d.Author, &d.RawMD, &d.FormulaState, &d.ContentHash, &d.Units,
			&d.Status, &d.LibraryID, &d.YuqueDocID, &d.YuqueLibraryID, &d.YuqueBodyHash, &d.ScoresJSON, &d.Error,
			&d.CreatedAt, &d.Retention, &d.Stage, &d.DeadlineAt, &d.LibraryName, &d.SupplementState, &d.SupplementError,
			&d.TermCount, &d.SelectedCount, &d.AnnotatedCount); err != nil {
			return nil, err
		}
		out = append(out, decorate(d))
	}
	return out, rows.Err()
}

// decorate 算 top_score 和列表徽标（跟 main.py 一致）。
func decorate(d Document) Document {
	if d.ScoresJSON != "" {
		var scores map[string]float64
		if json.Unmarshal([]byte(d.ScoresJSON), &scores) == nil {
			for _, v := range scores {
				if !d.HasScore || v > d.TopScore {
					d.TopScore, d.HasScore = v, true
				}
			}
		}
	}
	switch d.Status {
	case "pending_class", "failed", "terms_ready", "written":
		d.Badge = d.Status
	default:
		if d.AnnotatedCount > 0 {
			d.Badge = "terms_ready"
		}
	}
	return d
}

type queryer interface {
	Query(string, ...any) (*sql.Rows, error)
}

func listTerms(db queryer, docID int64) ([]Term, error) {
	rows, err := db.Query(`SELECT id, document_id, term, COALESCE(type,''), COALESCE(importance,0),
		COALESCE(para_index,0), COALESCE(explanation,''), COALESCE(sources_json,''), selected, manual, revision,COALESCE(explanation_edited,0)
		, `+extensionListSQL+` FROM terms WHERE document_id=? ORDER BY para_index, id`, docID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Term
	for rows.Next() {
		var t Term
		var extensions string
		if err := rows.Scan(&t.ID, &t.DocumentID, &t.Term, &t.Type, &t.Importance, &t.ParaIndex,
			&t.Explanation, &t.SourcesJSON, &t.Selected, &t.Manual, &t.Revision, &t.Edited, &extensions); err != nil {
			return nil, err
		}
		if extensions != "[]" {
			if err := json.Unmarshal([]byte(extensions), &t.Extensions); err != nil {
				return nil, err
			}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func addEvent(db interface {
	Exec(string, ...any) (sql.Result, error)
}, docID int64, kind string, payload any) error {
	var doc any
	if docID > 0 {
		doc = docID
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.Exec("INSERT INTO events (document_id, type, payload_json) VALUES (?,?,?)", doc, kind, string(b))
	return err
}
