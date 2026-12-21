package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

var (
	// ErrUploadInProgress: the user already has a document being indexed.
	ErrUploadInProgress = errors.New("another upload is in progress")
	// ErrQuotaExceeded: the new chunks would take the user over the chunk quota.
	ErrQuotaExceeded = errors.New("chunk quota exceeded")
)

// DuplicateError: the user already has a document with the same content.
type DuplicateError struct {
	Existing models.Document
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("document already uploaded as id %d", e.Existing.ID)
}

// NewDocument is what ReserveDocument needs to insert a row.
type NewDocument struct {
	UserID      int64
	Filename    string
	FileType    string
	ContentHash string
	SizeBytes   int64
	ChunkCount  int
}

// documentColumns are read by scanDocument, in this order. A NULL content
// hash marks a legacy row.
const documentColumns = `id, filename, user_id, COALESCE(file_type, ''), COALESCE(chunk_count, 0),
	upload_date, content_hash IS NULL, status, COALESCE(content_hash, ''), COALESCE(size_bytes, 0)`

func scanDocument(row pgx.Row) (*models.Document, error) {
	d := &models.Document{}
	err := row.Scan(&d.ID, &d.Filename, &d.UserID, &d.FileType, &d.ChunkCount,
		&d.UploadDate, &d.Legacy, &d.Status, &d.ContentHash, &d.SizeBytes)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// ReserveDocument inserts an 'indexing' row for an upload, after checking in
// one transaction that the user has no upload in progress, no live document
// with the same content (*DuplicateError) and room for the new chunks under
// maxUserChunks, counting indexing and ready rows (ErrQuotaExceeded). The
// user row is locked for the duration, so concurrent reservations of one user
// run one after another. Returns ErrNotFound if the user does not exist.
func (s *Store) ReserveDocument(ctx context.Context, d NewDocument, maxUserChunks int) (*models.Document, error) {
	var doc *models.Document
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, d.UserID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock user: %w", err)
		}

		var busy bool
		err = tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM documents WHERE user_id = $1 AND status = 'indexing')`,
			d.UserID).Scan(&busy)
		if err != nil {
			return fmt.Errorf("check uploads in progress: %w", err)
		}
		if busy {
			return ErrUploadInProgress
		}

		existing, err := scanDocument(tx.QueryRow(ctx,
			`SELECT `+documentColumns+` FROM documents
			 WHERE user_id = $1 AND content_hash = $2 AND status <> 'failed' LIMIT 1`,
			d.UserID, d.ContentHash))
		switch {
		case err == nil:
			return &DuplicateError{Existing: *existing}
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("check duplicate: %w", err)
		}

		var used int
		err = tx.QueryRow(ctx,
			`SELECT COALESCE(sum(chunk_count), 0) FROM documents
			 WHERE user_id = $1 AND status IN ('indexing', 'ready')`,
			d.UserID).Scan(&used)
		if err != nil {
			return fmt.Errorf("sum chunks: %w", err)
		}
		if used+d.ChunkCount > maxUserChunks {
			return ErrQuotaExceeded
		}

		doc, err = scanDocument(tx.QueryRow(ctx,
			`INSERT INTO documents (filename, user_id, file_type, chunk_count, status, content_hash, size_bytes)
			 VALUES ($1, $2, $3, $4, 'indexing', $5, $6)
			 RETURNING `+documentColumns,
			d.Filename, d.UserID, d.FileType, d.ChunkCount, d.ContentHash, d.SizeBytes))
		if err != nil {
			return fmt.Errorf("insert document: %w", err)
		}
		return nil
	})
	if err == nil {
		return doc, nil
	}
	// The user lock makes this unreachable for one user; the unique index is
	// the last line of defence and still answers as a duplicate.
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		existing, lookupErr := scanDocument(s.pool.QueryRow(ctx,
			`SELECT `+documentColumns+` FROM documents
			 WHERE user_id = $1 AND content_hash = $2 AND status <> 'failed' LIMIT 1`,
			d.UserID, d.ContentHash))
		if lookupErr == nil {
			return nil, &DuplicateError{Existing: *existing}
		}
	}
	return nil, err
}

// MarkDocumentReady flips an 'indexing' row to 'ready' and increments the
// owner's docs_version in the same transaction. Returns ErrNotFound if the row
// is not 'indexing' any more (the sweep failed it, or it is gone).
func (s *Store) MarkDocumentReady(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var userID int64
		err := tx.QueryRow(ctx,
			`UPDATE documents SET status = 'ready' WHERE id = $1 AND status = 'indexing' RETURNING user_id`,
			id).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("mark document ready: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET docs_version = docs_version + 1 WHERE id = $1`, userID); err != nil {
			return fmt.Errorf("bump docs version: %w", err)
		}
		return nil
	})
}

// MarkDocumentFailed flips an 'indexing' row to 'failed' and reports whether it
// did. A row in any other state is left alone: a ready row keeps its chunks.
func (s *Store) MarkDocumentFailed(ctx context.Context, id int64) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE documents SET status = 'failed' WHERE id = $1 AND status = 'indexing'`, id)
	if err != nil {
		return false, fmt.Errorf("mark document failed: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// GetReadyDocument returns a ready document of the user, else ErrNotFound:
// someone else's, missing and unfinished documents look the same.
func (s *Store) GetReadyDocument(ctx context.Context, id, userID int64) (*models.Document, error) {
	d, err := scanDocument(s.pool.QueryRow(ctx,
		`SELECT `+documentColumns+` FROM documents WHERE id = $1 AND user_id = $2 AND status = 'ready'`,
		id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get document: %w", err)
	}
	return d, nil
}

// DeleteDocument removes a ready document of the user and increments the
// user's docs_version in the same transaction. Returns ErrNotFound if no such
// row was deleted.
func (s *Store) DeleteDocument(ctx context.Context, id, userID int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`DELETE FROM documents WHERE id = $1 AND user_id = $2 AND status = 'ready'`, id, userID)
		if err != nil {
			return fmt.Errorf("delete document: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET docs_version = docs_version + 1 WHERE id = $1`, userID); err != nil {
			return fmt.Errorf("bump docs version: %w", err)
		}
		return nil
	})
}

// DeleteFailedDocument removes a 'failed' row once its chunks are gone. Any
// other row is left alone, so a call that comes late changes nothing.
func (s *Store) DeleteFailedDocument(ctx context.Context, id int64) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM documents WHERE id = $1 AND status = 'failed'`, id); err != nil {
		return fmt.Errorf("delete failed document: %w", err)
	}
	return nil
}

// ListDocuments returns the user's ready documents, newest first. Never nil.
func (s *Store) ListDocuments(ctx context.Context, userID int64) ([]models.Document, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+documentColumns+` FROM documents
		 WHERE user_id = $1 AND status = 'ready' ORDER BY upload_date DESC, id DESC`,
		userID)
	if err != nil {
		return nil, fmt.Errorf("list documents: %w", err)
	}
	defer rows.Close()

	out := []models.Document{}
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, fmt.Errorf("scan document: %w", err)
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// DocumentStats returns how many ready documents the user has and the user's
// docs_version. Returns ErrNotFound for an unknown user.
func (s *Store) DocumentStats(ctx context.Context, userID int64) (count int, version int64, err error) {
	err = s.pool.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM documents d WHERE d.user_id = u.id AND d.status = 'ready'), u.docs_version
		 FROM users u WHERE u.id = $1`,
		userID).Scan(&count, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, ErrNotFound
	}
	if err != nil {
		return 0, 0, fmt.Errorf("document stats: %w", err)
	}
	return count, version, nil
}

// FailStaleUploads marks 'indexing' rows older than olderThan as 'failed': no
// upload runs that long, so their uploads died with a process. Returns how many
// rows it changed.
func (s *Store) FailStaleUploads(ctx context.Context, olderThan time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE documents SET status = 'failed'
		 WHERE status = 'indexing' AND upload_date < now() - make_interval(secs => $1)`,
		olderThan.Seconds())
	if err != nil {
		return 0, fmt.Errorf("fail stale uploads: %w", err)
	}
	return tag.RowsAffected(), nil
}

// FailedDocuments returns up to limit 'failed' rows, oldest first, for the
// sweep to remove their chunks and then the rows.
func (s *Store) FailedDocuments(ctx context.Context, limit int) ([]models.Document, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+documentColumns+` FROM documents
		 WHERE status = 'failed' ORDER BY upload_date, id LIMIT $1`,
		limit)
	if err != nil {
		return nil, fmt.Errorf("list failed documents: %w", err)
	}
	defer rows.Close()

	var out []models.Document
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, fmt.Errorf("scan document: %w", err)
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}
