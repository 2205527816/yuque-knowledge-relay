package main

import (
	"fmt"
	"strings"
	"testing"
)

func testLibraryNames() []string {
	var names []string
	for _, group := range classificationGroups {
		names = append(names, group.Members...)
	}
	return names
}

func testClassificationJSON(middle, library, fallback string, middleConfidence, libraryConfidence float64) string {
	items := make([]string, 0, len(testLibraryNames()))
	for _, name := range testLibraryNames() {
		score := 0.20
		if name == library {
			score = 0.86
		}
		items = append(items, fmt.Sprintf(`{"library":%q,"score":%.2f,"reason":"测试"}`, name, score))
	}
	return fmt.Sprintf(
		`{"middle_class":%q,"library":%q,"middle_reason":"中类理由","library_reason":"小类理由","confidence":{"middle":%.2f,"library":%.2f},"fallback":%q,"scores":[%s]}`,
		middle, library, middleConfidence, libraryConfidence, fallback, strings.Join(items, ","),
	)
}

func TestHierarchicalClassification(t *testing.T) {
	names := testLibraryNames()
	result, err := parseClassification(testClassificationJSON("数理", "编程", "leaf", 0.90, 0.86), names)
	if err != nil {
		t.Fatalf("parse hierarchical result: %v", err)
	}
	if got := resolveClassification(result, 0.5); got != "编程" {
		t.Fatalf("leaf selection = %q, want 编程", got)
	}

	result, err = parseClassification(testClassificationJSON("文史", "文史", "leader", 0.88, 0.42), names)
	if err != nil {
		t.Fatalf("parse leader fallback: %v", err)
	}
	if got := resolveClassification(result, 0.5); got != "文史" {
		t.Fatalf("leader fallback = %q, want 文史", got)
	}

	result, err = parseClassification(testClassificationJSON("娱乐", "", "pending", 0.32, 0.20), names)
	if err != nil {
		t.Fatalf("parse pending result: %v", err)
	}
	if got := resolveClassification(result, 0.5); got != "" {
		t.Fatalf("pending selection = %q, want empty", got)
	}

	if _, err := parseClassification(testClassificationJSON("文史", "编程", "leaf", 0.90, 0.86), names); err == nil {
		t.Fatal("cross-group leaf should fail validation")
	}

	result, err = parseClassification(testClassificationJSON(string([]rune{0x6587, 0x53f2}), string([]rune{0x6587, 0x53f2}), "leaf", 0.90, 0.86), names)
	if err != nil {
		t.Fatalf("normalize leaf result on middle leader: %v", err)
	}
	if result.Fallback != "leader" {
		t.Fatalf("normalized fallback = %q, want leader", result.Fallback)
	}
	if got := resolveClassification(result, 0.5); got != string([]rune{0x6587, 0x53f2}) {
		t.Fatalf("normalized leader selection = %q", got)
	}
}

func TestLeafSelectionDoesNotNeedLibraryConfidence(t *testing.T) {
	names := testLibraryNames()
	result, err := parseClassification(testClassificationJSON("数理", "编程", "leaf", 0.90, 0.20), names)
	if err != nil {
		t.Fatalf("parse low-confidence leaf result: %v", err)
	}
	if got := resolveClassification(result, 0.5); got != "编程" {
		t.Fatalf("low-confidence leaf selection = %q, want 编程", got)
	}
}

func TestClassificationPromptPrefersAnyRelatedLeaf(t *testing.T) {
	messages := classifyMessages("", "", nil, 100)
	content := messages[1]["content"]
	for _, expected := range []string{
		string([]rune{0x6cbe, 0x8fb9}),
		string([]rune{0x5b9e, 0x9645, 0x5173, 0x8054}),
	} {
		if !strings.Contains(content, expected) {
			t.Fatalf("classification prompt does not contain leaf-first rule %q", expected)
		}
	}
}

func TestClassificationPromptUsesMiddleClasses(t *testing.T) {
	messages := classifyMessages("测试标题", strings.Repeat("正文", 2000), []Profile{
		{Name: "文史", Description: "文史档案"},
		{Name: "策论", Description: "策论档案"},
	}, 3000)
	content := messages[1]["content"]
	for _, expected := range []string{"## 中类：文史", "领头库：文史", "同中类小类：文史、策论、四方", "[正文中段]", "[正文结尾]", "fallback"} {
		if !strings.Contains(content, expected) {
			t.Fatalf("classification prompt does not contain %q", expected)
		}
	}
}
