package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"sync"
)

type writeJob struct {
	target *confirmedWrite
	docID  int64
	anns   []Annotation
	force  bool
}

var (
	writeCh     chan writeJob
	writeOnce   sync.Once
	writeWorker *sync.WaitGroup
)

// pending_writes 让写回作业跨重启：只有写回成功才删行，失败累加 attempts，超限才放弃。
const pendingWritesSchema = `
CREATE TABLE IF NOT EXISTS pending_writes (
    document_id INTEGER PRIMARY KEY,
    force INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);`

const maxWriteAttempts = 3

func persistWrite(db interface {
	Exec(string, ...any) (sql.Result, error)
}, docID int64, force bool) error {
	f := 0
	if force {
		f = 1
	}
	// force 只能升不能降：后到的普通提交不能把强制覆盖洗掉
	_, err := db.Exec(`INSERT INTO pending_writes (document_id, force) VALUES (?, ?)
		ON CONFLICT(document_id) DO UPDATE SET force=max(force, excluded.force)`, docID, f)
	return err
}

func clearPersistedWrite(db *sql.DB, docID int64) {
	db.Exec("DELETE FROM pending_writes WHERE document_id=?", docID)
}

// bumpWriteAttempt 失败后累加；达到上限才放弃，避免重启后无限重试。
func bumpWriteAttempt(db *sql.DB, docID int64) {
	db.Exec("UPDATE pending_writes SET attempts=attempts+1 WHERE document_id=?", docID)
	db.Exec("DELETE FROM pending_writes WHERE document_id=? AND attempts>=?", docID, maxWriteAttempts)
}

// loadPendingWrites 启动时把未完成作业重新排入内存队列。
func loadPendingWrites(db *sql.DB) []writeJob {
	rows, err := db.Query("SELECT document_id, force, annotations, confirmed_target FROM pending_writes ORDER BY created_at, document_id")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var jobs []writeJob
	for rows.Next() {
		var id int64
		var force int
		var data, target sql.NullString
		if rows.Scan(&id, &force, &data, &target) != nil {
			continue
		}
		job := writeJob{docID: id, force: force == 1}
		if data.Valid && json.Unmarshal([]byte(data.String), &job.anns) != nil {
			log.Printf("确认版本损坏，暂停写回 doc=%d", id)
			continue
		}
		if !target.Valid || !data.Valid || json.Unmarshal([]byte(target.String), &job.target) != nil || job.target == nil || job.target.Target == "" || job.target.Draft == "" {
			log.Printf("写回目标缺失或损坏，暂停任务 doc=%d", id)
			continue
		}
		jobs = append(jobs, job)
	}
	return jobs
}

// pendingWriteCount 供首页判断“写回是否真的完成”，避免入队就弹完成框。
func pendingWriteCount(db *sql.DB) int {
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM pending_writes").Scan(&n); err != nil {
		return 0
	}
	return n
}

// startWriteWorker 启动单工写入队列：语雀和 SQLite 都不适合并发写。
func startWriteWorker(db *sql.DB, c Config) {
	writeOnce.Do(func() {
		db.Exec(pendingWritesSchema)
		writeCh = make(chan writeJob, 32)
		writeWorker = &sync.WaitGroup{}
		writeWorker.Add(1)
		go func() {
			defer writeWorker.Done()
			for job := range writeCh {
				processWriteJob(db, c, job)
			}
		}()
		for _, job := range loadPendingWrites(db) {
			if enqueueWrite(job) {
				log.Printf("恢复未完成的写回作业 doc=%d", job.docID)
			}
		}
	})
}

// Serialize classification and writes for one article. Other articles can proceed.
var yuqueDocumentActions sync.Map

func lockYuqueDocument(id int64, wait bool) func() {
	done := make(chan struct{})
	for {
		active, busy := yuqueDocumentActions.LoadOrStore(id, done)
		if !busy {
			return func() {
				yuqueDocumentActions.Delete(id)
				close(done)
			}
		}
		if !wait {
			return nil
		}
		<-active.(chan struct{})
	}
}

func writePending(db queryRower, id int64) (bool, error) {
	var pending bool
	err := db.QueryRow("SELECT EXISTS (SELECT 1 FROM pending_writes WHERE document_id=?)", id).Scan(&pending)
	return pending, err
}

func processWriteJob(db *sql.DB, c Config, job writeJob) {
	unlock := lockYuqueDocument(job.docID, true)
	defer unlock()
	warnings, err := writeConfirmed(db, c, job)
	if err != nil {
		log.Printf("后台写回失败 doc=%d: %v", job.docID, err)
		if job.target != nil {
			if _, readErr := getDocumentForOwner(db, job.docID, job.target.Owner); readErr != nil {
				if errors.Is(readErr, sql.ErrNoRows) {
					clearPersistedWrite(db, job.docID)
				}
				return
			}
		}
		markFailed(db, job.docID, err)
		// 冲突需要人工决定，不再占用队列、也不自动重试
		var conflict *YuqueConflict
		if errors.As(err, &conflict) {
			clearPersistedWrite(db, job.docID)
			return
		}
		bumpWriteAttempt(db, job.docID)
		return
	}
	log.Printf("后台写回完成 doc=%d warnings=%v", job.docID, warnings)
}

// resetWriteWorker 仅供测试：让每个用例拥有自己的队列和 DB。
func resetWriteWorker() {
	writeOnce = sync.Once{}
	writeCh = nil
}

func enqueueWrite(job writeJob) bool {
	select {
	case writeCh <- job:
		return true
	default:
		return false
	}
}
