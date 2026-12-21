// Package models holds the core domain entities persisted in PostgreSQL.
package models

import "time"

// User is an authenticated account.
type User struct {
	ID             int64  `json:"id"`
	Username       string `json:"username"`
	HashedPassword string `json:"-"`
}

// Conversation groups a sequence of chat messages for a user.
type Conversation struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Message is a single turn in a conversation. Role is "user" or "assistant".
type Message struct {
	ID             int64     `json:"id"`
	ConversationID int64     `json:"conversation_id"`
	Role           string    `json:"role"`
	Content        string    `json:"content"`
	Timestamp      time.Time `json:"timestamp"`
}

// Document is metadata for an ingested file whose chunks live in the vector store.
type Document struct {
	ID         int64     `json:"id"`
	Filename   string    `json:"filename"`
	UserID     int64     `json:"user_id"`
	FileType   string    `json:"file_type"`
	ChunkCount int       `json:"chunk_count"`
	UploadDate time.Time `json:"upload_date"`
	// Legacy marks a document uploaded by the previous (Python) version: its
	// chunks carry no document id, so it can be searched but not deleted.
	Legacy bool `json:"legacy"`

	Status      string `json:"-"` // DocumentIndexing, DocumentReady or DocumentFailed
	ContentHash string `json:"-"` // hex sha256 of the file; empty for legacy rows
	SizeBytes   int64  `json:"-"`
}

// Document statuses. Only ready documents are listed, counted and searchable
// by design; indexing and failed rows belong to an upload in progress or to
// one being cleaned up.
const (
	DocumentIndexing = "indexing"
	DocumentReady    = "ready"
	DocumentFailed   = "failed"
)

// Message roles.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)
