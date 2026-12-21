// Package cache provides a small Redis-backed response cache. All operations
// are best-effort: cache failures are logged by callers, never fatal.
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache wraps a Redis client.
type Cache struct {
	rdb *redis.Client
}

// New creates a Cache connected to addr (host:port).
func New(addr string) *Cache {
	return &Cache{rdb: redis.NewClient(&redis.Options{Addr: addr, DB: 0})}
}

// Close closes the underlying Redis connection.
func (c *Cache) Close() error {
	return c.rdb.Close()
}

// Ping reports whether Redis answers. /readyz calls it.
func (c *Cache) Ping(ctx context.Context) error {
	return c.rdb.Ping(ctx).Err()
}

// Key builds a stable cache key from a prefix and arbitrary parts, hashed with
// sha256 to keep keys a fixed length regardless of input. Each part is written
// with its length, so parts can't run into each other: (1, "2x") and (12, "x")
// give different keys, and one user is never served another user's entry.
func Key(prefix string, parts ...any) string {
	h := sha256.New()
	_, _ = io.WriteString(h, prefix)
	for _, p := range parts {
		s := fmt.Sprint(p)
		_, _ = fmt.Fprintf(h, ":%d:%s", len(s), s)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Get returns the cached string value for key, or ("", false) if absent/error.
func (c *Cache) Get(ctx context.Context, key string) (string, bool) {
	v, err := c.rdb.Get(ctx, key).Result()
	if err != nil {
		return "", false
	}
	return v, true
}

// Set stores value under key with the given TTL.
func (c *Cache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return c.rdb.Set(ctx, key, value, ttl).Err()
}
