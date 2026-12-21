package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePoint is one point of the fake collection.
type fakePoint struct {
	id      string // JSON literal, as Qdrant writes it: 42 or "5c56c793-..."
	content string
}

// scrollRequest is the part of a points/scroll request body the fake reads.
type scrollRequest struct {
	Filter struct {
		Must []struct {
			Key   string `json:"key"`
			Match struct {
				Value int64 `json:"value"`
			} `json:"match"`
		} `json:"must"`
	} `json:"filter"`
	Limit  int             `json:"limit"`
	Offset json.RawMessage `json:"offset"`
}

// fakeQdrant answers points/search and points/scroll on the collection
// "documents" in Qdrant's wire format. Search returns every point. Scroll
// pages through the points in order, limit at a time, starting at the point
// whose id is the request's offset, and names the id of the next point in
// next_page_offset, or null on the last page. Filters are recorded, not
// applied: the test asserts them.
type fakeQdrant struct {
	points     []fakePoint
	failScroll int // the 1-based scroll request answered with 500; 0 = none

	mu      sync.Mutex
	scrolls []scrollRequest
}

func (f *fakeQdrant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/collections/documents/points/search":
		hits := make([]string, len(f.points))
		for i, p := range f.points {
			hits[i] = fmt.Sprintf(`{"id":%s,"version":0,"score":%.2f,"payload":%s}`, p.id, 0.9-0.1*float64(i), fakePayload(p))
		}
		fmt.Fprintf(w, `{"result":[%s],"status":"ok","time":0.001}`, strings.Join(hits, ","))

	case r.Method == http.MethodPost && r.URL.Path == "/collections/documents/points/scroll":
		var req scrollRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"status":{"error":"bad request"}}`, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.scrolls = append(f.scrolls, req)
		n := len(f.scrolls)
		f.mu.Unlock()
		if n == f.failScroll {
			http.Error(w, `{"status":{"error":"Service internal error"}}`, http.StatusInternalServerError)
			return
		}

		start := 0
		if len(req.Offset) > 0 && string(req.Offset) != "null" {
			start = slices.IndexFunc(f.points, func(p fakePoint) bool { return p.id == string(req.Offset) })
			if start < 0 {
				http.Error(w, `{"status":{"error":"unknown offset"}}`, http.StatusBadRequest)
				return
			}
		}
		end := min(start+req.Limit, len(f.points))
		page := make([]string, 0, end-start)
		for _, p := range f.points[start:end] {
			page = append(page, fmt.Sprintf(`{"id":%s,"payload":%s}`, p.id, fakePayload(p)))
		}
		next := "null"
		if end < len(f.points) {
			next = f.points[end].id
		}
		fmt.Fprintf(w, `{"result":{"points":[%s],"next_page_offset":%s},"status":"ok","time":0.001}`, strings.Join(page, ","), next)

	default:
		http.NotFound(w, r)
	}
}

func fakePayload(p fakePoint) string {
	content, _ := json.Marshal(p.content)
	return fmt.Sprintf(`{"page_content":%s,"metadata":{"filename":"notes.txt","user_id":7}}`, content)
}

func docIDs(docs []Document) []string {
	ids := make([]string, len(docs))
	for i, d := range docs {
		ids[i] = d.ID
	}
	return ids
}

func TestQdrantPointIDs(t *testing.T) {
	points := []fakePoint{
		{id: `42`, content: "first"},
		{id: `9007199254740993`, content: "second"}, // 2^53+1: a float64 would round it
		{id: `"5c56c793-69f3-4fbf-87e6-c4bf54c28c26"`, content: "third"},
	}
	wantIDs := []string{"42", "9007199254740993", "5c56c793-69f3-4fbf-87e6-c4bf54c28c26"}
	wantContent := []string{"first", "second", "third"}

	srv := httptest.NewServer(&fakeQdrant{points: points})
	t.Cleanup(srv.Close)
	q := NewQdrant(srv.URL, "", "documents")

	t.Run("search", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		got, err := q.Search(ctx, []float32{0.1, 0.2}, 7, 10)
		if err != nil {
			t.Fatalf("Search() error = %v", err)
		}
		docs := make([]Document, len(got))
		for i, r := range got {
			docs[i] = r.Document
		}
		assertDocs(t, docs, wantIDs, wantContent)
	})

	t.Run("scroll", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		docs, err := q.ScrollDocuments(ctx, 7, 10)
		if err != nil {
			t.Fatalf("ScrollDocuments() error = %v", err)
		}
		assertDocs(t, docs, wantIDs, wantContent)
	})
}

func TestQdrantScrollDocumentsPages(t *testing.T) {
	// Five points, scrolled two per page: offsets 3 and "...0002" come back
	// as next_page_offset, one numeric and one UUID.
	points := []fakePoint{
		{id: `1`, content: "one"},
		{id: `2`, content: "two"},
		{id: `3`, content: "three"},
		{id: `"00000000-0000-0000-0000-000000000001"`, content: "four"},
		{id: `"00000000-0000-0000-0000-000000000002"`, content: "five"},
	}

	t.Run("follows next_page_offset to the last page", func(t *testing.T) {
		fake := &fakeQdrant{points: points}
		srv := httptest.NewServer(fake)
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		docs, err := NewQdrant(srv.URL, "", "documents").ScrollDocuments(ctx, 7, 2)
		if err != nil {
			t.Fatalf("ScrollDocuments() error = %v", err)
		}
		assertDocs(t, docs,
			[]string{"1", "2", "3", "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"},
			[]string{"one", "two", "three", "four", "five"})

		fake.mu.Lock()
		defer fake.mu.Unlock()
		wantOffsets := []string{"", "3", `"00000000-0000-0000-0000-000000000002"`}
		if len(fake.scrolls) != len(wantOffsets) {
			t.Fatalf("got %d scroll requests, want %d", len(fake.scrolls), len(wantOffsets))
		}
		for i, req := range fake.scrolls {
			offset := string(req.Offset)
			if offset == "null" {
				offset = ""
			}
			if offset != wantOffsets[i] {
				t.Errorf("request %d: offset = %s, want %q", i+1, offset, wantOffsets[i])
			}
			if req.Limit != 2 {
				t.Errorf("request %d: limit = %d, want 2", i+1, req.Limit)
			}
			// Every page must stay inside the user's documents.
			must := req.Filter.Must
			if len(must) != 1 || must[0].Key != "metadata.user_id" || must[0].Match.Value != 7 {
				t.Errorf("request %d: filter = %+v, want metadata.user_id = 7", i+1, req.Filter)
			}
		}
	})

	t.Run("an error on a later page fails the scroll", func(t *testing.T) {
		srv := httptest.NewServer(&fakeQdrant{points: points, failScroll: 2})
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		docs, err := NewQdrant(srv.URL, "", "documents").ScrollDocuments(ctx, 7, 2)
		if err == nil {
			t.Fatalf("ScrollDocuments() = %d docs, nil error; want an error", len(docs))
		}
		if docs != nil {
			t.Errorf("ScrollDocuments() docs = %q, want nil with the error", docIDs(docs))
		}
	})
}

func assertDocs(t *testing.T, docs []Document, wantIDs, wantContent []string) {
	t.Helper()
	if got := docIDs(docs); !slices.Equal(got, wantIDs) {
		t.Errorf("document ids = %q, want %q", got, wantIDs)
	}
	content := make([]string, len(docs))
	for i, d := range docs {
		content[i] = d.Content
	}
	if !slices.Equal(content, wantContent) {
		t.Errorf("document content = %q, want %q", content, wantContent)
	}
}

func TestQdrantPing(t *testing.T) {
	// Answers like Qdrant: 200 for the existing collection "documents" when
	// the API key matches, 404 for any other collection, 401 without the key.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/collections/documents" {
			_, _ = w.Write([]byte(`{"result":{"status":"green"},"status":"ok"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":{"error":"Not found: Collection doesn't exist!"}}`))
	}))
	t.Cleanup(srv.Close)

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	tests := []struct {
		name    string
		client  *Qdrant
		wantErr bool
	}{
		{name: "collection exists", client: NewQdrant(srv.URL, "secret", "documents")},
		{name: "collection missing", client: NewQdrant(srv.URL, "secret", "other"), wantErr: true},
		{name: "wrong api key", client: NewQdrant(srv.URL, "wrong", "documents"), wantErr: true},
		{name: "server down", client: NewQdrant(closed.URL, "secret", "documents"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := tt.client.Ping(ctx)
			if (err != nil) != tt.wantErr {
				t.Errorf("Ping() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
