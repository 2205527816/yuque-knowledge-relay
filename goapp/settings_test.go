package main

import (
	"strings"
	"testing"
)

func TestRuntimeViewFromFormPreservesOnlyConfiguredKeyState(t *testing.T) {
	current := runtimeView{
		Provider:         "old-provider",
		BaseURL:          "https://old.example/v1",
		ClassifyModel:    "old-classify",
		ExplainModel:     "old-explain",
		APIKeyConfigured: true,
		TermsSystem:      "old terms",
	}
	form := func(key string) string {
		return map[string]string{
			"provider":       "new-provider",
			"base_url":       " https://new.example/v1/ ",
			"classify_model": "new-classify",
			"explain_model":  "new-explain",
			"api_key":        "",
			"terms_system":   "new terms",
		}[key]
	}
	view := runtimeViewFromForm(form, current)
	if view.Provider != "new-provider" || view.BaseURL != "https://new.example/v1/" || view.ClassifyModel != "new-classify" || view.ExplainModel != "new-explain" {
		t.Fatalf("view = %#v, form values were not preserved", view)
	}
	if !view.APIKeyConfigured {
		t.Fatal("configured key state was lost when the form key was blank")
	}
	if strings.Contains(view.TermsSystem, "old") {
		t.Fatal("posted prompt was not preserved")
	}
}
