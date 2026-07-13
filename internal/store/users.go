package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("not found")

// CreateUser inserts a new user and returns it with its assigned ID.
func (s *Store) CreateUser(ctx context.Context, username, hashedPassword string) (*models.User, error) {
	const q = `INSERT INTO users (username, hashed_password) VALUES ($1, $2) RETURNING id`
	u := &models.User{Username: username, HashedPassword: hashedPassword}
	if err := s.pool.QueryRow(ctx, q, username, hashedPassword).Scan(&u.ID); err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	return u, nil
}

// GetUserByUsername looks up a user by username. Returns ErrNotFound if absent.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*models.User, error) {
	const q = `SELECT id, username, hashed_password FROM users WHERE username = $1`
	u := &models.User{}
	err := s.pool.QueryRow(ctx, q, username).Scan(&u.ID, &u.Username, &u.HashedPassword)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user by username: %w", err)
	}
	return u, nil
}
