package main

import (
	"database/sql"
	"net/http"
	"sort"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

type manualMatch struct {
	Before             int64
	Level              int
	Parent             int64
	Source             string
	Position           int
	MarkStart, MarkEnd int
	Para               int
	Context            string `json:"-"`
	Existing           bool
}

type visibleHit struct {
	hit
	markStart, markEnd int
}

func inlineBounds(code *ast.CodeSpan, body string) (int, int) {
	start := code.FirstChild().(*ast.Text).Segment.Start
	end := code.LastChild().(*ast.Text).Segment.Stop
	if start > 0 && body[start-1] != '`' {
		start--
	}
	if end < len(body) && body[end] != '`' {
		end++
	}
	for start > 0 && body[start-1] == '`' {
		start--
	}
	for end < len(body) && body[end] == '`' {
		end++
	}
	return start, end
}

func visibleHits(body string, words []string) []visibleHit {
	source := []byte(body)
	tree := mdConv.Parser().Parse(text.NewReader(source))
	var hits []visibleHit
	_ = ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch part := node.(type) {
		case *ast.Heading, *ast.Image, *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			segment := part.Segment
			value := string(segment.Value(source))
			found := chunkHits(value, words)
			for _, item := range found {
				item.start += segment.Start
				item.end += segment.Start
				if item.end <= segment.Stop {
					match := visibleHit{item, item.start, item.end}
					if code, ok := part.Parent().(*ast.CodeSpan); ok {
						match.markStart, match.markEnd = inlineBounds(code, body)
					}
					hits = append(hits, match)
				}
			}
		}
		return ast.WalkContinue, nil
	})
	return hits
}

func bodyMatches(body string, words []string) map[string]manualMatch {
	matches := map[string]manualMatch{}
	hits := visibleHits(body, words)
	offset, para := 0, 0
	for _, block := range splitBlocks(strings.Split(body, "\n")) {
		content := strings.Join(block.lines, "\n")
		end := offset + len(content) + 1
		for len(hits) > 0 && hits[0].start < end {
			item := hits[0]
			hits = hits[1:]
			if _, found := matches[item.term]; found || item.markStart < offset || item.markEnd >= end {
				continue
			}
			if block.kind != "para" && block.kind != "list" && block.kind != "quote" && block.kind != "table" && block.kind != "html" {
				continue
			}
			lineStart := strings.LastIndex(body[:item.start], "\n") + 1
			line, _, _ := strings.Cut(body[lineStart:], "\n")
			if strings.TrimSpace(line) == "" || mathFence(line) {
				continue
			}
			math := false
			for _, span := range inlineMathSpans(line) {
				if item.start-lineStart >= span.start && item.start-lineStart < span.end {
					math = true
					break
				}
			}
			if math {
				continue
			}
			matches[item.term] = manualMatch{Level: 1, Para: para, Position: item.start, MarkStart: item.markStart, MarkEnd: item.markEnd, Context: line}
		}
		offset = end
		if block.kind == "para" || block.kind == "list" {
			para++
		}
	}
	return matches
}

func definitionText(name, value string) string {
	value = strings.TrimSpace(value)
	for _, prefix := range []string{name, "**" + name + "**", "「" + name + "」", "“" + name + "”"} {
		if rest, ok := strings.CutPrefix(value, prefix); ok {
			rest = strings.TrimSpace(rest)
			for _, sep := range []string{"是", "指", "：", ":", "为"} {
				if strings.HasPrefix(rest, sep) {
					return rest
				}
			}
		}
	}
	return value
}

func matchManual(body, word string, rows []Term) manualMatch {
	if match, ok := bodyMatches(body, []string{word})[word]; ok {
		for _, row := range rows {
			if row.Term == word {
				match.Existing = true
				match.Parent = row.ID
				break
			}
		}
		return match
	}
	for level := 2; level <= 4; level++ {
		for _, row := range rows {
			check := func(source, name, value string, edited bool, position int) manualMatch {
				if edited != (level == 4) || name == word || row.Term == word {
					return manualMatch{}
				}
				visible := definitionText(name, value)
				hits := visibleHits(visible, []string{word})
				if len(hits) == 0 {
					return manualMatch{}
				}
				result := manualMatch{Level: level, Parent: row.ID, Source: source, Position: position, Context: visible}
				for index, child := range row.Extensions {
					if child.Word == word {
						result.Existing = true
						result.Position = index
						break
					}
				}
				return result
			}
			if level != 3 {
				if match := check("", row.Term, row.Explanation, row.Edited, 0); match.Level != 0 {
					return match
				}
			}
			if level != 2 {
				for index, child := range row.Extensions {
					if match := check(child.Word, child.Word, child.Explanation, child.Edited, index+1); match.Level != 0 {
						return match
					}
				}
			}
		}
	}
	return manualMatch{}
}

func orderManualRows(body string, rows []Term) {
	if len(rows) < 2 {
		return
	}
	words := make([]string, 0, len(rows))
	for _, row := range rows {
		words = append(words, row.Term)
	}
	positions := bodyMatches(body, words)
	sort.SliceStable(rows, func(left, right int) bool {
		first, ok := positions[rows[left].Term]
		second, found := positions[rows[right].Term]
		if ok != found {
			return ok
		}
		return first.Position < second.Position
	})
}

func addSupplement(db *sql.DB, request *http.Request, doc Document, parent Term, match manualMatch, word string) error {
	answer, origin, err := explainSupplement(doc, parent, word, match.Context)
	if err != nil {
		return err
	}
	transaction, err := db.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback()
	current, err := getDocumentForOwner(transaction, doc.ID, doc.OwnerID)
	if err != nil || current.LibraryID != doc.LibraryID || current.FormulaState != "" || current.RawMD != doc.RawMD {
		return errDraftConflict
	}
	rows, err := listTerms(transaction, doc.ID)
	if err != nil {
		return err
	}
	if err = checkReviewVersion(transaction, request, doc.ID, rows); err != nil {
		return err
	}
	orderManualRows(doc.RawMD, rows)
	if matchManual(doc.RawMD, word, rows) != match {
		return errDraftConflict
	}
	result, err := transaction.Exec("UPDATE terms SET revision=revision+1,updated_at=datetime('now') WHERE id=? AND document_id=? AND revision=?", parent.ID, doc.ID, parent.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return errDraftConflict
	}
	additions := append(parent.Extensions, termExtension{})
	copy(additions[match.Position+1:], additions[match.Position:])
	additions[match.Position] = termExtension{Word: word, Source: match.Source, Explanation: answer, Selected: true, Origin: origin}
	if err = saveExtensions(transaction, draftChange{ID: parent.ID, Extensions: additions}, false); err != nil {
		return err
	}
	return transaction.Commit()
}
