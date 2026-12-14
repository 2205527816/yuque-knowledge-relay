package main

import (
	"database/sql"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS libraries (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    yuque_namespace TEXT NOT NULL,
    yuque_slug TEXT NOT NULL,
    multiplier REAL NOT NULL DEFAULT 1.0,
    profile_path TEXT,
    profile_version INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS documents (
    id INTEGER PRIMARY KEY,
    owner_id INTEGER NOT NULL DEFAULT 0,
    source_url TEXT,
    title TEXT NOT NULL,
    author TEXT,
    published_at TEXT,
    raw_md TEXT NOT NULL,
    formula_state TEXT NOT NULL DEFAULT '',
    content_hash TEXT NOT NULL,
    units INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'imported',
    library_id INTEGER REFERENCES libraries(id),
    scores_json TEXT,
    yuque_doc_id INTEGER,
    yuque_library_id INTEGER REFERENCES libraries(id),
    yuque_body_hash TEXT,
    error TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    retention_status TEXT NOT NULL DEFAULT 'active',
    archived_at TEXT,
    deleted_at TEXT,
    deadline_at TEXT,
    batch_id INTEGER,
    stage TEXT,
    stage_detail TEXT,
    stage_pct INTEGER,
    UNIQUE(owner_id, content_hash),
    UNIQUE(owner_id, yuque_doc_id)
);
CREATE TABLE IF NOT EXISTS terms (
    id INTEGER PRIMARY KEY,
    document_id INTEGER NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    term TEXT NOT NULL,
    type TEXT,
    importance REAL,
    para_index INTEGER,
    explanation TEXT,
    sources_json TEXT,
    selected INTEGER NOT NULL DEFAULT 1,
    manual INTEGER NOT NULL DEFAULT 0,
    UNIQUE (document_id, term)
);
CREATE TABLE IF NOT EXISTS term_extensions (
    term_id INTEGER NOT NULL REFERENCES terms(id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    word TEXT NOT NULL,
    source_word TEXT NOT NULL,
    explanation TEXT NOT NULL,
    selected INTEGER NOT NULL,
    PRIMARY KEY(term_id, position),
    UNIQUE(term_id, word)
);
CREATE TABLE IF NOT EXISTS glossary (
    owner_id INTEGER NOT NULL DEFAULT 0,
    term TEXT NOT NULL,
    library_id INTEGER NOT NULL REFERENCES libraries(id),
    explanation TEXT NOT NULL,
    sources_json TEXT,
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (owner_id, term, library_id)
);
CREATE TABLE IF NOT EXISTS events (
    id INTEGER PRIMARY KEY,
    document_id INTEGER REFERENCES documents(id) ON DELETE CASCADE,
    type TEXT NOT NULL,
    payload_json TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS backups (
    id INTEGER PRIMARY KEY,
    document_id INTEGER NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    path TEXT,
    content_sha TEXT,
    blob_sha TEXT,
    commit_sha TEXT,
    status TEXT NOT NULL,
    error TEXT,
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (document_id, provider)
);
CREATE TABLE IF NOT EXISTS settings (
    key TEXT PRIMARY KEY,
    value TEXT
);
CREATE TABLE IF NOT EXISTS pending_writes (
    document_id INTEGER PRIMARY KEY,
    force INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS term_supplements (
    document_id INTEGER PRIMARY KEY REFERENCES documents(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('queued','done','failed')),
    revision TEXT NOT NULL,
    queued_at TEXT NOT NULL,
    tail_position INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS batches (
    id INTEGER PRIMARY KEY,
    owner_id INTEGER NOT NULL DEFAULT 0,
    source TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'running',
    total INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    finished_at TEXT
);
CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'user',
    is_active INTEGER NOT NULL DEFAULT 1,
    must_change_password INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    last_login_at TEXT
);
CREATE TABLE IF NOT EXISTS sessions (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    csrf_hash TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    last_seen_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS webhook_tokens (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    label TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    last_used_at TEXT,
    revoked_at TEXT
);
`

// openDB 打开同一个 kb.db；WAL 和当时 Python 版一致。
func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(30000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	return db, nil
}

// initDB 建表并迁移旧版全局文章表到按 owner_id 隔离的结构。
func initDB(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if err := addLegacyColumns(db); err != nil {
		return err
	}
	if err := migrateOwnership(db); err != nil {
		return err
	}
	for _, query := range []string{
		"UPDATE documents SET yuque_library_id=library_id WHERE yuque_doc_id IS NOT NULL AND yuque_library_id IS NULL AND library_id IS NOT NULL",
		"CREATE INDEX IF NOT EXISTS idx_documents_owner_retention ON documents(owner_id, retention_status, id)",
		"CREATE INDEX IF NOT EXISTS idx_documents_owner_batch ON documents(owner_id, batch_id)",
		"CREATE INDEX IF NOT EXISTS idx_documents_owner_source ON documents(owner_id, source_url)",
		"CREATE INDEX IF NOT EXISTS idx_batches_owner ON batches(owner_id, id)",
		"CREATE INDEX IF NOT EXISTS idx_glossary_owner ON glossary(owner_id, term, library_id)",
	} {
		if _, err := db.Exec(query); err != nil {
			return err
		}
	}
	_, err := db.Exec("UPDATE documents SET retention_status='active' WHERE retention_status IS NULL OR retention_status='' ")
	return err
}

func bootstrapLibraries(db *sql.DB, config Config) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var populated bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM libraries)").Scan(&populated); err != nil || populated {
		return err
	}
	for _, library := range config.Libraries {
		if library.Name == "" || strings.ContainsAny(library.Name, "/\\") {
			return fmt.Errorf("知识库名称无效: %q", library.Name)
		}
		if library.Multiplier == 0 {
			library.Multiplier = 1
		}
		if _, err := tx.Exec("INSERT INTO libraries (name, yuque_namespace, yuque_slug, multiplier) VALUES (?, ?, ?, ?)",
			library.Name, library.Namespace, library.Slug, library.Multiplier); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func addLegacyColumns(db *sql.DB) error {
	ext, err := tableColumns(db, "term_extensions")
	if err != nil {
		return err
	}
	if !ext["origin"] {
		if _, err = db.Exec("ALTER TABLE term_extensions ADD COLUMN origin TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if !ext["edited"] {
		if _, err = db.Exec("ALTER TABLE term_extensions ADD COLUMN edited INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	cols, err := tableColumns(db, "documents")
	if err != nil {
		return err
	}
	for _, c := range []struct{ name, ddl string }{
		{"owner_id", "owner_id INTEGER NOT NULL DEFAULT 0"},
		{"retention_status", "retention_status TEXT NOT NULL DEFAULT 'active'"},
		{"archived_at", "archived_at TEXT"},
		{"deleted_at", "deleted_at TEXT"},
		{"deadline_at", "deadline_at TEXT"},
		{"batch_id", "batch_id INTEGER"},
		{"stage", "stage TEXT"},
		{"stage_detail", "stage_detail TEXT"},
		{"stage_pct", "stage_pct INTEGER"},
		{"formula_state", "formula_state TEXT NOT NULL DEFAULT ''"},
		{"yuque_library_id", "yuque_library_id INTEGER REFERENCES libraries(id)"},
	} {
		if !cols[c.name] {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE documents ADD COLUMN %s", c.ddl)); err != nil {
				return err
			}
			cols[c.name] = true
		}
	}
	batchCols, err := tableColumns(db, "batches")
	if err != nil {
		return err
	}
	if !batchCols["owner_id"] {
		if _, err := db.Exec("ALTER TABLE batches ADD COLUMN owner_id INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	glossaryCols, err := tableColumns(db, "glossary")
	if err != nil {
		return err
	}
	if !glossaryCols["owner_id"] {
		if _, err := db.Exec("ALTER TABLE glossary ADD COLUMN owner_id INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	termCols, err := tableColumns(db, "terms")
	if err != nil {
		return err
	}
	if !termCols["revision"] {
		if _, err := db.Exec("ALTER TABLE terms ADD COLUMN revision INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	for column, kind := range map[string]string{"explanation_edited": "INTEGER", "selection_edited": "INTEGER", "updated_at": "TEXT"} {
		if !termCols[column] {
			if _, err := db.Exec("ALTER TABLE terms ADD COLUMN " + column + " " + kind); err != nil {
				return err
			}
		}
	}
	pendingCols, err := tableColumns(db, "pending_writes")
	if err != nil {
		return err
	}
	if !pendingCols["confirmed_target"] {
		if _, err := db.Exec("ALTER TABLE pending_writes ADD COLUMN confirmed_target TEXT"); err != nil {
			return err
		}
	}
	if !pendingCols["annotations"] {
		if _, err := db.Exec("ALTER TABLE pending_writes ADD COLUMN annotations TEXT"); err != nil {
			return err
		}
	}
	if err == nil && len(pendingCols) > 0 && !pendingCols["attempts"] {
		_, _ = db.Exec("ALTER TABLE pending_writes ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0")
	}
	return nil
}

func migrateOwnership(db *sql.DB) error {
	var documentSQL string
	_ = db.QueryRow("SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='documents'").Scan(&documentSQL)
	if strings.Contains(documentSQL, "content_hash TEXT NOT NULL UNIQUE") || strings.Contains(documentSQL, "yuque_doc_id INTEGER UNIQUE") {
		if err := rebuildDocuments(db); err != nil {
			return err
		}
	}
	var glossarySQL string
	_ = db.QueryRow("SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='glossary'").Scan(&glossarySQL)
	if strings.Contains(glossarySQL, "UNIQUE (term, library_id)") || strings.Contains(glossarySQL, "UNIQUE(term, library_id)") {
		if err := rebuildGlossary(db); err != nil {
			return err
		}
	}
	return nil
}

func rebuildDocuments(db *sql.DB) error {
	if _, err := db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		return err
	}
	defer db.Exec("PRAGMA foreign_keys=ON")
	if _, err := db.Exec("DROP TABLE IF EXISTS documents_new"); err != nil {
		return err
	}
	const create = `CREATE TABLE documents_new (
		id INTEGER PRIMARY KEY,
		owner_id INTEGER NOT NULL DEFAULT 0,
		source_url TEXT,
		title TEXT NOT NULL,
		author TEXT,
		published_at TEXT,
		raw_md TEXT NOT NULL,
		formula_state TEXT NOT NULL DEFAULT '',
		content_hash TEXT NOT NULL,
		units INTEGER NOT NULL,
		status TEXT NOT NULL DEFAULT 'imported',
		library_id INTEGER REFERENCES libraries(id),
		scores_json TEXT,
		yuque_doc_id INTEGER,
		yuque_library_id INTEGER REFERENCES libraries(id),
		yuque_body_hash TEXT,
		error TEXT,
		created_at TEXT NOT NULL DEFAULT (datetime('now')),
		retention_status TEXT NOT NULL DEFAULT 'active',
		archived_at TEXT,
		deleted_at TEXT,
		deadline_at TEXT,
		batch_id INTEGER,
		stage TEXT,
		stage_detail TEXT,
		stage_pct INTEGER,
		UNIQUE(owner_id, content_hash),
		UNIQUE(owner_id, yuque_doc_id)
	)`
	if _, err := db.Exec(create); err != nil {
		return err
	}
	_, err := db.Exec(`INSERT INTO documents_new
		(id, owner_id, source_url, title, author, published_at, raw_md, formula_state, content_hash, units, status,
		 library_id, scores_json, yuque_doc_id, yuque_library_id, yuque_body_hash, error, created_at, retention_status,
		 archived_at, deleted_at, deadline_at, batch_id, stage, stage_detail, stage_pct)
		SELECT id, owner_id, source_url, title, author, published_at, raw_md, formula_state, content_hash, units, status,
		 library_id, scores_json, yuque_doc_id, yuque_library_id, yuque_body_hash, error, created_at, retention_status,
		 archived_at, deleted_at, deadline_at, batch_id, stage, stage_detail, stage_pct FROM documents`)
	if err != nil {
		return err
	}
	if _, err := db.Exec("DROP TABLE documents"); err != nil {
		return err
	}
	_, err = db.Exec("ALTER TABLE documents_new RENAME TO documents")
	return err
}

func rebuildGlossary(db *sql.DB) error {
	if _, err := db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		return err
	}
	defer db.Exec("PRAGMA foreign_keys=ON")
	if _, err := db.Exec("DROP TABLE IF EXISTS glossary_new"); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE glossary_new (
		owner_id INTEGER NOT NULL DEFAULT 0,
		term TEXT NOT NULL,
		library_id INTEGER NOT NULL REFERENCES libraries(id),
		explanation TEXT NOT NULL,
		sources_json TEXT,
		updated_at TEXT NOT NULL DEFAULT (datetime('now')),
		UNIQUE(owner_id, term, library_id)
	)`); err != nil {
		return err
	}
	if _, err := db.Exec(`INSERT INTO glossary_new (owner_id, term, library_id, explanation, sources_json, updated_at)
		SELECT owner_id, term, library_id, explanation, sources_json, updated_at FROM glossary`); err != nil {
		return err
	}
	if _, err := db.Exec("DROP TABLE glossary"); err != nil {
		return err
	}
	_, err := db.Exec("ALTER TABLE glossary_new RENAME TO glossary")
	return err
}

func migrateOwnerRows(db *sql.DB, ownerID int64) error {
	if ownerID <= 0 {
		return nil
	}
	for _, query := range []string{
		"UPDATE documents SET owner_id=? WHERE owner_id=0",
		"UPDATE batches SET owner_id=? WHERE owner_id=0",
		"UPDATE glossary SET owner_id=? WHERE owner_id=0",
	} {
		if _, err := db.Exec(query, ownerID); err != nil {
			return err
		}
	}
	return nil
}

func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
