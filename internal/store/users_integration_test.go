package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestUsernamesAreCaseInsensitive(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	name := fmt.Sprintf("Alice-%d", time.Now().UnixNano())
	alice, err := st.CreateUser(ctx, name, "hash")
	if err != nil {
		t.Fatalf("CreateUser(%q): %v", name, err)
	}

	t.Run("exact duplicate is taken", func(t *testing.T) {
		_, err := st.CreateUser(ctx, name, "other-hash")
		if !errors.Is(err, ErrUsernameTaken) {
			t.Errorf("CreateUser(%q) error = %v, want ErrUsernameTaken", name, err)
		}
	})

	t.Run("same name in another case is taken", func(t *testing.T) {
		lower := strings.ToLower(name)
		_, err := st.CreateUser(ctx, lower, "other-hash")
		if !errors.Is(err, ErrUsernameTaken) {
			t.Errorf("CreateUser(%q) error = %v, want ErrUsernameTaken", lower, err)
		}
	})

	t.Run("lookup ignores case and keeps the stored spelling", func(t *testing.T) {
		upper := strings.ToUpper(name)
		got, err := st.GetUserByUsername(ctx, upper)
		if err != nil {
			t.Fatalf("GetUserByUsername(%q): %v", upper, err)
		}
		if got.ID != alice.ID || got.Username != name {
			t.Errorf("GetUserByUsername(%q) = id %d %q, want id %d %q", upper, got.ID, got.Username, alice.ID, name)
		}
	})
}
