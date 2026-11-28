package main

import "strings"

const defaultTermsSystem = "你是中文文章编辑。找出普通读者阅读时可能需要注释的词，包括专业术语、英文缩写、特定人物或机构、学术或商业概念、历史事件、技术或产品名。排除日常词汇和纯数字。term 必须与原文用字完全一致。只输出 JSON。"

const defaultTermsUser = `文章标题：{{title}}

文章正文：
{{body}}

请给出最多 {{count}} 个候选词。正文长度口径：{{body_chars}} 个字符。
输出格式：
{"terms":[{"term":"原词","type":"术语","importance":0.00,"context_sentence":"所在原句"}]}
importance 为 0 到 1；term 不要改写、不要加引号；按重要度从高到低排列。`

const defaultExplainSystem = "你是术语释义编辑。只输出一条释义，不要输出其他内容。"

const defaultExplainUser = `术语：{{term}}
原文上下文：{{context}}
百度百科摘要：{{wiki_text}}
Bing 搜索结果：
{{google_text}}

请写一条 40 到 120 字的中文释义。结合上下文选择义项，只有在上下文仍无法消除歧义时，才使用“（此处指……）”限定；能够直接说明对象、机制或具体含义时，不使用这类泛化措辞。客观具体，不要写“本文”“根据百度百科”等套话，不要换行、引号或角标。`

func configuredPrompt(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func renderPromptTemplate(text string, values map[string]string) string {
	for key, value := range values {
		text = strings.ReplaceAll(text, "{{"+key+"}}", value)
	}
	return text
}
