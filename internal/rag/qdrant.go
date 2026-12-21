package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Qdrant is a minimal REST client for the vector database. We use the HTTP API
// rather than the gRPC client to keep the dependency footprint small.
type Qdrant struct {
	baseURL    string
	apiKey     string
	collection string
	http       *http.Client
}

// NewQdrant constructs a client for the given base URL and collection.
func NewQdrant(baseURL, apiKey, collection string) *Qdrant {
	return &Qdrant{
		baseURL:    baseURL,
		apiKey:     apiKey,
		collection: collection,
		http:       &http.Client{Timeout: 30 * time.Second},
	}
}

// Ping reports whether Qdrant answers and the collection exists, that is,
// whether RAG search can run. /readyz calls it.
func (q *Qdrant) Ping(ctx context.Context) error {
	resp, err := q.do(ctx, http.MethodGet, "/collections/"+q.collection, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return q.errFrom("get collection", resp)
	}
	return nil
}

// userFilter builds a Qdrant filter restricting results to one user's documents.
func userFilter(userID int64) map[string]any {
	return map[string]any{
		"must": []map[string]any{
			{"key": "metadata.user_id", "match": map[string]any{"value": userID}},
		},
	}
}

// EnsureCollection creates the collection with the given vector size if it does
// not already exist. Distance is cosine, matching typical embedding usage.
func (q *Qdrant) EnsureCollection(ctx context.Context, dim int) error {
	// Does it already exist?
	resp, err := q.do(ctx, http.MethodGet, "/collections/"+q.collection, nil)
	if err != nil {
		return err
	}
	exists := resp.StatusCode == http.StatusOK
	_ = resp.Body.Close()
	if exists {
		return nil
	}

	body := map[string]any{
		"vectors": map[string]any{"size": dim, "distance": "Cosine"},
	}
	resp, err = q.do(ctx, http.MethodPut, "/collections/"+q.collection, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return q.errFrom("create collection", resp)
	}
	return nil
}

// qdrantHit models a single search/scroll result point.
type qdrantHit struct {
	ID      json.RawMessage `json:"id"`
	Score   float64         `json:"score"`
	Payload map[string]any  `json:"payload"`
}

// Search performs vector similarity search restricted to userID.
func (q *Qdrant) Search(ctx context.Context, vector []float32, userID int64, k int) ([]SearchResult, error) {
	body := map[string]any{
		"vector":       vector,
		"limit":        k,
		"filter":       userFilter(userID),
		"with_payload": true,
	}
	resp, err := q.do(ctx, http.MethodPost, "/collections/"+q.collection+"/points/search", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, q.errFrom("search", resp)
	}

	var parsed struct {
		Result []qdrantHit `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode search response: %w", err)
	}

	results := make([]SearchResult, 0, len(parsed.Result))
	for i, hit := range parsed.Result {
		results = append(results, SearchResult{
			Document: docFromPoint(hit),
			Score:    hit.Score,
			Rank:     i + 1,
			Source:   "vector",
		})
	}
	return results, nil
}

// ScrollDocuments fetches all of a user's documents (used to build the BM25
// index), pageSize points per request. It follows next_page_offset until
// Qdrant reports the last page; an error on any page fails the whole scroll.
func (q *Qdrant) ScrollDocuments(ctx context.Context, userID int64, pageSize int) ([]Document, error) {
	var docs []Document
	var offset json.RawMessage
	for {
		page, next, err := q.scrollPage(ctx, userID, pageSize, offset)
		if err != nil {
			return nil, err
		}
		docs = append(docs, page...)
		if len(next) == 0 || string(next) == "null" {
			return docs, nil
		}
		offset = next
	}
}

// scrollPage fetches one page of a user's documents, starting at the point id
// offset (nil for the first page). It returns the documents and the
// next_page_offset Qdrant reports, which is null after the last page.
func (q *Qdrant) scrollPage(ctx context.Context, userID int64, pageSize int, offset json.RawMessage) ([]Document, json.RawMessage, error) {
	body := map[string]any{
		"filter":       userFilter(userID),
		"limit":        pageSize,
		"with_payload": true,
	}
	if offset != nil {
		body["offset"] = offset
	}
	resp, err := q.do(ctx, http.MethodPost, "/collections/"+q.collection+"/points/scroll", body)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, nil, q.errFrom("scroll", resp)
	}

	var parsed struct {
		Result struct {
			Points         []qdrantHit     `json:"points"`
			NextPageOffset json.RawMessage `json:"next_page_offset"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, nil, fmt.Errorf("decode scroll response: %w", err)
	}

	docs := make([]Document, 0, len(parsed.Result.Points))
	for _, p := range parsed.Result.Points {
		docs = append(docs, docFromPoint(p))
	}
	return docs, parsed.Result.NextPageOffset, nil
}

// docFromPoint extracts a Document from a Qdrant point: its id and payload.
func docFromPoint(p qdrantHit) Document {
	content, _ := p.Payload["page_content"].(string)
	meta, _ := p.Payload["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	return Document{ID: pointID(p.ID), Content: content, Metadata: meta}
}

// pointID renders a Qdrant point id, an unsigned integer or a UUID string, as
// text. It reads the raw JSON so that integers above 2^53 are not rounded, as
// they would be when decoded into a float64.
func pointID(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

// do issues an HTTP request against the Qdrant base URL with optional JSON body.
func (q *Qdrant) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, q.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if q.apiKey != "" {
		req.Header.Set("api-key", q.apiKey)
	}
	resp, err := q.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return resp, nil
}

func (q *Qdrant) errFrom(op string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("qdrant %s: status %d: %s", op, resp.StatusCode, string(b))
}
