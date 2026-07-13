package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

// CreateConversation inserts a new conversation for the user.
func (s *Store) CreateConversation(ctx context.Context, userID int64, title string) (*models.Conversation, error) {
	const q = `INSERT INTO conversations (user_id, title) VALUES ($1, $2)
	           RETURNING id, user_id, title, created_at, updated_at`
	c := &models.Conversation{}
	err := s.pool.QueryRow(ctx, q, userID, title).
		Scan(&c.ID, &c.UserID, &c.Title, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("create conversation: %w", err)
	}
	return c, nil
}

// ListConversations returns a user's conversations, newest first.
func (s *Store) ListConversations(ctx context.Context, userID int64, offset, limit int) ([]models.Conversation, error) {
	const q = `SELECT id, user_id, title, created_at, updated_at
	           FROM conversations WHERE user_id = $1
	           ORDER BY updated_at DESC OFFSET $2 LIMIT $3`
	rows, err := s.pool.Query(ctx, q, userID, offset, limit)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()

	var out []models.Conversation
	for rows.Next() {
		var c models.Conversation
		if err := rows.Scan(&c.ID, &c.UserID, &c.Title, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetConversation returns a conversation if it belongs to the user, else ErrNotFound.
func (s *Store) GetConversation(ctx context.Context, id, userID int64) (*models.Conversation, error) {
	const q = `SELECT id, user_id, title, created_at, updated_at
	           FROM conversations WHERE id = $1 AND user_id = $2`
	c := &models.Conversation{}
	err := s.pool.QueryRow(ctx, q, id, userID).
		Scan(&c.ID, &c.UserID, &c.Title, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get conversation: %w", err)
	}
	return c, nil
}

// DeleteConversation removes a conversation (and cascades messages) if owned by the user.
// Returns ErrNotFound if no row matched.
func (s *Store) DeleteConversation(ctx context.Context, id, userID int64) error {
	const q = `DELETE FROM conversations WHERE id = $1 AND user_id = $2`
	tag, err := s.pool.Exec(ctx, q, id, userID)
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AddMessage appends a message to a conversation and bumps its updated_at.
func (s *Store) AddMessage(ctx context.Context, conversationID int64, role, content string) (*models.Message, error) {
	const insert = `INSERT INTO messages (conversation_id, role, content) VALUES ($1, $2, $3)
	                RETURNING id, conversation_id, role, content, timestamp`
	m := &models.Message{}
	err := s.pool.QueryRow(ctx, insert, conversationID, role, content).
		Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.Timestamp)
	if err != nil {
		return nil, fmt.Errorf("add message: %w", err)
	}

	const touch = `UPDATE conversations SET updated_at = now() WHERE id = $1`
	if _, err := s.pool.Exec(ctx, touch, conversationID); err != nil {
		return nil, fmt.Errorf("touch conversation: %w", err)
	}
	return m, nil
}

// GetMessages returns all messages of a conversation ordered by time ascending.
func (s *Store) GetMessages(ctx context.Context, conversationID int64) ([]models.Message, error) {
	const q = `SELECT id, conversation_id, role, content, timestamp
	           FROM messages WHERE conversation_id = $1 ORDER BY timestamp ASC`
	rows, err := s.pool.Query(ctx, q, conversationID)
	if err != nil {
		return nil, fmt.Errorf("get messages: %w", err)
	}
	defer rows.Close()

	var out []models.Message
	for rows.Next() {
		var m models.Message
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.Timestamp); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountDocuments returns how many documents a user has ingested.
func (s *Store) CountDocuments(ctx context.Context, userID int64) (int, error) {
	const q = `SELECT count(*) FROM documents WHERE user_id = $1`
	var n int
	if err := s.pool.QueryRow(ctx, q, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count documents: %w", err)
	}
	return n, nil
}
