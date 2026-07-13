// Package cache provides a small Redis-backed response cache. All operations
// are best-effort: cache failures are logged by callers, never fatal.
package cache

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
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

// Key builds a stable cache key from a prefix and arbitrary parts, hashed with
// md5 to keep keys a fixed length regardless of input.
func Key(prefix string, parts ...any) string {
	raw := prefix + ":"
	for _, p := range parts {
		raw += fmt.Sprint(p)
	}
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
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
