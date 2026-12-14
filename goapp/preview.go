package main

import (
	"fmt"
	"html/template"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"golang.org/x/net/html"
)

var (
	mdConv = goldmark.New(goldmark.WithExtensions(extension.Table))
	policy = buildPolicy()
	reImg  = regexp.MustCompile(`(?i)(<img[^>]*\bsrc=")([^"]+)(")`)
)

func buildPolicy() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements("p", "br", "hr", "h1", "h2", "h3", "h4", "h5", "h6",
		"ul", "ol", "li", "blockquote", "pre", "code",
		"strong", "em", "del", "table", "thead", "tbody", "tr", "th", "td")
	p.AllowElements("a", "img")
	p.AllowAttrs("href", "title").OnElements("a")
	p.AllowAttrs("src", "alt", "title").OnElements("img")
	return p
}

// markdownToHTML 把正文转成安全 HTML，并把外链图片换成 /img 代理。
func markdownToHTML(md, referer string) template.HTML {
	md, formulas := protectPreviewMath(md)
	var buf strings.Builder
	if err := mdConv.Convert([]byte(md), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(md))
	}
	html := buf.String()
	html = reImg.ReplaceAllStringFunc(html, func(m string) string {
		parts := reImg.FindStringSubmatch(m)
		src := parts[2]
		if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
			return m
		}
		q := url.Values{"u": {src}}
		if referer != "" {
			q.Set("r", referer)
		}
		return parts[1] + "/img?" + q.Encode() + parts[3]
	})
	return template.HTML(restorePreviewMath(policy.Sanitize(html), formulas))
}

// Pass formulas through Goldmark as text, then restore them after sanitizing the article.
func protectPreviewMath(md string) (string, *strings.Replacer) {
	if !strings.Contains(md, "$") {
		return md, nil
	}
	prefix := formulaPrefix(md)
	var replacements, lines []string
	add := func(tex string, display bool) string {
		marker := fmt.Sprintf("%s%dEND", prefix, len(replacements)/2)
		value := formulaReviewMessage
		if validFormulaTeX(tex, display) {
			class := ""
			if display {
				class = " class=\"math-display\""
			}
			value = "<span" + class + " data-formula=\"" + template.HTMLEscapeString(tex) + "\"></span>"
		}
		replacements = append(replacements, marker, value)
		return marker
	}
	for _, block := range splitBlocks(strings.Split(md, "\n")) {
		switch block.kind {
		case "math":
			tex := strings.TrimSpace(strings.Join(block.lines[1:len(block.lines)-1], "\n"))
			lines = append(lines, "", add(tex, true), "")
		case "code", "html":
			lines = append(lines, block.lines...)
		default:
			for _, line := range block.lines {
				spans := inlineMathSpans(line)
				if len(spans) == 0 || countIndent(line) >= 4 {
					lines = append(lines, line)
					continue
				}
				protected := reProtected.FindAllStringIndex(line, -1)
				var text strings.Builder
				start := 0
				for _, span := range spans {
					inMarkup := false
					for _, bounds := range protected {
						if strings.ContainsRune("[!<", rune(line[bounds[0]])) && span.start < bounds[1] && bounds[0] < span.end {
							inMarkup = true
							break
						}
					}
					if !inMarkup {
						text.WriteString(line[start:span.start])
						text.WriteString(add(span.tex, false))
						start = span.end
					}
				}
				text.WriteString(line[start:])
				lines = append(lines, text.String())
			}
		}
	}
	if len(replacements) == 0 {
		return md, nil
	}
	return strings.Join(lines, "\n"), strings.NewReplacer(replacements...)
}

func restorePreviewMath(safeHTML string, formulas *strings.Replacer) string {
	if formulas == nil {
		return safeHTML
	}
	tokens := html.NewTokenizer(strings.NewReader(safeHTML))
	var result strings.Builder
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			if tokens.Err() != io.EOF {
				return formulaReviewMessage
			}
			return result.String()
		case html.TextToken:
			result.WriteString(formulas.Replace(string(tokens.Raw())))
		default:
			result.Write(tokens.Raw())
		}
	}
}
