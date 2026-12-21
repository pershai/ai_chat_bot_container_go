package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// Point is one chunk as stored in Qdrant.
type Point struct {
	ID      string         `json:"id"`
	Vector  []float32      `json:"vector"`
	Payload map[string]any `json:"payload"`
}

// Points writes chunks to the Qdrant collection over the REST API. Reading
// stays in internal/rag; the payload written here is the one its search
// reads: {"page_content", "metadata": {"user_id" (a JSON integer), ...}}.
type Points struct {
	baseURL    string
	apiKey     string
	collection string
	http       *http.Client
	batchSize  int // points per upsert request
}

// NewPoints returns a writer for the collection.
func NewPoints(baseURL, apiKey, collection string) *Points {
	return &Points{
		baseURL:    baseURL,
		apiKey:     apiKey,
		collection: collection,
		http:       &http.Client{Timeout: 30 * time.Second},
		// 64 points of 3072 floats are about 2.5 MB of JSON per request.
		batchSize: 64,
	}
}

// pointNamespace seeds the point ids, so they stay the same across releases.
var pointNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://github.com/pershai/ai_chat_bot_container_go/document-chunk"))

// pointID is the id of a document's chunk: a UUIDv5 of the document id and
// the chunk index. Upserting a chunk again overwrites it instead of adding a
// copy.
func pointID(documentID int64, chunkIndex int) string {
	return uuid.NewSHA1(pointNamespace, fmt.Appendf(nil, "%d/%d", documentID, chunkIndex)).String()
}

// EnsureIndexes creates the payload indexes on metadata.user_id (every search
// filters on it) and metadata.document_id (deletes filter on it). Creating an
// index that exists is accepted by Qdrant, so this runs at every start.
func (p *Points) EnsureIndexes(ctx context.Context) error {
	for _, field := range []string{"metadata.user_id", "metadata.document_id"} {
		body := map[string]any{"field_name": field, "field_schema": "integer"}
		if err := p.call(ctx, http.MethodPut, "/collections/"+p.collection+"/index?wait=true", body); err != nil {
			return fmt.Errorf("create index on %s: %w", field, err)
		}
	}
	return nil
}

// Upsert writes the points in batches and waits until Qdrant has applied
// each batch.
func (p *Points) Upsert(ctx context.Context, points []Point) error {
	for start := 0; start < len(points); start += p.batchSize {
		end := min(start+p.batchSize, len(points))
		body := map[string]any{"points": points[start:end]}
		if err := p.call(ctx, http.MethodPut, "/collections/"+p.collection+"/points?wait=true", body); err != nil {
			return fmt.Errorf("upsert points %d-%d of %d: %w", start+1, end, len(points), err)
		}
	}
	return nil
}

// DeleteDocument removes every chunk of the user's document. Deleting chunks
// that are already gone is not an error.
func (p *Points) DeleteDocument(ctx context.Context, userID, documentID int64) error {
	body := map[string]any{"filter": map[string]any{"must": []map[string]any{
		{"key": "metadata.user_id", "match": map[string]any{"value": userID}},
		{"key": "metadata.document_id", "match": map[string]any{"value": documentID}},
	}}}
	if err := p.call(ctx, http.MethodPost, "/collections/"+p.collection+"/points/delete?wait=true", body); err != nil {
		return fmt.Errorf("delete chunks of document %d: %w", documentID, err)
	}
	return nil
}

func (p *Points) call(ctx context.Context, method, path string, body any) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, bytes.NewReader(buf))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("api-key", p.apiKey)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return fmt.Errorf("qdrant %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("qdrant %s %s: status %d: %s", method, path, resp.StatusCode, msg)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
