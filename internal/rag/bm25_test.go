package rag

import (
	"slices"
	"testing"
)

func TestBM25Search(t *testing.T) {
	docs := []Document{
		{ID: "1", Content: "Request failed: timeout, retrying."},
		{ID: "2", Content: "The cache warms up in five minutes"},
		{ID: "3", Content: "Ошибка: превышено время ожидания"},
		{ID: "4", Content: "All systems nominal"},
	}
	tests := []struct {
		name  string
		query string
		k     int
		want  []string // document ids, best first
	}{
		{name: "documents without a query term are not returned", query: "cache", k: 4, want: []string{"2"}},
		{name: "no document has a query term", query: "zebra", k: 4, want: nil},
		// "nominal" is in the shorter document, so it outranks "cache".
		{name: "k caps the results", query: "cache nominal", k: 1, want: []string{"4"}},
		{name: "punctuation does not stick to document words", query: "timeout", k: 4, want: []string{"1"}},
		{name: "punctuation in the query is ignored", query: "Timeout?", k: 4, want: []string{"1"}},
		{name: "non-Latin words split from punctuation", query: "ошибка", k: 4, want: []string{"3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewBM25().Search(tt.query, docs, tt.k)
			if ids := resultIDs(got); !slices.Equal(ids, tt.want) {
				t.Fatalf("Search(%q) ids = %q, want %q", tt.query, ids, tt.want)
			}
			for i, r := range got {
				if r.Rank != i+1 || r.Source != "bm25" || r.Score <= 0 {
					t.Errorf("result %d = {rank %d, source %q, score %v}, want {rank %d, source \"bm25\", score > 0}",
						i, r.Rank, r.Source, r.Score, i+1)
				}
			}
		})
	}
}
