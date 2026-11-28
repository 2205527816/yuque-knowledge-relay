package main

import "testing"

func TestNormalizedTermKey(t *testing.T) {
	if got, want := normalizedTermKey("  Agent  "), "agent"; got != want {
		t.Fatalf("normalizedTermKey=%q, want %q", got, want)
	}
	if got, want := normalizedTermKey("量 子 计 算"), "量子计算"; got != want {
		t.Fatalf("normalizedTermKey=%q, want %q", got, want)
	}
}

func TestSelectSupplementCandidatesKeepsExactCountAndSkipsExisting(t *testing.T) {
	body := "正文包含机器学习、Transformer、量子计算和云原生。"
	existing := []string{"机器学习"}
	candidates := []Candidate{
		{Term: "机器学习", Importance: 1},
		{Term: "Transformer", Importance: .9},
		{Term: "量子计算", Importance: .8},
		{Term: "普通词", Importance: .7},
	}
	got := selectSupplementCandidates(body, candidates, existing, 2)
	if len(got) != 2 || got[0].Term != "Transformer" || got[1].Term != "量子计算" {
		t.Fatalf("selected=%v, want Transformer and 量子计算", got)
	}
}

func TestSelectSupplementCandidatesRejectsOverlapWithExisting(t *testing.T) {
	body := "正文包含机器学习系统和深度学习。"
	existing := []string{"机器学习"}
	candidates := []Candidate{{Term: "机器学习系统", Importance: 1}, {Term: "深度学习", Importance: .9}}
	got := selectSupplementCandidates(body, candidates, existing, 1)
	if len(got) != 1 || got[0].Term != "深度学习" {
		t.Fatalf("selected=%v, want 深度学习", got)
	}
}
