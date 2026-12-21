package agent

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/config"
	"github.com/pershai/ai_chat_bot_container_go/internal/gemini"
	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
)

// TestLive_KnowledgeBaseTool runs one tool round trip against the real Gemini
// API: the model has to call search_knowledge_base and answer from the passage
// it gets, citing the passage's source with its PDF page. It guards the
// thought signature workaround in internal/gemini; run it after every MAF-Go or
// genai update and after changing the prompts. It costs a few model calls, so
// it is skipped unless GEMINI_LIVE_TEST=1.
func TestLive_KnowledgeBaseTool(t *testing.T) {
	if os.Getenv("GEMINI_LIVE_TEST") != "1" {
		t.Skip("set GEMINI_LIVE_TEST=1 and GEMINI_API_KEY to call the live Gemini API")
	}
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" {
		t.Fatal("GEMINI_LIVE_TEST=1 but GEMINI_API_KEY is not set")
	}
	model := cmp.Or(os.Getenv("LLM_MODEL_NAME"), "gemini-flash-lite-latest")

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	client, err := gemini.NewClient(ctx, gemini.Config{APIKey: key})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	search := &fakeSearch{results: []rag.SearchResult{{Document: rag.Document{
		Content: "Retries stop after five attempts.",
		// As Qdrant's JSON decodes it: numbers are float64.
		Metadata: map[string]any{"filename": "retry-policy.pdf", "page": float64(2)},
	}}}}
	b := NewBuilder(client, search, &config.Config{LLMModelName: model, RAGTopK: 3}, slog.New(slog.NewTextHandler(os.Stderr, nil)))

	got, err := b.Run(ctx, 42, "According to my documents, after how many attempts do retries stop?",
		nil, DefaultBotConfig(), ConversationContext{DocCount: 1})
	if err != nil {
		t.Fatalf("Run on %s: %v", model, err)
	}
	t.Logf("%s answered %q after %d search(es)", model, got, len(search.calls))
	if len(search.calls) == 0 {
		t.Errorf("the model answered without calling %s", searchToolName)
	}
	if !strings.Contains(strings.ToLower(got), "five") && !strings.Contains(got, "5") {
		t.Errorf("answer does not use the passage (five attempts): %q", got)
	}
	if !strings.Contains(got, "retry-policy.pdf p.2") {
		t.Errorf("answer does not cite the source with its page (retry-policy.pdf p.2): %q", got)
	}
}
