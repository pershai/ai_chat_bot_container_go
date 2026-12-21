package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pershai/ai_chat_bot_container_go/internal/config"
	"github.com/pershai/ai_chat_bot_container_go/internal/gemini"
	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
)

// geminiRequest is the part of a generateContent request the fake reads.
type geminiRequest struct {
	Contents []struct {
		Role  string                       `json:"role"`
		Parts []map[string]json.RawMessage `json:"parts"`
	} `json:"contents"`
	Tools []struct {
		FunctionDeclarations []struct {
			Name string `json:"name"`
		} `json:"functionDeclarations"`
	} `json:"tools"`
}

func (r geminiRequest) declares(name string) bool {
	for _, t := range r.Tools {
		for _, d := range t.FunctionDeclarations {
			if d.Name == name {
				return true
			}
		}
	}
	return false
}

// fakeGemini answers generateContent like Gemini 3 does. While the request
// declares search_knowledge_base and the tool has answered fewer than
// toolRounds times, it asks for the tool, with the thought signature on the
// call part. Otherwise it answers with text. Like the live API, it rejects a
// request whose function call part comes back without its signature.
type fakeGemini struct {
	toolRounds int

	mu       sync.Mutex
	requests []geminiRequest
	raw      []string
}

const (
	missingSignature = `{"error":{"code":400,"message":"Function call is missing a thought_signature in functionCall parts.","status":"INVALID_ARGUMENT"}}`
	finalAnswer      = "Retries stop after five attempts [retry-policy.md]."
)

func (f *fakeGemini) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req geminiRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, `{"error":{"code":400,"message":"bad json","status":"INVALID_ARGUMENT"}}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.raw = append(f.raw, string(body))
	f.mu.Unlock()

	answered := 0
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if _, ok := p["functionCall"]; ok {
				if _, signed := p["thoughtSignature"]; !signed {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, missingSignature)
					return
				}
			}
			if _, ok := p["functionResponse"]; ok {
				answered++
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if req.declares("search_knowledge_base") && answered < f.toolRounds {
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[`+
			`{"functionCall":{"name":"search_knowledge_base","args":{"query":"retry policy"}},"thoughtSignature":"c2lnLTE="}`+
			`]},"finishReason":"STOP"}]}`)
		return
	}
	_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"`+finalAnswer+`"}]},"finishReason":"STOP"}]}`)
}

// fakeSearch records the searches it gets and answers with results or err.
type fakeSearch struct {
	results []rag.SearchResult
	err     error

	mu    sync.Mutex
	calls []searchCall
}

type searchCall struct {
	query  string
	userID int64
	k      int
}

func (s *fakeSearch) Search(_ context.Context, query string, userID int64, k int, _ bool) ([]rag.SearchResult, error) {
	s.mu.Lock()
	s.calls = append(s.calls, searchCall{query: query, userID: userID, k: k})
	s.mu.Unlock()
	return s.results, s.err
}

func TestRun_KnowledgeBaseTool(t *testing.T) {
	retryPassage := []rag.SearchResult{{Document: rag.Document{
		Content:  "Retries stop after five attempts.",
		Metadata: map[string]any{"filename": "retry-policy.md"},
	}}}
	const question = "After how many attempts do retries stop?"

	tests := []struct {
		name         string
		toolRounds   int
		search       *fakeSearch
		wantSearches int
		wantInResult []string // text the tool result sent to the model contains
	}{
		{
			name:         "model searches, then answers from the passages",
			toolRounds:   1,
			search:       &fakeSearch{results: retryPassage},
			wantSearches: 1,
			wantInResult: []string{"Retries stop after five attempts.", "retry-policy.md"},
		},
		{
			name:         "search failure gives the model no passages, not an error",
			toolRounds:   1,
			search:       &fakeSearch{err: errors.New("qdrant: connection refused")},
			wantSearches: 1,
		},
		{
			name:         "tool rounds are capped",
			toolRounds:   10,
			search:       &fakeSearch{results: retryPassage},
			wantSearches: maxToolRounds,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeGemini{toolRounds: tt.toolRounds}
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)

			client, err := gemini.NewClient(t.Context(), gemini.Config{APIKey: "test-key", BaseURL: srv.URL})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			cfg := &config.Config{LLMModelName: "gemini-flash-lite-latest", RAGTopK: 3}
			b := NewBuilder(client, tt.search, cfg, slog.New(slog.DiscardHandler))

			got, err := b.Run(t.Context(), 42, question, nil, DefaultBotConfig(), ConversationContext{IsFirst: true})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got != finalAnswer {
				t.Errorf("Run = %q, want %q", got, finalAnswer)
			}

			if len(fake.requests) == 0 {
				t.Fatal("no request reached the model")
			}
			first := fake.requests[0]
			if !first.declares("search_knowledge_base") {
				t.Errorf("first request does not declare search_knowledge_base: %s", fake.raw[0])
			}
			last := first.Contents[len(first.Contents)-1]
			var text string
			if len(last.Parts) > 0 {
				_ = json.Unmarshal(last.Parts[0]["text"], &text)
			}
			if text != question {
				t.Errorf("message sent to the model = %q, want the user's message unchanged", text)
			}

			if len(tt.search.calls) != tt.wantSearches {
				t.Fatalf("searches = %d, want %d", len(tt.search.calls), tt.wantSearches)
			}
			for _, c := range tt.search.calls {
				if c.userID != 42 || c.query != "retry policy" || c.k != 3 {
					t.Errorf("search = %+v, want query %q for user 42 with k 3", c, "retry policy")
				}
			}
			if len(fake.raw) < 2 {
				t.Fatalf("model got %d requests, want the tool result in a second one", len(fake.raw))
			}
			for _, want := range tt.wantInResult {
				if !strings.Contains(fake.raw[1], want) {
					t.Errorf("tool result sent to the model lacks %q: %s", want, fake.raw[1])
				}
			}
		})
	}
}

func TestBuildSystemPrompt_NamesTheSearchTool(t *testing.T) {
	for _, mode := range []string{"strict", "flexible"} {
		t.Run(mode, func(t *testing.T) {
			cfg := DefaultBotConfig()
			cfg.ToolUsageMode = mode
			prompt := BuildSystemPrompt(cfg, ConversationContext{})
			if !strings.Contains(prompt, searchToolName) {
				t.Errorf("%s prompt does not name the %s tool:\n%s", mode, searchToolName, prompt)
			}
			if strings.Contains(prompt, "Relevant information from the user's knowledge base") {
				t.Errorf("%s prompt still describes injected passages:\n%s", mode, prompt)
			}
		})
	}
}
