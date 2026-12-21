package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

// UploadTimeout bounds one upload, from reading the file to the answer.
const UploadTimeout = 3 * time.Minute

const (
	// rollbackTimeout bounds the cleanup of a failed upload, which runs even
	// when the client has gone.
	rollbackTimeout = 30 * time.Second
	// staleAfter: an 'indexing' row older than this belongs to an upload that
	// died with its process. Longer than UploadTimeout, so a running upload is
	// never taken for a dead one.
	staleAfter = UploadTimeout + time.Minute
	// sweepBatch is how many failed rows one sweep handles.
	sweepBatch = 100
)

// Store is the persistence the uploads need. *store.Store satisfies it.
type Store interface {
	ReserveDocument(ctx context.Context, d store.NewDocument, maxUserChunks int) (*models.Document, error)
	MarkDocumentReady(ctx context.Context, id int64) error
	MarkDocumentFailed(ctx context.Context, id int64) (bool, error)
	DeleteFailedDocument(ctx context.Context, id int64) error
	GetReadyDocument(ctx context.Context, id, userID int64) (*models.Document, error)
	DeleteDocument(ctx context.Context, id, userID int64) error
	ListDocuments(ctx context.Context, userID int64) ([]models.Document, error)
	FailStaleUploads(ctx context.Context, olderThan time.Duration) (int64, error)
	FailedDocuments(ctx context.Context, limit int) ([]models.Document, error)
}

// Embedder turns chunk texts into vectors. *embeddings.Client satisfies it.
type Embedder interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
}

// VectorStore holds the chunks. *Points satisfies it.
type VectorStore interface {
	Upsert(ctx context.Context, points []Point) error
	DeleteDocument(ctx context.Context, userID, documentID int64) error
}

var (
	_ Store        = (*store.Store)(nil)
	_ VectorStore  = (*Points)(nil)
	_ PDFExtractor = (*PDFium)(nil)
)

// Upload is one file to ingest.
type Upload struct {
	UserID   int64
	Filename string
	Data     []byte
}

// Service runs uploads, deletes and the cleanup of failed uploads.
type Service struct {
	store    Store
	embedder Embedder
	vectors  VectorStore
	pdf      PDFExtractor
	log      *slog.Logger
	// maxChunks limits one document; see NewService.
	maxChunks int
}

// NewService wires the upload pipeline. maxChunksPerDoc limits the chunks of
// one document: 0 or less means DefaultMaxChunksPerDoc, and more than
// MaxChunksPerUser is cut to it, since no document can outgrow the user's quota.
func NewService(st Store, e Embedder, v VectorStore, pdf PDFExtractor, maxChunksPerDoc int, log *slog.Logger) *Service {
	if maxChunksPerDoc <= 0 {
		maxChunksPerDoc = DefaultMaxChunksPerDoc
	}
	return &Service{store: st, embedder: e, vectors: v, pdf: pdf, log: log,
		maxChunks: min(maxChunksPerDoc, MaxChunksPerUser)}
}

// MaxChunksPerDocument returns the chunk limit of one document in effect.
func (s *Service) MaxChunksPerDocument() int { return s.maxChunks }

// Upload checks, extracts, chunks, embeds and stores one file, and returns
// the ready document. Every check that can reject the file runs before the
// first embedding call. The row is reserved as 'indexing' before any chunk
// is written and turns 'ready' only after all of them are; on any failure
// after the reservation the upload is rolled back (see rollback).
func (s *Service) Upload(ctx context.Context, u Upload) (doc *models.Document, err error) {
	ctx, cancel := context.WithTimeout(ctx, UploadTimeout)
	defer cancel()

	start := time.Now()
	chunkCount := 0
	defer func() {
		attrs := []any{"user_id", u.UserID, "size_bytes", len(u.Data), "chunks", chunkCount,
			"duration_ms", time.Since(start).Milliseconds()}
		if doc != nil {
			attrs = append(attrs, "document_id", doc.ID)
		}
		if err != nil {
			s.log.Warn("document upload failed", append(attrs, "error", err)...)
			return
		}
		s.log.Info("document uploaded", attrs...)
	}()

	filename := CleanFilename(u.Filename)
	typ, err := detectType(filename, u.Data)
	if err != nil {
		return nil, err
	}
	pages, err := extractPages(ctx, typ, u.Data, s.pdf, textBudget(s.maxChunks))
	if errors.Is(err, ErrTooManyChunks) {
		return nil, &TooManyChunksError{Limit: s.maxChunks}
	}
	if err != nil {
		return nil, err
	}
	chunks := splitPages(pages, ChunkSize, ChunkOverlap)
	chunkCount = len(chunks)
	switch {
	case len(chunks) == 0:
		return nil, ErrNoText
	case len(chunks) > s.maxChunks:
		return nil, &TooManyChunksError{Limit: s.maxChunks}
	}

	sum := sha256.Sum256(u.Data)
	reserved, err := s.store.ReserveDocument(ctx, store.NewDocument{
		UserID: u.UserID, Filename: filename, FileType: typ,
		ContentHash: hex.EncodeToString(sum[:]), SizeBytes: int64(len(u.Data)), ChunkCount: len(chunks),
	}, MaxChunksPerUser)
	if err != nil {
		return nil, reserveError(err)
	}

	if err := s.index(ctx, reserved, chunks); err != nil {
		s.rollback(ctx, reserved)
		return nil, err
	}
	reserved.Status = models.DocumentReady
	return reserved, nil
}

// index embeds and writes the chunks, then marks the document ready.
func (s *Service) index(ctx context.Context, doc *models.Document, chunks []Chunk) error {
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.Text
	}
	vectors, err := s.embedder.EmbedDocuments(ctx, texts)
	if err != nil {
		return dependencyError(ctx, "embed chunks", err)
	}
	if len(vectors) != len(chunks) {
		return fmt.Errorf("%w: %d vectors for %d chunks", ErrUpstream, len(vectors), len(chunks))
	}

	points := make([]Point, len(chunks))
	for i, c := range chunks {
		points[i] = Point{ID: pointID(doc.ID, c.Index), Vector: vectors[i], Payload: payload(doc, c)}
	}
	if err := s.vectors.Upsert(ctx, points); err != nil {
		return dependencyError(ctx, "store chunks", err)
	}

	if err := s.store.MarkDocumentReady(ctx, doc.ID); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("mark document ready: %w", ctx.Err())
		}
		return fmt.Errorf("mark document ready: %w", err)
	}
	return nil
}

// payload is what the search reads back: page_content and metadata, with
// user_id as a JSON integer (the search filter matches on it) and the page
// only for files that have pages.
func payload(doc *models.Document, c Chunk) map[string]any {
	meta := map[string]any{
		"user_id":     doc.UserID,
		"document_id": doc.ID,
		"filename":    doc.Filename,
		"file_type":   doc.FileType,
		"chunk_index": c.Index,
		"upload_date": doc.UploadDate.UTC().Format(time.RFC3339),
	}
	if c.Page > 0 {
		meta["page"] = c.Page
	}
	return map[string]any{"page_content": c.Text, "metadata": meta}
}

// rollback undoes a failed upload, on a context of its own so that it also
// runs when the client has gone. It marks the row 'failed' first and deletes
// the chunks only if that changed the row: when marking it ready timed out
// but committed, the row is 'ready' and must keep its chunks. Whatever is
// left unfinished here, the sweep finishes.
func (s *Service) rollback(ctx context.Context, doc *models.Document) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()

	changed, err := s.store.MarkDocumentFailed(ctx, doc.ID)
	if err != nil {
		s.log.Error("rollback: mark document failed", "document_id", doc.ID, "error", err)
		return
	}
	if !changed {
		return
	}
	s.removeFailed(ctx, doc)
}

// removeFailed deletes the chunks of a 'failed' row, then the row.
func (s *Service) removeFailed(ctx context.Context, doc *models.Document) {
	if err := s.vectors.DeleteDocument(ctx, doc.UserID, doc.ID); err != nil {
		s.log.Error("remove failed upload: delete chunks", "document_id", doc.ID, "error", err)
		return
	}
	if err := s.store.DeleteFailedDocument(ctx, doc.ID); err != nil {
		s.log.Error("remove failed upload: delete row", "document_id", doc.ID, "error", err)
	}
}

// List returns the user's ready documents, newest first.
func (s *Service) List(ctx context.Context, userID int64) ([]models.Document, error) {
	return s.store.ListDocuments(ctx, userID)
}

// Delete removes a ready document of the user: its chunks first, then the
// row. If the chunks cannot be deleted the row stays, so the call can be
// repeated. Someone else's document and a missing one are both ErrNotFound;
// a legacy document is ErrLegacy, since its chunks cannot be found by id.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	doc, err := s.store.GetReadyDocument(ctx, id, userID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if doc.Legacy {
		return ErrLegacy
	}
	if err := s.vectors.DeleteDocument(ctx, userID, id); err != nil {
		return dependencyError(ctx, "delete chunks", err)
	}
	if err := s.store.DeleteDocument(ctx, id, userID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound // deleted concurrently
		}
		return err
	}
	s.log.Info("document deleted", "user_id", userID, "document_id", id)
	return nil
}

// Sweep finishes uploads that did not: 'indexing' rows older than staleAfter
// become 'failed', and every 'failed' row loses its chunks and then the row.
// A row whose chunks cannot be deleted stays for the next sweep.
func (s *Service) Sweep(ctx context.Context) error {
	n, err := s.store.FailStaleUploads(ctx, staleAfter)
	if err != nil {
		return err
	}
	if n > 0 {
		s.log.Warn("sweep: abandoned uploads marked failed", "count", n)
	}
	failed, err := s.store.FailedDocuments(ctx, sweepBatch)
	if err != nil {
		return err
	}
	for i := range failed {
		s.removeFailed(ctx, &failed[i])
	}
	return nil
}

// RunSweeper sweeps now and then every interval until ctx ends. A failing or
// panicking sweep is logged and the next one runs on schedule.
func (s *Service) RunSweeper(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.sweepOnce(ctx, interval)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) sweepOnce(ctx context.Context, budget time.Duration) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("sweep panicked", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
		s.log.Error("sweep failed", "error", err)
	}
}

// reserveError maps the store's reservation errors to the package's own.
func reserveError(err error) error {
	if dup, ok := errors.AsType[*store.DuplicateError](err); ok {
		return &DuplicateError{Existing: dup.Existing}
	}
	switch {
	case errors.Is(err, store.ErrUploadInProgress):
		return ErrUploadInProgress
	case errors.Is(err, store.ErrQuotaExceeded):
		return ErrQuotaExceeded
	}
	return fmt.Errorf("reserve document: %w", err)
}

// dependencyError tells a dependency failure (ErrUpstream) from the upload's
// own deadline or cancellation, which the caller maps differently.
func dependencyError(ctx context.Context, op string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", op, ctx.Err())
	}
	return fmt.Errorf("%w: %s: %w", ErrUpstream, op, err)
}
