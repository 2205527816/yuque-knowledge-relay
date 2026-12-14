package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

type mathSpan struct {
	start, end int
	tex        string
}

func escapedAt(s string, index int) bool {
	slashes := 0
	for index > 0 && s[index-1] == '\\' {
		index--
		slashes++
	}
	return slashes%2 != 0
}

func inlineMathSpans(line string) []mathSpan {
	if !strings.Contains(line, "$") {
		return nil
	}
	var spans []mathSpan
	start := -1
	for i := 0; i < len(line); i++ {
		if line[i] == 96 && !escapedAt(line, i) {
			end := i + 1
			for end < len(line) && line[end] == 96 {
				end++
			}
			delimiter := line[i:end]
			if closeAt := strings.Index(line[end:], delimiter); closeAt >= 0 {
				i = end + closeAt + len(delimiter) - 1
				start = -1
				continue
			}
			i = end - 1
			continue
		}
		if line[i] != '$' || escapedAt(line, i) {
			continue
		}
		if start < 0 && i+1 < len(line) && line[i+1] == '$' {
			i++
			continue
		}
		next, _ := utf8.DecodeRuneInString(line[i+1:])
		prev, _ := utf8.DecodeLastRuneInString(line[:i])
		if start >= 0 && i > start+1 && !unicode.IsSpace(prev) && !unicode.IsDigit(next) {
			spans = append(spans, mathSpan{start: start, end: i + 1, tex: line[start+1 : i]})
			start = -1
		} else if i+1 < len(line) && !unicode.IsSpace(next) {
			start = i
		} else {
			start = -1
		}
	}
	return spans
}

func mathMarkdown(tex string, display bool) string {
	if display {
		return "\n\n$$\n" + tex + "\n$$\n\n"
	}
	return "$" + tex + "$"
}

func formulaPrefix(input string) string {
	prefix := "KBRELAYFORMULA"
	for strings.Contains(input, prefix) {
		prefix += "X"
	}
	return prefix
}

func mathAttribute(node *html.Node, name string) string {
	for _, attr := range node.Attr {
		if attr.Key == name {
			return attr.Val
		}
	}
	return ""
}

func mathChildren(node *html.Node) []*html.Node {
	var children []*html.Node
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode || child.Type == html.TextNode && strings.TrimSpace(child.Data) != "" {
			children = append(children, child)
		}
	}
	return children
}

func katexRoot(node *html.Node) (*html.Node, bool) {
	root := node
	display := mathAttribute(node, "display") == "block"
	for parent := node.Parent; parent != nil && (parent.Data == "span" || parent.Data == "div"); parent = parent.Parent {
		for _, class := range strings.Fields(mathAttribute(parent, "class")) {
			if class == "katex" || class == "katex-display" {
				root = parent
				display = display || class == "katex-display"
			}
		}
	}
	if root != node {
		return root, display
	}
	// SimpRead may strip KaTeX classes while keeping the paired visual layer.
	if layer := node.Parent; layer != nil && layer.Data == "span" && len(mathChildren(layer)) == 1 && layer.Parent != nil && layer.Parent.Data == "span" {
		siblings := mathChildren(layer.Parent)
		if len(siblings) == 2 && siblings[0] == layer && mathAttribute(siblings[1], "aria-hidden") == "true" {
			root = layer.Parent
		}
	}
	return root, display
}

func texAnnotation(node *html.Node) string {
	if node.Type == html.ElementNode && node.Data == "annotation" && strings.EqualFold(mathAttribute(node, "encoding"), "application/x-tex") {
		var value strings.Builder
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.TextNode {
				value.WriteString(child.Data)
			}
		}
		return strings.TrimSpace(value.String())
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if value := texAnnotation(child); value != "" {
			return value
		}
	}
	return ""
}

// Keep formulas out of both the HTML converter and its line reflow.
func protectHTMLMath(body string) (string, *strings.Replacer, bool) {
	if !strings.Contains(strings.ToLower(body), "<math") {
		return body, nil, false
	}
	root, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return body, nil, true
	}
	var nodes []*html.Node
	var collect func(*html.Node)
	collect = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "math" {
			nodes = append(nodes, node)
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}
	collect(root)
	if len(nodes) == 0 {
		return body, nil, false
	}
	prefix := formulaPrefix(body)
	var replacements []string
	var unresolved bool
	seen := map[*html.Node]bool{}
	for i, node := range nodes {
		wrapper, display := katexRoot(node)
		if seen[wrapper] {
			unresolved = true
			continue
		}
		seen[wrapper] = true
		tex := texAnnotation(node)
		if !display {
			tex = strings.ReplaceAll(tex, "\n", " ")
		}
		if !validFormulaTeX(tex, display) {
			unresolved = true
			continue
		}
		marker := fmt.Sprintf("%s%dEND", prefix, i)
		wrapper.Parent.InsertBefore(&html.Node{Type: html.TextNode, Data: marker}, wrapper)
		wrapper.Parent.RemoveChild(wrapper)
		replacements = append(replacements, marker, mathMarkdown(tex, display))
	}
	if len(replacements) == 0 {
		return body, nil, unresolved
	}
	var converted strings.Builder
	if err := html.Render(&converted, root); err != nil {
		return body, nil, true
	}
	return converted.String(), strings.NewReplacer(replacements...), unresolved
}

func validFormulaTeX(tex string, display bool) bool {
	if tex == "" || len(tex) > 16384 || !utf8.ValidString(tex) || !display && strings.Contains(tex, "\n") {
		return false
	}
	depth := 0
	for index, ch := range tex {
		if unicode.IsControl(ch) && ch != '\n' && ch != '\t' {
			return false
		}
		if escapedAt(tex, index) {
			continue
		}
		switch ch {
		case '{':
			depth++
		case '}':
			depth--
			if depth < 0 {
				return false
			}
		case '$':
			return false
		}
	}
	return depth == 0
}
