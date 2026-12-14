package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDraftAtomicAndIsolated(t *testing.T) {
	db := testDB(t)
	doc := seedDoc(t, db, "审核草稿")
	other := seedDoc(t, db, "其他文章")
	seedReviewTerm(t, db, doc, "草稿")
	seedReviewTerm(t, db, other, "文章")
	update := draftChange{ID: 1, Explanation: "人工修改", Selected: false}
	if applyDraft(db, doc, 0, []draftChange{update, {ID: 2}}) == nil || applyDraft(db, doc, 99, []draftChange{update}) == nil {
		t.Fatal("ownership or document isolation")
	}
	terms, _ := listTerms(db, doc)
	if !terms[0].Selected || terms[0].Revision != 0 {
		t.Fatal("partial write")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := applyDraft(db, doc, 0, []draftChange{update}); err != nil {
			t.Fatal(err)
		}
	}
	update.Explanation = "过期覆盖"
	if applyDraft(db, doc, 0, []draftChange{update}) == nil {
		t.Fatal("stale request accepted")
	}
	terms, _ = listTerms(db, doc)
	if terms[0].Selected || terms[0].Revision != 1 || terms[0].Explanation != "人工修改" {
		t.Fatal(terms)
	}
}
func TestProtectHistoricalEdits(t *testing.T) {
	db := testDB(t)
	doc := seedDoc(t, db, "第一词及第二词")
	seedReviewTerm(t, db, doc, "第一词")
	seedReviewTerm(t, db, doc, "第二词")
	rows, err := listTerms(db, doc)
	if err != nil {
		t.Fatal(err)
	}
	if err = applyDraft(db, doc, 0, []draftChange{{ID: rows[0].ID, Explanation: "手改", Selected: true}, {ID: rows[1].ID, Explanation: rows[1].Explanation, Selected: false}}); err != nil {
		t.Fatal(err)
	}
	var valid int
	err = db.QueryRow("SELECT count(*) FROM terms WHERE updated_at IS NOT NULL AND (term='第一词' AND explanation_edited=1 AND selection_edited IS NULL OR term='第二词' AND selection_edited=1 AND explanation_edited IS NULL)").Scan(&valid)
	if err != nil || valid != 2 {
		t.Fatal(valid, err)
	}
}

func TestDraftActionsPersistOnFailure(t *testing.T) {
	db := testDB(t)
	id := seedDoc(t, db, "原文")
	seedReviewTerm(t, db, id, "原文")
	form := url.Values{"term": {"不存在"}, "draft_changes": {`[{"ID":1,"Revision":0,"Selected":false,"Explanation":"保留编辑"}]`}}
	request := reviewTestRequest(t, "/docs/1/terms/add", id, 0, form, true)
	result := httptest.NewRecorder()
	reviewAction(db, addTermHandler(db, testConfig()))(result, request)
	rows, _ := listTerms(db, id)
	if result.Code != 409 || result.Header().Get("X-Draft-Saved") != "1" || len(rows) != 1 || rows[0].Selected || rows[0].Explanation != "保留编辑" {
		t.Fatal(result.Code, rows)
	}
}
func TestDraftWriteConfirmedAfterRestart(t *testing.T) {
	for _, count := range []int{0, 10} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("count%d-force%v", count, force), func(t *testing.T) {
				db := testDB(t)
				id := seedDoc(t, db, "审核")
				var changes []draftChange
				versions := map[int]int{}
				for index := 1; index <= 14; index++ {
					seedReviewTerm(t, db, id, fmt.Sprint("词", index))
					versions[index] = 1
					changes = append(changes, draftChange{ID: int64(index), Explanation: fmt.Sprint("手改", index), Selected: index <= count})
				}
				raw, _ := json.Marshal(changes)
				confirmed, _ := json.Marshal(versions)
				form := url.Values{"draft_changes": {string(raw)}, "confirmed_terms": {string(confirmed)}, "confirmed_library": {"1"}}
				form.Set("write_intent", "confirm")
				if force {
					form.Set("force", "1")
				}
				resetWriteWorker()
				writeCh = make(chan writeJob, 2)
				defer resetWriteWorker()
				for attempt := 0; attempt < 2; attempt++ {
					result := httptest.NewRecorder()
					reviewAction(db, writeHandler(db, testConfig()))(result, reviewTestRequest(t, "/docs/1/write", id, 0, form, true))
					if attempt == 0 && result.Code != 202 || attempt == 1 && (result.Code != 409 || !strings.Contains(result.Body.String(), "已有待写回")) {
						t.Fatal(result.Code, result.Body.String())
					}
				}
				if len(writeCh) != 1 {
					t.Fatal("duplicate")
				}
				db.Exec("UPDATE terms SET selected=1,explanation='提交后'")
				jobs := loadPendingWrites(db)
				if len(jobs) != 1 || len(jobs[0].anns) != count || jobs[0].force != force || count > 0 && jobs[0].anns[0].Explanation != "手改1" {
					t.Fatal(jobs)
				}
			})
		}
	}
}
