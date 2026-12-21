package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

// testStore connects to the database in TEST_DATABASE_URL, migrates it and
// skips the test when the variable is not set. Under CI (CI is set, as GitHub
// Actions does) a missing database fails the test instead: a skip there would
// pass the build without running these tests. Point it at a throwaway
// database: the tests insert rows.
func testStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL not set: CI must run the store integration tests")
		}
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

// newConversation creates a fresh user and one conversation owned by it.
func newConversation(t *testing.T, st *Store) *models.Conversation {
	t.Helper()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, fmt.Sprintf("user-%d", time.Now().UnixNano()), "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	c, err := st.CreateConversation(ctx, u.ID, "test")
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	return c
}

func TestAddExchange(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	t.Run("saves both messages in order and bumps updated_at", func(t *testing.T) {
		conv := newConversation(t, st)

		if err := st.AddExchange(ctx, conv.ID, "question", "answer"); err != nil {
			t.Fatalf("AddExchange: %v", err)
		}

		msgs, err := st.GetMessages(ctx, conv.ID)
		if err != nil {
			t.Fatalf("GetMessages: %v", err)
		}
		if len(msgs) != 2 {
			t.Fatalf("got %d messages, want 2", len(msgs))
		}
		if msgs[0].Role != models.RoleUser || msgs[0].Content != "question" {
			t.Errorf("first message = %s %q, want user %q", msgs[0].Role, msgs[0].Content, "question")
		}
		if msgs[1].Role != models.RoleAssistant || msgs[1].Content != "answer" {
			t.Errorf("second message = %s %q, want assistant %q", msgs[1].Role, msgs[1].Content, "answer")
		}

		got, err := st.GetConversation(ctx, conv.ID, conv.UserID)
		if err != nil {
			t.Fatalf("GetConversation: %v", err)
		}
		if !got.UpdatedAt.After(conv.UpdatedAt) {
			t.Errorf("updated_at = %v, want after %v", got.UpdatedAt, conv.UpdatedAt)
		}
	})

	t.Run("failed reply leaves no user message behind", func(t *testing.T) {
		conv := newConversation(t, st)

		// PostgreSQL rejects a NUL byte in TEXT, so the second insert fails.
		if err := st.AddExchange(ctx, conv.ID, "question", "bad\x00reply"); err == nil {
			t.Fatal("AddExchange succeeded, want an error for the NUL byte")
		}

		msgs, err := st.GetMessages(ctx, conv.ID)
		if err != nil {
			t.Fatalf("GetMessages: %v", err)
		}
		if len(msgs) != 0 {
			t.Errorf("got %d messages after a failed exchange, want 0: %+v", len(msgs), msgs)
		}
	})

	t.Run("missing conversation is ErrNotFound", func(t *testing.T) {
		err := st.AddExchange(ctx, -1, "question", "answer")
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("AddExchange error = %v, want ErrNotFound", err)
		}
	})
}
