package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/ingest"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

const (
	// maxConcurrentUploads caps uploads in flight across the service.
	maxConcurrentUploads = 4
	// multipartOverhead is the room for boundaries and part headers on top of
	// the file itself.
	multipartOverhead = 64 << 10
	// uploadWriteGrace keeps the connection writable a little past the upload
	// deadline, so a timed-out upload still gets its 504.
	uploadWriteGrace = 15 * time.Second
	// retryAfterSeconds is what a 429 tells the client to wait.
	retryAfterSeconds = "30"
)

// Documents is the upload service behind /documents. *ingest.Service satisfies it.
type Documents interface {
	Upload(ctx context.Context, u ingest.Upload) (*models.Document, error)
	List(ctx context.Context, userID int64) ([]models.Document, error)
	Delete(ctx context.Context, userID, id int64) error
}

var _ Documents = (*ingest.Service)(nil)

var (
	errNotMultipart = errors.New("send the file as multipart/form-data in a part named \"file\"")
	errFormShape    = errors.New("the form must have exactly one part: \"file\", carrying the file")
	errFileTooLarge = fmt.Errorf("the file is larger than %d MB", ingest.MaxFileBytes>>20)
)

// handleUploadDocument takes one file as multipart/form-data, part "file".
// The upload gets its own deadline, longer than the server-wide read and
// write timeouts, which suit chat requests.
func (api *API) handleUploadDocument(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if api.docs == nil {
		writeError(w, http.StatusServiceUnavailable, "document upload is not available")
		return
	}

	select {
	case api.uploadSlots <- struct{}{}:
		defer func() { <-api.uploadSlots }()
	default:
		w.Header().Set("Retry-After", retryAfterSeconds)
		writeError(w, http.StatusTooManyRequests, "too many uploads in progress; try again shortly")
		return
	}

	start := time.Now()
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(start.Add(ingest.UploadTimeout)); err != nil {
		api.log.Debug("upload: read deadline not set", "error", err)
	}
	if err := rc.SetWriteDeadline(start.Add(ingest.UploadTimeout + uploadWriteGrace)); err != nil {
		api.log.Debug("upload: write deadline not set", "error", err)
	}
	ctx, cancel := context.WithTimeout(r.Context(), ingest.UploadTimeout)
	defer cancel()

	r.Body = http.MaxBytesReader(w, r.Body, ingest.MaxFileBytes+multipartOverhead)
	filename, data, err := readUploadFile(r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge), errors.Is(err, errFileTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, errFileTooLarge.Error())
		case errors.Is(err, errNotMultipart), errors.Is(err, errFormShape):
			writeError(w, http.StatusBadRequest, rootMessage(err, errNotMultipart, errFormShape))
		default:
			writeError(w, http.StatusBadRequest, "could not read the upload")
		}
		return
	}

	doc, err := api.docs.Upload(ctx, ingest.Upload{UserID: userID, Filename: filename, Data: data})
	if err != nil {
		api.writeDocumentError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, doc)
}

// readUploadFile reads the single "file" part of a multipart form, at most
// ingest.MaxFileBytes of it. Anything else in the form is rejected.
func readUploadFile(r *http.Request) (string, []byte, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errNotMultipart, err)
	}
	part, err := mr.NextPart()
	if err != nil {
		return "", nil, formError(err)
	}
	if part.FormName() != "file" || part.FileName() == "" {
		return "", nil, errFormShape
	}
	data, err := io.ReadAll(io.LimitReader(part, ingest.MaxFileBytes+1))
	if err != nil {
		return "", nil, formError(err)
	}
	if len(data) > ingest.MaxFileBytes {
		return "", nil, errFileTooLarge
	}
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		if err != nil {
			return "", nil, formError(err)
		}
		return "", nil, errFormShape
	}
	return part.FileName(), data, nil
}

// formError keeps a body-size error recognisable and calls anything else a
// malformed form.
func formError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return err
	}
	return fmt.Errorf("%w: %w", errFormShape, err)
}

func (api *API) handleListDocuments(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if api.docs == nil {
		writeError(w, http.StatusServiceUnavailable, "documents are not available")
		return
	}
	docs, err := api.docs.List(r.Context(), userID)
	if err != nil {
		api.writeDocumentError(w, err)
		return
	}
	if docs == nil {
		docs = []models.Document{}
	}
	writeJSON(w, http.StatusOK, docs)
}

func (api *API) handleDeleteDocument(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if api.docs == nil {
		writeError(w, http.StatusServiceUnavailable, "documents are not available")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid document id")
		return
	}
	if err := api.docs.Delete(r.Context(), userID, id); err != nil {
		api.writeDocumentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// userErrors are the upload and delete failures the user can act on, with
// their status. The body carries the sentinel's own message, never the
// wrapped details.
var userErrors = []struct {
	err    error
	status int
}{
	{ingest.ErrUnsupportedType, http.StatusUnsupportedMediaType},
	{ingest.ErrEmptyFile, http.StatusUnprocessableEntity},
	{ingest.ErrInvalidText, http.StatusUnprocessableEntity},
	{ingest.ErrNoText, http.StatusUnprocessableEntity},
	{ingest.ErrUnreadablePDF, http.StatusUnprocessableEntity},
	{ingest.ErrTooManyChunks, http.StatusUnprocessableEntity},
	{ingest.ErrQuotaExceeded, http.StatusUnprocessableEntity},
	{ingest.ErrUploadInProgress, http.StatusTooManyRequests},
	{ingest.ErrNotFound, http.StatusNotFound},
	{ingest.ErrLegacy, http.StatusConflict},
}

func (api *API) writeDocumentError(w http.ResponseWriter, err error) {
	if dup, ok := errors.AsType[*ingest.DuplicateError](err); ok {
		writeJSON(w, http.StatusConflict, map[string]any{"detail": dup.Error(), "document": dup.Existing})
		return
	}
	// Its message names the configured limit; the sentinel's does not.
	if tooMany, ok := errors.AsType[*ingest.TooManyChunksError](err); ok {
		writeError(w, http.StatusUnprocessableEntity, tooMany.Error())
		return
	}
	for _, ue := range userErrors {
		if errors.Is(err, ue.err) {
			if ue.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", retryAfterSeconds)
			}
			writeError(w, ue.status, ue.err.Error())
			return
		}
	}
	switch {
	case errors.Is(err, ingest.ErrUpstream):
		api.log.Error("documents: dependency failed", "error", err)
		writeError(w, http.StatusBadGateway, "the embedding service or the vector store failed; try again")
	case errors.Is(err, context.DeadlineExceeded):
		api.log.Warn("documents: deadline exceeded", "error", err)
		writeError(w, http.StatusGatewayTimeout, "the upload took too long")
	case errors.Is(err, context.Canceled):
		api.log.Info("documents: request cancelled", "error", err)
		writeError(w, http.StatusServiceUnavailable, "the request was cancelled")
	default:
		api.log.Error("documents: request failed", "error", err)
		writeError(w, http.StatusInternalServerError, "could not process the request")
	}
}

// rootMessage returns the message of the first of the given errors that err
// wraps.
func rootMessage(err error, candidates ...error) string {
	for _, c := range candidates {
		if errors.Is(err, c) {
			return c.Error()
		}
	}
	return err.Error()
}
