// Package ingest turns uploaded files into searchable chunks: it checks the
// file, extracts its text (PDF through PDFium in WebAssembly, TXT and MD
// directly), splits it into overlapping chunks, embeds them and writes them to
// Qdrant, keeping the documents table in step.
package ingest

import (
	"errors"
	"fmt"

	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

// Limits of one upload.
const (
	MaxFileBytes = 10 << 20 // 10 MiB
	// DefaultMaxChunksPerDoc limits one document unless NewService gets
	// another limit (DOCUMENT_MAX_CHUNKS). At the Gemini Free Tier's 100
	// embedded texts per minute, 250 chunks took about 100 s, inside
	// UploadTimeout; 926 did not finish (measured 2026-12-21).
	DefaultMaxChunksPerDoc = 250
	MaxChunksPerUser       = 5000
	ChunkSize              = 1000 // characters (runes)
	ChunkOverlap           = 200
	maxFilenameRunes       = 255
)

// textBudget stops extraction early: a text longer than this cannot fit in
// maxChunks chunks of at most ChunkSize runes, so there is no point reading
// the rest. Twice the bare minimum, so whitespace the chunker drops never
// rejects a document that would fit.
func textBudget(maxChunks int) int { return 2 * maxChunks * ChunkSize }

// Errors an upload or a delete can end with. The HTTP layer maps them to
// status codes; the messages are written for the user.
var (
	ErrUnsupportedType  = errors.New("unsupported file type: upload a PDF, TXT or MD file")
	ErrEmptyFile        = errors.New("the file is empty")
	ErrInvalidText      = errors.New("the text file is not valid UTF-8")
	ErrNoText           = errors.New("no text could be extracted from the file (scanned PDFs are not supported)")
	ErrUnreadablePDF    = errors.New("the PDF could not be read")
	ErrTooManyChunks    = errors.New("the document is too long")
	ErrQuotaExceeded    = fmt.Errorf("the document would take you over your quota of %d chunks", MaxChunksPerUser)
	ErrUploadInProgress = errors.New("another upload of yours is still being processed")
	ErrNotFound         = errors.New("document not found")
	ErrLegacy           = errors.New("documents uploaded by the previous version cannot be deleted")
	ErrUpstream         = errors.New("the embedding service or the vector store failed")
)

// DuplicateError: the user already has a document with the same content.
type DuplicateError struct {
	Existing models.Document
}

func (e *DuplicateError) Error() string { return "this file has already been uploaded" }

// TooManyChunksError: the document needs more chunks than one upload allows.
// errors.Is(err, ErrTooManyChunks) holds for it.
type TooManyChunksError struct {
	Limit int
}

func (e *TooManyChunksError) Error() string {
	return fmt.Sprintf("the document is too long: it would take more than %d chunks of up to %d characters", e.Limit, ChunkSize)
}

func (e *TooManyChunksError) Is(target error) bool { return target == ErrTooManyChunks }
