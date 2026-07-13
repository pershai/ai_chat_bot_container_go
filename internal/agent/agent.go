// Package agent builds and runs the chat agent on top of MAF-Go (Microsoft
// Agent Framework for Go).
//
// Retrieval is done as a pre-retrieval step: before the model is called, the
// hybrid RAG search runs and any matching passages are injected into the user
// message. This keeps the request a single generateContent call (no function
// calling), which is both deterministic and compatible across Gemini model
// generations.
package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/microsoft/agent-framework-go/agent"
	"github.com/microsoft/agent-framework-go/message"
	"github.com/microsoft/agent-framework-go/provider/geminiprovider"
	"github.com/pershai/ai_chat_bot_container_go/internal/config"
	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
	"google.golang.org/genai"
)

// Builder constructs per-request agents. It holds long-lived dependencies
// (genai client, hybrid search, config) and is safe for concurrent use.
type Builder struct {
	genai  *genai.Client
	search *rag.HybridSearch
	cfg    *config.Config
	log    *slog.Logger
}

// NewBuilder wires the agent builder's dependencies.
func NewBuilder(g *genai.Client, search *rag.HybridSearch, cfg *config.Config, log *slog.Logger) *Builder {
	return &Builder{genai: g, search: search, cfg: cfg, log: log}
}

// Turn is one prior message in the conversation, used to seed multi-turn history.
type Turn struct {
	Role    string // "user" | "assistant"
	Content string
}

// Run executes a single agent turn for userID: it retrieves relevant knowledge
// base passages, builds an agent with the dynamic system prompt, replays
// history, and asks the current (context-augmented) message.
func (b *Builder) Run(
	ctx context.Context,
	userID int64,
	userMessage string,
	history []Turn,
	botCfg BotConfig,
	cc ConversationContext,
) (string, error) {
	systemPrompt := BuildSystemPrompt(botCfg, cc)

	a := geminiprovider.NewAgent(b.genai, geminiprovider.AgentConfig{
		Model:        b.cfg.LLMModelName,
		Instructions: systemPrompt,
		Config: agent.Config{
			Name: botCfg.BotName,
		},
	})

	// Pre-retrieval: augment the current message with knowledge base context.
	augmented := b.augmentWithRAG(ctx, userID, userMessage)

	msgs := make([]*message.Message, 0, len(history)+1)
	for _, t := range history {
		m := message.NewText(t.Content)
		if t.Role == "assistant" {
			m.Role = message.RoleAssistant
		} else {
			m.Role = message.RoleUser
		}
		msgs = append(msgs, m)
	}
	current := message.NewText(augmented)
	current.Role = message.RoleUser
	msgs = append(msgs, current)

	resp, err := a.Run(ctx, msgs).Collect()
	if err != nil {
		return "", fmt.Errorf("agent run: %w", err)
	}
	return resp.String(), nil
}

// augmentWithRAG runs hybrid search for the query and, when passages are found,
// prepends them to the user message as grounding context. On any retrieval
// error it degrades gracefully to the original message.
func (b *Builder) augmentWithRAG(ctx context.Context, userID int64, userMessage string) string {
	results, err := b.search.Search(ctx, userMessage, userID, b.cfg.RAGTopK, true)
	if err != nil {
		b.log.Warn("rag retrieval failed; answering without context", "error", err)
		return userMessage
	}
	if len(results) == 0 {
		return userMessage
	}

	var sb strings.Builder
	sb.WriteString("Relevant information from the user's knowledge base:\n\n")
	for i, r := range results {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "[Source: %s]\n%s", r.Document.Source(), r.Document.Content)
	}
	sb.WriteString("\n\n---\n\nUser question: ")
	sb.WriteString(userMessage)
	return sb.String()
}
