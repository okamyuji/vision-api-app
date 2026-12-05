//go:build !no_ai

package ai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vision-api-app/internal/config"
)

func repoAgainst(t *testing.T, stopReason, text string) (*ClaudeRepository, *map[string]any) {
	t.Helper()
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stop_reason": stopReason,
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"usage":       map[string]any{"input_tokens": 3, "output_tokens": 5},
		})
	}))
	t.Cleanup(srv.Close)
	r := NewClaudeRepository(&config.AnthropicConfig{APIKey: "not-a-real-key", Model: "m", MaxTokens: 64})
	r.apiEndpoint = srv.URL
	return r, &sent
}

func TestClaudeRepository_ReturnsTextAndUsage(t *testing.T) {
	r, sent := repoAgainst(t, "end_turn", `{"category":"食費"}`)
	got, err := r.CategorizeReceipt("スーパー 1000円")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if got.CorrectedText != `{"category":"食費"}` || got.OriginalText != "スーパー 1000円" || got.TotalTokens() != 8 {
		t.Fatalf("result=%+v", got)
	}
	if (*sent)["system"] != systemPromptCategorize || (*sent)["model"] != "m" {
		t.Fatalf("request=%v", *sent)
	}
}

func TestClaudeRepository_CorrectReturnsTheReplyAndKeepsTheInputWithoutOne(t *testing.T) {
	r, _ := repoAgainst(t, "end_turn", "fixed")
	if got, err := r.Correct("raw"); err != nil || got.CorrectedText != "fixed" || got.OriginalText != "raw" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[]}`))
	}))
	defer empty.Close()
	r.apiEndpoint = empty.URL
	if got, err := r.Correct("raw"); err != nil || got.CorrectedText != "raw" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if got, err := r.CategorizeReceipt("raw"); err != nil || got.CorrectedText != "" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestClaudeRepository_ImageRequestCarriesTheImage(t *testing.T) {
	r, sent := repoAgainst(t, "end_turn", "text")
	if _, err := r.RecognizeReceipt([]byte{0xFF, 0xD8, 0x01}); err != nil {
		t.Fatalf("err=%v", err)
	}
	body, _ := json.Marshal(*sent)
	if !strings.Contains(string(body), `"media_type":"image/jpeg"`) || (*sent)["system"] != systemPromptReceipt {
		t.Fatalf("request=%s", body)
	}
}

func TestClaudeRepository_FailsWhenTheReplyIsCutOrDeclined(t *testing.T) {
	for _, reason := range []string{"max_tokens", "refusal"} {
		t.Run(reason, func(t *testing.T) {
			r, _ := repoAgainst(t, reason, `{"store_name":"`)
			calls := map[string]func() error{
				"Correct":           func() error { _, err := r.Correct("x"); return err },
				"RecognizeImage":    func() error { _, err := r.RecognizeImage([]byte{1, 2, 3}); return err },
				"RecognizeReceipt":  func() error { _, err := r.RecognizeReceipt([]byte{1, 2, 3}); return err },
				"CategorizeReceipt": func() error { _, err := r.CategorizeReceipt("x"); return err },
			}
			for name, call := range calls {
				if err := call(); err == nil || !strings.Contains(err.Error(), reason) {
					t.Errorf("%s err=%v, want one naming %s", name, err, reason)
				}
			}
		})
	}
}

func TestClaudeRepository_ReportsTransportAndDecodeErrors(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer bad.Close()
	r := NewClaudeRepository(&config.AnthropicConfig{Model: "m", MaxTokens: 64})
	r.apiEndpoint = bad.URL
	if _, err := r.RecognizeImage([]byte{1}); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("decode err=%v", err)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	r.apiEndpoint = gone.URL
	if _, err := r.CategorizeReceipt("x"); err == nil || !strings.Contains(err.Error(), "request failed") {
		t.Fatalf("transport err=%v", err)
	}
	r.apiEndpoint = "://bad"
	if _, err := r.Correct("x"); err == nil || !strings.Contains(err.Error(), "create request") {
		t.Fatalf("request err=%v", err)
	}
}

func TestClaudeRepository_ProviderName(t *testing.T) {
	if got := NewClaudeRepository(&config.AnthropicConfig{}).ProviderName(); got != "Anthropic Claude" {
		t.Fatalf("got %q", got)
	}
}

func TestClaudeRepository_ReportsAPIErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "overloaded", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	r := NewClaudeRepository(&config.AnthropicConfig{Model: "m", MaxTokens: 64})
	r.apiEndpoint = srv.URL
	if _, err := r.Correct("x"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err=%v", err)
	}
}

// handler はこのエラー文を HTTP 応答へそのまま載せるので、上流の本文を含めてはならない
func TestClaudeRepository_APIErrorLeavesTheUpstreamBodyOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"type":"error","error":{"type":"authentication_error"},"request_id":"req_probe"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	r := NewClaudeRepository(&config.AnthropicConfig{Model: "m", MaxTokens: 64})
	r.apiEndpoint = srv.URL
	_, err := r.Correct("x")
	if err == nil || err.Error() != "API returned status 401" {
		t.Fatalf("err=%v", err)
	}
}
