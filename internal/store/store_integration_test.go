package store

import (
	"context"
	"testing"
	"time"
)

func TestPing(t *testing.T) {
	st := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping on an open pool: %v", err)
	}
	st.Close()
	if err := st.Ping(ctx); err == nil {
		t.Error("Ping on a closed pool returned nil, want an error")
	}
}
