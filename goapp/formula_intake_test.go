package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSimpreadKeepsFormulaSource(t *testing.T) {
	doc := parseSimpread(`<!doctype html><html><body>
<p>变量 <span><span><math><semantics><mi>x</mi><annotation encoding="application/x-tex">x_1^2 &lt; x_2</annotation></semantics></math></span><span aria-hidden="true">重复视觉层</span></span> 是有界的。</p>
<div class="katex-display"><span class="katex"><math display="block"><semantics><mi>S</mi><annotation encoding="application/x-tex">\sum_{i=1}^n x_i</annotation></semantics></math><span aria-hidden="true">重复视觉层</span></span></div>
</body></html>`, "formula.html")
	if doc.FormulaState != "" || strings.Contains(doc.BodyMD, "重复视觉层") ||
		!strings.Contains(doc.BodyMD, "变量 $x_1^2 < x_2$ 是有界的。") ||
		!strings.Contains(doc.BodyMD, "$$\n\\sum_{i=1}^n x_i\n$$") {
		t.Fatalf("rendered article lost formula source: %+v", doc)
	}
	if missing := parseSimpread("<!doctype html><html><math><mi>x</mi></math></html>", "formula.html"); missing.FormulaState != formulaSourceMissing {
		t.Fatal("source-less MathML must be held for review")
	}

	rendered, missing := renderMarkdown(doc.BodyMD, []Annotation{{Term: "变量", Explanation: "说明"}, {Term: "x_1", Explanation: "只出现在公式中"}}, true)
	if !strings.Contains(rendered, "***变量*** $x_1^2 < x_2$") || len(missing) != 1 || missing[0] != "x_1" {
		t.Fatalf("annotations changed formula syntax: %s, missing %v", rendered, missing)
	}
	preview := string(markdownToHTML(rendered+"\n金额 $5 到 $10，输入 `$x$`。", ""))
	if strings.Count(preview, "data-formula=") != 2 || !strings.Contains(preview, "x_1^2 &lt; x_2") ||
		!strings.Contains(preview, "<code>$x$</code>") || !strings.Contains(preview, "$5 到 $10") {
		t.Fatalf("preview lost formula or prose boundaries: %s", preview)
	}
}

func TestFormulaRepairSharesClassificationAndGatesWrites(t *testing.T) {
	db := testDB(t)
	oldRoot, oldCfg := rootDir, cfg
	rootDir = t.TempDir()
	t.Cleanup(func() { rootDir, cfg = oldRoot, oldCfg })
	if err := os.Mkdir(profilesDir(), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range testLibraryNames() {
		if err := os.WriteFile(filepath.Join(profilesDir(), name+".md"), []byte("测试库"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := testConfig()
	c.Classify.BodyChars = 12
	classResult := testClassificationJSON("数理", "编程", "leaf", 0.90, 0.86)
	patched := strings.TrimSuffix(classResult, "}") + `,"formula_patches":[{"id":1,"latex":"P(y\\mid do(x))"}]}`
	type exchange struct {
		payload string
		formula bool
	}
	exchanges := make(chan exchange, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []map[string]string }
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Messages) != 2 {
			t.Error("missing classification request")
			http.Error(w, "bad input", http.StatusBadRequest)
			return
		}
		select {
		case response := <-exchanges:
			prompt := request.Messages[1]["content"]
			if strings.Contains(prompt, "formula_patches") != response.formula || response.formula && !strings.Contains(prompt, "\\\\mid do(x)") {
				t.Error("classification prompt has wrong formula evidence")
			}
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": response.payload}}}})
		default:
			t.Error("unexpected extra model request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	cfg.LLM.BaseURL, cfg.LLM.ClassifyModel = server.URL, "test"

	importArticle := func(filename, body string) int64 {
		t.Helper()
		path := filepath.Join(rootDir, filename)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		id, created, err := importFile(db, c, path)
		if err != nil || !created {
			t.Fatalf("import: created=%t err=%v", created, err)
		}
		return id
	}
	normal := importArticle("普通.md", "普通正文使用 $x_1$。")
	exchanges <- exchange{classResult, false}
	if _, err := classifyDocument(db, c, normal); err != nil {
		t.Fatal(err)
	}

	damaged := `原文保留。给定干预 P(y∣do(x))P(y\mid do(x))P(y∣do(x))，后文也保留。`
	id := importArticle("混排.md", damaged)
	stub := &pipeStub{remote: RemoteDoc{ID: 100, Format: "markdown"}}
	stub.remote.Body = &stub.createdBody
	withStub(t, stub)
	exchanges <- exchange{classResult, true}
	exchanges <- exchange{classResult, true}
	if err := processDocument(db, c, id); err == nil || !strings.Contains(err.Error(), formulaReviewMessage) {
		t.Fatalf("missing patch must fail intake, got %v", err)
	}
	for _, handler := range []http.HandlerFunc{docHandler(db), previewHandler(db, c)} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.SetPathValue("id", fmt.Sprint(id))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if strings.Contains(res.Body.String(), "原文保留") || !strings.Contains(res.Body.String(), formulaReviewMessage) {
			t.Fatalf("formula hold must hide article: status %d", res.Code)
		}
	}
	if _, err := writeBack(db, c, id, nil, false); err == nil {
		t.Fatal("unchecked article reached write-back")
	}
	if _, err := changeLibrary(db, c, id, 1, nil, nil); err == nil {
		t.Fatal("unchecked article reached reclassification")
	}
	if stub.created != 0 {
		t.Fatal("failed intake reached Yuque")
	}

	exchanges <- exchange{patched, true}
	if _, err := classifyDocument(db, c, id); err != nil {
		t.Fatal(err)
	}
	repaired, err := getDocument(db, id)
	want := `原文保留。给定干预 $P(y\mid do(x))$，后文也保留。`
	if err != nil || repaired.FormulaState != "" || repaired.RawMD != want || repaired.ContentHash != contentHash(damaged) || repaired.Units != countUnits(want) {
		t.Fatalf("repair did not commit atomically: %v, %+v", err, repaired)
	}
	if _, err := writeBack(db, c, id, nil, false); err != nil || stub.created != 1 || !sameMarkdown(stub.createdBody, want) {
		t.Fatalf("Yuque received the wrong body: err=%v body=%q", err, stub.createdBody)
	}
	if _, err := writeBack(db, c, id, []Annotation{{Term: "干预", Explanation: "外部介入"}}, false); err != nil ||
		!strings.Contains(stub.updated, `***干预*** $P(y\mid do(x))$`) {
		t.Fatalf("Yuque update damaged mathematics: err=%v body=%q", err, stub.updated)
	}
	if len(exchanges) != 0 {
		t.Fatal("missing expected model call")
	}
}

func TestFormulaRepairRejectsInventedOrRepeatedPatch(t *testing.T) {
	body := `计算 do(X=x)do(X=x)do(X=x)，得到 P(y∣x)P(y\mid x)P(y∣x)。`
	repairs := findFormulaRepairs(body)
	if len(repairs) != 2 {
		t.Fatalf("expected 2 damaged formulas, got %+v", repairs)
	}
	for _, response := range []string{
		`{"formula_patches":[{"id":1,"latex":"do(X=y)"},{"id":2,"latex":"P(y\\mid x)"}]}`,
		`{"formula_patches":[{"id":1,"latex":"do(X=x)"},{"id":1,"latex":"do(X=x)"}]}`,
	} {
		if _, err := applyFormulaRepairs(body, repairs, response); err == nil {
			t.Fatalf("accepted unverified patch: %s", response)
		}
	}
}
