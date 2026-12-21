package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/genai"
)

func TestNewClient(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(t.Context(), Config{APIKey: "test-key", BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// History as MAF-Go v0.4.0 replays it: the signature in a thought part of
	// its own, before the function call.
	history := []*genai.Content{
		{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "q"}}},
		{Role: genai.RoleModel, Parts: []*genai.Part{
			{Thought: true, ThoughtSignature: []byte("sig")},
			{FunctionCall: &genai.FunctionCall{Name: "search", Args: map[string]any{"query": "q"}}},
		}},
		{Role: genai.RoleUser, Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{Name: "search", Response: map[string]any{"passages": []any{}}}},
		}},
	}
	if _, err := client.Models.GenerateContent(t.Context(), "gemini-flash-lite-latest", history, nil); err != nil {
		t.Fatalf("GenerateContent: %v", err)
	}

	if want := "/v1beta/models/gemini-flash-lite-latest:generateContent"; gotPath != want {
		t.Errorf("path = %q, want %q", gotPath, want)
	}
	var req struct {
		Contents []struct {
			Parts []map[string]json.RawMessage `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(gotBody, &req); err != nil {
		t.Fatalf("decode request %s: %v", gotBody, err)
	}
	if len(req.Contents) != 3 {
		t.Fatalf("request has %d contents, want 3: %s", len(req.Contents), gotBody)
	}
	model := req.Contents[1].Parts
	if len(model) != 1 {
		t.Fatalf("model content has %d parts, want 1 (the call with its signature): %s", len(model), gotBody)
	}
	if _, ok := model[0]["functionCall"]; !ok {
		t.Errorf("model part has no functionCall: %s", gotBody)
	}
	// "sig" in base64, as the JSON encoding of []byte writes it.
	if got := strings.Trim(string(model[0]["thoughtSignature"]), `"`); got != "c2ln" {
		t.Errorf("functionCall part thoughtSignature = %q, want %q", got, "c2ln")
	}
}
