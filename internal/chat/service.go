// Package chat orchestrates a chat turn end to end: input guard -> agent ->
// output guard, with conversation history, response caching, and persistence.
package chat

import (
	"context"
	"log/slog"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/agent"
	"github.com/pershai/ai_chat_bot_container_go/internal/cache"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

const cacheTTL = time.Hour

// Service processes chat messages.
type Service struct {
	builder *agent.Builder
	store   *store.Store
	cache   *cache.Cache
	scanner guard.Scanner
	log     *slog.Logger
}

// NewService wires the chat service dependencies.
func NewService(b *agent.Builder, s *store.Store, c *cache.Cache, sc guard.Scanner, log *slog.Logger) *Service {
	return &Service{builder: b, store: s, cache: c, scanner: sc, log: log}
}

// Request describes one chat call.
type Request struct {
	Message        string
	UserID         int64
	ConversationID int64 // 0 means "no conversation" (stateless, cacheable)
	BotConfig      agent.BotConfig
}

// Process runs the full pipeline and returns the assistant's reply.
func (s *Service) Process(ctx context.Context, req Request) (string, error) {
	// 1. Input guard: scan the user message before it reaches the model.
	if res := s.scanner.ScanInput(req.Message); !res.OK {
		s.log.Info("input rejected by guard", "user_id", req.UserID, "reason", res.Reason)
		return "I'm sorry, but I can't process that request: " + res.Reason + ".", nil
	}

	// 2. Cache lookup for stateless turns only (history changes context).
	var cacheKey string
	if req.ConversationID == 0 {
		cacheKey = cache.Key("chat", req.UserID, req.Message)
		if cached, ok := s.cache.Get(ctx, cacheKey); ok {
			s.log.Info("returning cached response", "user_id", req.UserID)
			return cached, nil
		}
	}

	// 3. Load conversation history if a conversation is provided.
	var history []agent.Turn
	if req.ConversationID != 0 {
		msgs, err := s.store.GetMessages(ctx, req.ConversationID)
		if err != nil {
			s.log.Error("load history failed", "error", err)
		} else {
			history = make([]agent.Turn, 0, len(msgs))
			for _, m := range msgs {
				history = append(history, agent.Turn{Role: m.Role, Content: m.Content})
			}
		}
	}

	// 4. Build lightweight conversation context (document count, first-message flag).
	cc := agent.ConversationContext{IsFirst: len(history) == 0}
	if n, err := s.store.CountDocuments(ctx, req.UserID); err == nil {
		cc.DocCount = n
	}

	botCfg := req.BotConfig
	if botCfg.BotName == "" {
		botCfg = agent.DefaultBotConfig()
	}

	// 5. Run the agent.
	response, err := s.builder.Run(ctx, req.UserID, req.Message, history, botCfg, cc)
	if err != nil {
		s.log.Error("agent run failed", "error", err)
		return "I apologize, but I encountered an error processing your request.", nil
	}

	// 6. Output guard: scan the model's reply before returning it.
	if res := s.scanner.ScanOutput(req.Message, response); !res.OK {
		s.log.Info("output rejected by guard", "user_id", req.UserID, "reason", res.Reason)
		return "I'm sorry, I can't provide that response.", nil
	}

	// 7. Persist to the conversation if one is active.
	if req.ConversationID != 0 {
		if _, err := s.store.AddMessage(ctx, req.ConversationID, models.RoleUser, req.Message); err != nil {
			s.log.Error("save user message failed", "error", err)
		}
		if _, err := s.store.AddMessage(ctx, req.ConversationID, models.RoleAssistant, response); err != nil {
			s.log.Error("save assistant message failed", "error", err)
		}
	}

	// 8. Cache stateless responses.
	if req.ConversationID == 0 {
		if err := s.cache.Set(ctx, cacheKey, response, cacheTTL); err != nil {
			s.log.Warn("cache set failed", "error", err)
		}
	}

	return response, nil
}
