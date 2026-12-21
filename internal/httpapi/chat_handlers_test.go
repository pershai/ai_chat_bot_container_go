package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/agent"
	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/chat"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

// fakeUsers keeps the contract of *store.Store for auth: store.ErrNotFound
// for an unknown username.
type fakeUsers map[string]int64

func (f fakeUsers) CreateUser(context.Context, string, string) (*models.User, error) {
	return nil, errors.New("not used")
}

func (f fakeUsers) GetUserByUsername(_ context.Context, username string) (*models.User, error) {
	id, ok := f[username]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &models.User{ID: id, Username: username}, nil
}

// fakeConversations filters by owner like the real query
// (WHERE id = $1 AND user_id = $2).
type fakeConversations map[int64]int64 // conversation id -> owner user id

func (f fakeConversations) GetConversation(_ context.Context, id, userID int64) (*models.Conversation, error) {
	owner, ok := f[id]
	if !ok || owner != userID {
		return nil, store.ErrNotFound
	}
	return &models.Conversation{ID: id, UserID: owner}, nil
}

func (f fakeConversations) GetMessages(context.Context, int64) ([]models.Message, error) {
	return []models.Message{{Role: models.RoleUser, Content: "alice's secret"}}, nil
}

func (f fakeConversations) DocumentStats(context.Context, int64) (int, int64, error) {
	return 0, 0, nil
}

func (f fakeConversations) AddExchange(context.Context, int64, string, string) error { return nil }

type echoRunner struct{}

func (echoRunner) Run(context.Context, int64, string, []agent.Turn, agent.BotConfig, agent.ConversationContext) (string, error) {
	return "assistant reply", nil
}

func TestHandleChat_ConversationOwnership(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	authSvc := auth.NewService(fakeUsers{"alice": 1, "bob": 2}, "test-secret")
	chatSvc := chat.NewService(echoRunner{}, fakeConversations{7: 1}, nil, guard.NewDefault(guard.Config{}), log)
	router := New(authSvc, chatSvc, nil, log, time.Minute).Router()

	post := func(t *testing.T, username string, convID int64) *httptest.ResponseRecorder {
		t.Helper()
		token, err := authSvc.CreateAccessToken(username)
		if err != nil {
			t.Fatalf("CreateAccessToken: %v", err)
		}
		body := fmt.Sprintf(`{"message":"hello","conversation_id":%d}`, convID)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/chat", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	foreign := post(t, "bob", 7)  // alice's conversation
	missing := post(t, "bob", 99) // no such conversation
	own := post(t, "alice", 7)

	if foreign.Code != http.StatusNotFound {
		t.Errorf("foreign conversation: status = %d, want %d (body %s)", foreign.Code, http.StatusNotFound, foreign.Body)
	}
	if missing.Code != http.StatusNotFound {
		t.Errorf("missing conversation: status = %d, want %d (body %s)", missing.Code, http.StatusNotFound, missing.Body)
	}
	if foreign.Body.String() != missing.Body.String() {
		t.Errorf("foreign and missing conversations must look the same:\nforeign: %s\nmissing: %s", foreign.Body, missing.Body)
	}
	if own.Code != http.StatusOK {
		t.Errorf("own conversation: status = %d, want %d (body %s)", own.Code, http.StatusOK, own.Body)
	}
}

// stalledConversations answers GetConversation only when the request's context
// ends, like a stalled database; the error wraps ctx.Err(), as pgx does.
// Without a deadline it gives up after two seconds.
type stalledConversations struct{ fakeConversations }

func (stalledConversations) GetConversation(ctx context.Context, _, _ int64) (*models.Conversation, error) {
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("get conversation: %w", ctx.Err())
	case <-time.After(2 * time.Second):
		return nil, errors.New("get conversation: no deadline reached the store")
	}
}

// stalledRunner is a model call that answers only when the context ends.
type stalledRunner struct{}

func (stalledRunner) Run(ctx context.Context, _ int64, _ string, _ []agent.Turn, _ agent.BotConfig, _ agent.ConversationContext) (string, error) {
	select {
	case <-ctx.Done():
		return "", fmt.Errorf("agent run: %w", ctx.Err())
	case <-time.After(2 * time.Second):
		return "", errors.New("agent run: no deadline reached the model call")
	}
}

func TestHandleChat_Deadline(t *testing.T) {
	tests := []struct {
		name       string
		runner     chat.AgentRunner
		store      chat.ConversationStore
		wantStatus int
	}{
		{
			name:       "stalled database",
			runner:     echoRunner{},
			store:      stalledConversations{fakeConversations{7: 1}},
			wantStatus: http.StatusGatewayTimeout,
		},
		{
			// An agent error, a timeout included, still becomes the 200
			// apology: the budget only cuts the call short.
			name:       "stalled model call",
			runner:     stalledRunner{},
			store:      fakeConversations{7: 1},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := slog.New(slog.DiscardHandler)
			authSvc := auth.NewService(fakeUsers{"alice": 1}, "test-secret")
			chatSvc := chat.NewService(tt.runner, tt.store, nil, guard.NewDefault(guard.Config{}), log)
			router := New(authSvc, chatSvc, nil, log, 50*time.Millisecond).Router()

			token, err := authSvc.CreateAccessToken("alice")
			if err != nil {
				t.Fatalf("CreateAccessToken: %v", err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/chat", strings.NewReader(`{"message":"hello","conversation_id":7}`))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()

			start := time.Now()
			router.ServeHTTP(rec, req)
			elapsed := time.Since(start)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body)
			}
			if elapsed > time.Second {
				t.Errorf("request took %v, want it cut off near the 50ms budget", elapsed)
			}
		})
	}
}
