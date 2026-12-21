// Package store is the PostgreSQL persistence layer (pgx connection pool).
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store owns a pgx connection pool and exposes typed query methods.
type Store struct {
	pool *pgxpool.Pool
}

// New opens a connection pool to the given DATABASE_URL and verifies it.
func New(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.MaxConns = 30
	cfg.MinConns = 2
	cfg.MaxConnLifetime = time.Hour

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	return &Store{pool: pool}, nil
}

// Ping reports whether the database answers. /readyz calls it.
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// Close releases all pooled connections.
func (s *Store) Close() {
	s.pool.Close()
}

// Migrate creates the schema if it does not yet exist. It is idempotent.
func (s *Store) Migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
    id              BIGSERIAL PRIMARY KEY,
    username        TEXT NOT NULL UNIQUE,
    hashed_password TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_users_username ON users (username);
-- Usernames are unique regardless of letter case; lookups use lower(username).
-- Fails if rows already differ only in case: resolve those before deploying.
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_lower ON users (lower(username));

CREATE TABLE IF NOT EXISTS conversations (
    id         BIGSERIAL PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_conversations_user_id ON conversations (user_id);

CREATE TABLE IF NOT EXISTS messages (
    id              BIGSERIAL PRIMARY KEY,
    conversation_id BIGINT NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
    role            TEXT NOT NULL,
    content         TEXT NOT NULL,
    timestamp       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_messages_conversation_id ON messages (conversation_id);

CREATE TABLE IF NOT EXISTS documents (
    id          BIGSERIAL PRIMARY KEY,
    filename    TEXT NOT NULL,
    user_id     BIGINT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    file_type   TEXT,
    chunk_count INTEGER,
    upload_date TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_documents_user_id ON documents (user_id);

-- Document upload. Rows that exist before this point (written by the Python
-- version) become 'ready' through the default and keep content_hash NULL,
-- which marks them legacy: their chunks carry no document id.
ALTER TABLE documents ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'ready'
    CHECK (status IN ('indexing', 'ready', 'failed'));
ALTER TABLE documents ADD COLUMN IF NOT EXISTS content_hash TEXT;
ALTER TABLE documents ADD COLUMN IF NOT EXISTS size_bytes BIGINT;
-- One live copy of the same content per user; a failed upload does not block
-- a retry. NULL hashes (legacy rows) never conflict.
CREATE UNIQUE INDEX IF NOT EXISTS idx_documents_user_hash
    ON documents (user_id, content_hash) WHERE status <> 'failed';
-- The sweep looks for indexing and failed rows only.
CREATE INDEX IF NOT EXISTS idx_documents_status_date
    ON documents (status, upload_date) WHERE status <> 'ready';
-- Incremented whenever the user's set of ready documents changes; part of
-- the chat cache key, so a cached answer never outlives an upload or delete.
ALTER TABLE users ADD COLUMN IF NOT EXISTS docs_version BIGINT NOT NULL DEFAULT 0;
`
	if _, err := s.pool.Exec(ctx, schema); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	return nil
}
