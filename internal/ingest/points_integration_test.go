package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
)

// testQdrant creates a throwaway collection (4-dimensional vectors) in the
// Qdrant at QDRANT_TEST_URL and removes it after the test. Without the
// variable the test is skipped, or fails under CI, like the store tests.
func testQdrant(t *testing.T) (baseURL, collection string) {
	t.Helper()
	baseURL = os.Getenv("QDRANT_TEST_URL")
	if baseURL == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("QDRANT_TEST_URL not set: CI must run the Qdrant integration tests")
		}
		t.Skip("QDRANT_TEST_URL not set")
	}
	collection = fmt.Sprintf("ingest_test_%d", time.Now().UnixNano())
	call := func(method, path string, body any) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequestWithContext(context.Background(), method, baseURL+path, &buf)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s: status %d", method, path, resp.StatusCode)
		}
	}
	call(http.MethodPut, "/collections/"+collection, map[string]any{
		"vectors": map[string]any{"size": 4, "distance": "Cosine"},
	})
	t.Cleanup(func() { call(http.MethodDelete, "/collections/"+collection, nil) })
	return baseURL, collection
}

func testPoint(userID, documentID int64, index, page int, text string) Point {
	meta := map[string]any{
		"user_id": userID, "document_id": documentID, "filename": "report.pdf",
		"file_type": "pdf", "chunk_index": index, "upload_date": "2026-12-21T10:00:00Z",
	}
	if page > 0 {
		meta["page"] = page
	}
	return Point{
		ID:      pointID(documentID, index),
		Vector:  []float32{1, float32(index + 1), 0.5, 0.25},
		Payload: map[string]any{"page_content": text, "metadata": meta},
	}
}

func searchContents(t *testing.T, q *rag.Qdrant, userID int64) []string {
	t.Helper()
	res, err := q.Search(t.Context(), []float32{1, 1, 0.5, 0.25}, userID, 100)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	out := make([]string, len(res))
	for i, r := range res {
		out[i] = r.Document.Content
	}
	slices.Sort(out)
	return out
}

func TestPoints_Qdrant(t *testing.T) {
	baseURL, collection := testQdrant(t)
	p := NewPoints(baseURL, "", collection)
	p.batchSize = 2 // three points of doc 1 go in two requests
	reader := rag.NewQdrant(baseURL, "", collection)
	ctx := t.Context()

	for range 2 { // creating the indexes again must not fail
		if err := p.EnsureIndexes(ctx); err != nil {
			t.Fatalf("EnsureIndexes: %v", err)
		}
	}

	points := []Point{
		testPoint(7, 1, 0, 1, "doc1 chunk0"),
		testPoint(7, 1, 1, 2, "doc1 chunk1"),
		testPoint(7, 1, 2, 2, "doc1 chunk2"),
		testPoint(7, 2, 0, 0, "doc2 chunk0"),
		testPoint(8, 3, 0, 1, "doc3 chunk0"),
	}
	if err := p.Upsert(ctx, points); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	// The existing reader finds them under the owner's filter only.
	want7 := []string{"doc1 chunk0", "doc1 chunk1", "doc1 chunk2", "doc2 chunk0"}
	if got := searchContents(t, reader, 7); !slices.Equal(got, want7) {
		t.Errorf("user 7 sees %q, want %q", got, want7)
	}
	if got := searchContents(t, reader, 8); !slices.Equal(got, []string{"doc3 chunk0"}) {
		t.Errorf("user 8 sees %q", got)
	}

	// Source() reads the page written here.
	res, err := reader.Search(ctx, []float32{1, 2, 0.5, 0.25}, 7, 100)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	sources := map[string]string{}
	for _, r := range res {
		sources[r.Document.Content] = r.Document.Source()
	}
	if sources["doc1 chunk1"] != "report.pdf p.2" || sources["doc2 chunk0"] != "report.pdf" {
		t.Errorf("sources = %v", sources)
	}

	// The same ids again overwrite instead of duplicating.
	if err := p.Upsert(ctx, points[:3]); err != nil {
		t.Fatalf("second Upsert: %v", err)
	}
	if got := searchContents(t, reader, 7); len(got) != 4 {
		t.Errorf("after a repeated upsert user 7 has %d points, want 4", len(got))
	}

	// Deleting document 1 of user 7 leaves document 2 and user 8 alone.
	if err := p.DeleteDocument(ctx, 7, 1); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}
	if got := searchContents(t, reader, 7); !slices.Equal(got, []string{"doc2 chunk0"}) {
		t.Errorf("after delete user 7 sees %q, want only doc2", got)
	}
	if got := searchContents(t, reader, 8); len(got) != 1 {
		t.Errorf("after delete user 8 sees %q, want its one point", got)
	}
	// Deleting again, or for the wrong owner, is not an error and changes nothing.
	if err := p.DeleteDocument(ctx, 7, 1); err != nil {
		t.Errorf("second DeleteDocument: %v", err)
	}
	if err := p.DeleteDocument(ctx, 7, 3); err != nil {
		t.Errorf("DeleteDocument for another user's document: %v", err)
	}
	if got := searchContents(t, reader, 8); len(got) != 1 {
		t.Errorf("user 8's point deleted through user 7")
	}
}
