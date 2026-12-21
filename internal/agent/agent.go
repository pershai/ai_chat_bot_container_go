// Package agent builds and runs the chat agent on top of MAF-Go (Microsoft
// Agent Framework for Go).
//
// Retrieval is a tool: the model calls search_knowledge_base when a question
// needs the user's documents, and MAF-Go runs the hybrid search and sends the
// passages back. On Gemini 3 this works only through the genai client from
// internal/gemini, which puts the thought signatures where Gemini expects them.
package agent

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/microsoft/agent-framework-go/agent"
	"github.com/microsoft/agent-framework-go/agent/harness/toolautocall"
	"github.com/microsoft/agent-framework-go/message"
	"github.com/microsoft/agent-framework-go/provider/geminiprovider"
	"github.com/microsoft/agent-framework-go/tool"
	"github.com/microsoft/agent-framework-go/tool/functool"
	"github.com/pershai/ai_chat_bot_container_go/internal/config"
	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
	"google.golang.org/genai"
)

// Searcher finds the passages of one user's documents that match a query.
// *rag.HybridSearch implements it.
type Searcher interface {
	Search(ctx context.Context, query string, userID int64, k int, useHybrid bool) ([]rag.SearchResult, error)
}

// Builder constructs per-request agents. It holds long-lived dependencies
// (genai client, hybrid search, config) and is safe for concurrent use.
type Builder struct {
	genai  *genai.Client
	search Searcher
	cfg    *config.Config
	log    *slog.Logger
}

// NewBuilder wires the agent builder's dependencies.
func NewBuilder(g *genai.Client, search Searcher, cfg *config.Config, log *slog.Logger) *Builder {
	return &Builder{genai: g, search: search, cfg: cfg, log: log}
}

// Turn is one prior message in the conversation, used to seed multi-turn history.
type Turn struct {
	Role    string // "user" | "assistant"
	Content string
}

// Run executes a single agent turn for userID: it builds an agent with the
// dynamic system prompt and the knowledge base tool, replays history, and asks
// the current message.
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
			Name:  botCfg.BotName,
			Tools: []tool.Tool{b.searchTool(userID)},
		},
		ToolAutoCall: &toolautocall.Config{
			Logger:                      b.log,
			MaximumIterationsPerRequest: new(maxToolRounds),
		},
	})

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
	current := message.NewText(userMessage)
	current.Role = message.RoleUser
	msgs = append(msgs, current)

	resp, err := a.Run(ctx, msgs).Collect()
	if err != nil {
		return "", fmt.Errorf("agent run: %w", err)
	}
	return resp.String(), nil
}

const (
	// maxToolRounds caps the tool rounds of one run; each round is a search
	// and another model call. After the last one the model has to answer.
	maxToolRounds  = 3
	searchToolName = "search_knowledge_base"
)

type searchArgs struct {
	Query string `json:"query" jsonschema:"what to look for in the user's documents, as a short search query"`
}

type passage struct {
	Source  string `json:"source"`
	Content string `json:"content"`
}

type searchResult struct {
	Passages []passage `json:"passages"`
}

// searchTool searches userID's documents. The user comes from the
// authenticated request, never from the model: the only argument is the query.
// A failed search gives the model no passages, so it answers as for a question
// the documents don't cover, and the failure goes to the log.
func (b *Builder) searchTool(userID int64) tool.Tool {
	return functool.MustNew(functool.Config{
		Name: searchToolName,
		Description: "Search the user's uploaded documents. Returns the matching passages, each with its source " +
			"(the filename, and the page for PDFs); an empty list means nothing matched.",
	}, func(ctx context.Context, args searchArgs) (searchResult, error) {
		results, err := b.search.Search(ctx, args.Query, userID, b.cfg.RAGTopK, true)
		if err != nil {
			b.log.Warn("knowledge base search failed; the model gets no passages", "error", err)
			return searchResult{Passages: []passage{}}, nil
		}
		out := searchResult{Passages: make([]passage, 0, len(results))}
		for _, r := range results {
			out.Passages = append(out.Passages, passage{Source: r.Document.Source(), Content: r.Document.Content})
		}
		return out, nil
	})
}
