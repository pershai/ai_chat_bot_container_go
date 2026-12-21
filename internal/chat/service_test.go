package chat

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/agent"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

// fakeStore keeps the contract of *store.Store: GetConversation filters by
// owner and answers store.ErrNotFound for a foreign or missing id, and
// AddExchange stores both messages or, on error, neither.
type fakeStore struct {
	owners      map[int64]int64 // conversation id -> owner user id
	messages    map[int64][]models.Message
	getConvErr  error
	addErr      error
	historyRead []int64 // conversation ids whose messages were read
	added       []models.Message
	docCount    int
	docsVersion int64
	statsErr    error
}

func (f *fakeStore) GetConversation(_ context.Context, id, userID int64) (*models.Conversation, error) {
	if f.getConvErr != nil {
		return nil, f.getConvErr
	}
	owner, ok := f.owners[id]
	if !ok || owner != userID {
		return nil, store.ErrNotFound
	}
	return &models.Conversation{ID: id, UserID: owner}, nil
}

func (f *fakeStore) GetMessages(_ context.Context, conversationID int64) ([]models.Message, error) {
	f.historyRead = append(f.historyRead, conversationID)
	return f.messages[conversationID], nil
}

func (f *fakeStore) DocumentStats(context.Context, int64) (int, int64, error) {
	return f.docCount, f.docsVersion, f.statsErr
}

func (f *fakeStore) AddExchange(_ context.Context, conversationID int64, userContent, assistantContent string) error {
	if f.addErr != nil {
		return f.addErr
	}
	f.added = append(f.added,
		models.Message{ID: int64(len(f.added) + 1), ConversationID: conversationID, Role: models.RoleUser, Content: userContent},
		models.Message{ID: int64(len(f.added) + 2), ConversationID: conversationID, Role: models.RoleAssistant, Content: assistantContent},
	)
	return nil
}

// fakeRunner stands in for the Gemini agent.
type fakeRunner struct {
	calls   int
	history []agent.Turn
}

func (r *fakeRunner) Run(_ context.Context, _ int64, _ string, history []agent.Turn,
	_ agent.BotConfig, _ agent.ConversationContext) (string, error) {
	r.calls++
	r.history = history
	return "assistant reply", nil
}

func TestProcess_ConversationOwnership(t *testing.T) {
	const (
		alice = int64(1)
		bob   = int64(2)
		convA = int64(7) // alice's conversation
	)

	tests := []struct {
		name        string
		userID      int64
		convID      int64
		getConvErr  error
		wantErr     error // checked with errors.Is; nil means success
		wantAnyErr  bool  // an error that must not be ErrConversationNotFound
		wantRuns    int
		wantReads   int
		wantAdded   int
		wantReply   string
		wantHistLen int
	}{
		{
			name:    "foreign conversation is not found",
			userID:  bob,
			convID:  convA,
			wantErr: ErrConversationNotFound,
		},
		{
			name:    "missing conversation is not found",
			userID:  bob,
			convID:  99,
			wantErr: ErrConversationNotFound,
		},
		{
			name:       "owner check failing is an error, not a pass",
			userID:     alice,
			convID:     convA,
			getConvErr: errors.New("db down"),
			wantAnyErr: true,
		},
		{
			name:        "own conversation is processed",
			userID:      alice,
			convID:      convA,
			wantRuns:    1,
			wantReads:   1,
			wantAdded:   2,
			wantReply:   "assistant reply",
			wantHistLen: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStore{
				owners: map[int64]int64{convA: alice},
				messages: map[int64][]models.Message{
					convA: {{ConversationID: convA, Role: models.RoleUser, Content: "alice's secret"}},
				},
				getConvErr: tt.getConvErr,
			}
			runner := &fakeRunner{}
			svc := NewService(runner, st, nil, guard.NewDefault(guard.Config{}), slog.New(slog.DiscardHandler))

			reply, err := svc.Process(context.Background(), Request{
				Message:        "hello",
				UserID:         tt.userID,
				ConversationID: tt.convID,
			})

			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Process() error = %v, want %v", err, tt.wantErr)
				}
			case tt.wantAnyErr:
				if err == nil || errors.Is(err, ErrConversationNotFound) {
					t.Fatalf("Process() error = %v, want a non-nil error other than ErrConversationNotFound", err)
				}
			default:
				if err != nil {
					t.Fatalf("Process() error = %v, want nil", err)
				}
			}

			if reply != tt.wantReply {
				t.Errorf("reply = %q, want %q", reply, tt.wantReply)
			}
			if runner.calls != tt.wantRuns {
				t.Errorf("agent runs = %d, want %d", runner.calls, tt.wantRuns)
			}
			if len(st.historyRead) != tt.wantReads {
				t.Errorf("history reads = %v, want %d", st.historyRead, tt.wantReads)
			}
			if len(st.added) != tt.wantAdded {
				t.Errorf("messages added = %d, want %d", len(st.added), tt.wantAdded)
			}
			if len(runner.history) != tt.wantHistLen {
				t.Errorf("history passed to agent = %d turns, want %d", len(runner.history), tt.wantHistLen)
			}
		})
	}
}

func TestProcess_SaveExchange(t *testing.T) {
	const (
		alice = int64(1)
		convA = int64(7)
	)

	tests := []struct {
		name       string
		addErr     error
		wantErr    error // checked with errors.Is
		wantAnyErr bool  // an error that must not be ErrConversationNotFound
		wantReply  string
		wantAdded  []models.Message // role and content only
	}{
		{
			name:      "exchange is saved as the user message, then the reply",
			wantReply: "assistant reply",
			wantAdded: []models.Message{
				{Role: models.RoleUser, Content: "hello"},
				{Role: models.RoleAssistant, Content: "assistant reply"},
			},
		},
		{
			name:       "save failure is reported, not swallowed",
			addErr:     errors.New("db down"),
			wantAnyErr: true,
		},
		{
			name:    "conversation deleted before the save is not found",
			addErr:  store.ErrNotFound,
			wantErr: ErrConversationNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStore{owners: map[int64]int64{convA: alice}, addErr: tt.addErr}
			svc := NewService(&fakeRunner{}, st, nil, guard.NewDefault(guard.Config{}), slog.New(slog.DiscardHandler))

			reply, err := svc.Process(context.Background(), Request{Message: "hello", UserID: alice, ConversationID: convA})

			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Process() error = %v, want %v", err, tt.wantErr)
				}
			case tt.wantAnyErr:
				if err == nil || errors.Is(err, ErrConversationNotFound) {
					t.Fatalf("Process() error = %v, want a non-nil error other than ErrConversationNotFound", err)
				}
			default:
				if err != nil {
					t.Fatalf("Process() error = %v, want nil", err)
				}
			}

			if reply != tt.wantReply {
				t.Errorf("reply = %q, want %q", reply, tt.wantReply)
			}
			if len(st.added) != len(tt.wantAdded) {
				t.Fatalf("messages added = %d, want %d: %+v", len(st.added), len(tt.wantAdded), st.added)
			}
			for i, want := range tt.wantAdded {
				if st.added[i].Role != want.Role || st.added[i].Content != want.Content {
					t.Errorf("message %d = %s %q, want %s %q", i, st.added[i].Role, st.added[i].Content, want.Role, want.Content)
				}
			}
		})
	}
}

// fakeCache records reads and writes.
type fakeCache struct {
	entries map[string]string
	gets    int
	sets    int
}

func (c *fakeCache) Get(_ context.Context, key string) (string, bool) {
	c.gets++
	v, ok := c.entries[key]
	return v, ok
}

func (c *fakeCache) Set(_ context.Context, key, value string, _ time.Duration) error {
	c.sets++
	c.entries[key] = value
	return nil
}

func TestProcess_CacheFollowsDocuments(t *testing.T) {
	ask := func(svc *Service) {
		t.Helper()
		if _, err := svc.Process(context.Background(), Request{Message: "what is the retry policy?", UserID: 1}); err != nil {
			t.Fatalf("Process: %v", err)
		}
	}

	t.Run("same documents: the second answer comes from the cache", func(t *testing.T) {
		st, runner, c := &fakeStore{docsVersion: 3}, &fakeRunner{}, &fakeCache{entries: map[string]string{}}
		svc := NewService(runner, st, c, guard.NewDefault(guard.Config{}), slog.New(slog.DiscardHandler))
		ask(svc)
		ask(svc)
		if runner.calls != 1 {
			t.Errorf("agent runs = %d, want 1", runner.calls)
		}
	})

	t.Run("a document uploaded or deleted in between: the agent answers again", func(t *testing.T) {
		st, runner, c := &fakeStore{docsVersion: 3}, &fakeRunner{}, &fakeCache{entries: map[string]string{}}
		svc := NewService(runner, st, c, guard.NewDefault(guard.Config{}), slog.New(slog.DiscardHandler))
		ask(svc)
		st.docsVersion = 4
		ask(svc)
		if runner.calls != 2 {
			t.Errorf("agent runs = %d, want 2: the cached answer predates the upload", runner.calls)
		}
	})

	t.Run("documents unknown: no cache read or write", func(t *testing.T) {
		st, runner, c := &fakeStore{statsErr: errors.New("db down")}, &fakeRunner{}, &fakeCache{entries: map[string]string{}}
		svc := NewService(runner, st, c, guard.NewDefault(guard.Config{}), slog.New(slog.DiscardHandler))
		ask(svc)
		if c.gets != 0 || c.sets != 0 {
			t.Errorf("cache gets = %d, sets = %d; want 0, 0", c.gets, c.sets)
		}
		if runner.calls != 1 {
			t.Errorf("agent runs = %d, want 1", runner.calls)
		}
	})
}
