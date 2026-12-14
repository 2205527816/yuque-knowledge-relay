package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLLMTestConnectionRequest(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %s, want /chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-secret" {
			t.Errorf("authorization = %q, want bearer header", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["model"] != "model-a" {
			t.Errorf("model = %#v, want model-a", body["model"])
		}
		if body["max_tokens"] != float64(1) {
			t.Errorf("max_tokens = %#v, want 1", body["max_tokens"])
		}
		messages, ok := body["messages"].([]any)
		if !ok || len(messages) != 2 {
			t.Fatalf("messages = %#v, want two messages", body["messages"])
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer server.Close()

	client := newLLM(server.URL+"/", "test-secret", "model-a")
	if err := client.TestConnection(""); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestTestRuntimeModelsReportsBothModels(t *testing.T) {
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		models = append(models, body.Model)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer server.Close()

	if err := testRuntimeModels(server.URL, "secret", "classify-a", "explain-b"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "classify-a,explain-b" {
		t.Fatalf("models = %v, want both configured models", models)
	}
}

func TestTestRuntimeModelsValidatesBeforeRequest(t *testing.T) {
	if err := testRuntimeModels("", "", "classify", "explain"); err == nil || !strings.Contains(err.Error(), "Base URL") {
		t.Fatalf("error = %v, want Base URL validation", err)
	}
	if err := testRuntimeModels("http://127.0.0.1:1", "", "", "explain"); err == nil || !strings.Contains(err.Error(), "分类模型") {
		t.Fatalf("error = %v, want classify-model validation", err)
	}
}

func TestSafeModelTestErrorHidesAPIKey(t *testing.T) {
	message := safeModelTestError(fmt.Errorf("provider rejected secret-value"), "secret-value")
	if strings.Contains(message, "secret-value") || !strings.Contains(message, "[已隐藏]") {
		t.Fatalf("message = %q, secret was not hidden", message)
	}
}
