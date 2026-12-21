package cache

import (
	"context"
	"testing"
	"time"
)

func TestKey(t *testing.T) {
	tests := []struct {
		name     string
		a, b     []any
		wantSame bool
	}{
		{
			name:     "same parts give the same key",
			a:        []any{int64(1), "hello"},
			b:        []any{int64(1), "hello"},
			wantSame: true,
		},
		{
			name:     "different users with the same message",
			a:        []any{int64(1), "hello"},
			b:        []any{int64(2), "hello"},
			wantSame: false,
		},
		{
			// user 1 + "2 ..." used to hash the same string as user 12 + " ...",
			// so one user could be served the other's cached answer.
			name:     "user id digits do not run into the message",
			a:        []any{int64(1), "2 what is in my contract?"},
			b:        []any{int64(12), " what is in my contract?"},
			wantSame: false,
		},
		{
			name:     "separator characters inside a part",
			a:        []any{"a:1:b", "c"},
			b:        []any{"a", "1:b:c"},
			wantSame: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ka := Key("chat", tt.a...)
			kb := Key("chat", tt.b...)
			if got := ka == kb; got != tt.wantSame {
				t.Errorf("Key(%#v) == Key(%#v) is %v, want %v (keys %s, %s)", tt.a, tt.b, got, tt.wantSame, ka, kb)
			}
		})
	}
}

func TestPing_Unreachable(t *testing.T) {
	c := New("127.0.0.1:1") // nothing listens on port 1
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Ping(ctx); err == nil {
		t.Error("Ping to an unreachable Redis returned nil, want an error")
	}
}
