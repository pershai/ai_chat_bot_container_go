// Package chat orchestrates a chat turn end to end: input guard -> agent ->
// output guard, with conversation history, response caching, and persistence.
package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/agent"
	"github.com/pershai/ai_chat_bot_container_go/internal/cache"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

const cacheTTL = time.Hour

// ErrConversationNotFound is returned when the requested conversation does not
// exist or belongs to another user. Both cases give the same error, so
// conversation ids can't be probed.
var ErrConversationNotFound = errors.New("conversation not found")

// AgentRunner runs one agent turn. *agent.Builder satisfies it.
type AgentRunner interface {
	Run(ctx context.Context, userID int64, userMessage string, history []agent.Turn,
		botCfg agent.BotConfig, cc agent.ConversationContext) (string, error)
}

// ConversationStore is the persistence surface the chat pipeline needs.
// *store.Store satisfies it.
type ConversationStore interface {
	GetConversation(ctx context.Context, id, userID int64) (*models.Conversation, error)
	GetMessages(ctx context.Context, conversationID int64) ([]models.Message, error)
	DocumentStats(ctx context.Context, userID int64) (count int, version int64, err error)
	AddExchange(ctx context.Context, conversationID int64, userContent, assistantContent string) error
}

// ResponseCache stores answers to stateless turns. *cache.Cache satisfies it.
type ResponseCache interface {
	Get(ctx context.Context, key string) (string, bool)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
}

// Service processes chat messages.
type Service struct {
	builder AgentRunner
	store   ConversationStore
	cache   ResponseCache
	scanner guard.Scanner
	log     *slog.Logger
}

// NewService wires the chat service dependencies.
func NewService(b AgentRunner, s ConversationStore, c ResponseCache, sc guard.Scanner, log *slog.Logger) *Service {
	return &Service{builder: b, store: s, cache: c, scanner: sc, log: log}
}

var (
	_ AgentRunner       = (*agent.Builder)(nil)
	_ ConversationStore = (*store.Store)(nil)
	_ ResponseCache     = (*cache.Cache)(nil)
)

// Request describes one chat call.
type Request struct {
	Message        string
	UserID         int64
	ConversationID int64 // 0 means "no conversation" (stateless, cacheable)
	BotConfig      agent.BotConfig
}

// Process runs the full pipeline and returns the assistant's reply.
func (s *Service) Process(ctx context.Context, req Request) (string, error) {
	// 0. Ownership: the conversation must belong to the caller before its
	// history is read or written. Fails closed if the check can't run.
	if req.ConversationID != 0 {
		if _, err := s.store.GetConversation(ctx, req.ConversationID, req.UserID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", ErrConversationNotFound
			}
			return "", fmt.Errorf("check conversation %d: %w", req.ConversationID, err)
		}
	}

	// 1. Input guard: scan the user message before it reaches the model.
	if res := s.scanner.ScanInput(req.Message); !res.OK {
		s.log.Info("input rejected by guard", "user_id", req.UserID, "reason", res.Reason)
		return "I'm sorry, but I can't process that request: " + res.Reason + ".", nil
	}

	// 2. The user's documents: how many, and the version of the set, which
	// changes with every upload and delete.
	docCount, docsVersion, statsErr := s.store.DocumentStats(ctx, req.UserID)
	if statsErr != nil {
		s.log.Warn("document stats unavailable; answering without the cache", "user_id", req.UserID, "error", statsErr)
	}

	// 3. Cache lookup for stateless turns only (history changes context). The
	// documents version is part of the key, so an answer cached before an
	// upload or delete is never served after it. Without the version the
	// cache is skipped both ways.
	var cacheKey string
	if req.ConversationID == 0 && statsErr == nil {
		cacheKey = cache.Key("chat", req.UserID, docsVersion, req.Message)
		if cached, ok := s.cache.Get(ctx, cacheKey); ok {
			s.log.Info("returning cached response", "user_id", req.UserID)
			return cached, nil
		}
	}

	// 4. Load conversation history if a conversation is provided.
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

	// 5. Build lightweight conversation context (document count, first-message flag).
	cc := agent.ConversationContext{IsFirst: len(history) == 0, DocCount: docCount}

	botCfg := req.BotConfig
	if botCfg.BotName == "" {
		botCfg = agent.DefaultBotConfig()
	}

	// 6. Run the agent.
	response, err := s.builder.Run(ctx, req.UserID, req.Message, history, botCfg, cc)
	if err != nil {
		s.log.Error("agent run failed", "error", err)
		return "I apologize, but I encountered an error processing your request.", nil
	}

	// 7. Output guard: scan the model's reply before returning it.
	if res := s.scanner.ScanOutput(req.Message, response); !res.OK {
		s.log.Info("output rejected by guard", "user_id", req.UserID, "reason", res.Reason)
		return "I'm sorry, I can't provide that response.", nil
	}

	// 8. Persist to the conversation if one is active. Both messages are saved
	// or neither is; a failure is returned, so the client knows the turn is not
	// in the history and can resend it without creating duplicates.
	if req.ConversationID != 0 {
		if err := s.store.AddExchange(ctx, req.ConversationID, req.Message, response); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", ErrConversationNotFound
			}
			return "", fmt.Errorf("save exchange to conversation %d: %w", req.ConversationID, err)
		}
	}

	// 9. Cache stateless responses.
	if cacheKey != "" {
		if err := s.cache.Set(ctx, cacheKey, response, cacheTTL); err != nil {
			s.log.Warn("cache set failed", "error", err)
		}
	}

	return response, nil
}
