package rag

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// ranked builds one strategy's result list, ranked in the order given.
func ranked(source string, docs ...Document) []SearchResult {
	out := make([]SearchResult, len(docs))
	for i, d := range docs {
		out[i] = SearchResult{Document: d, Rank: i + 1, Source: source}
	}
	return out
}

func TestReciprocalRankFusion(t *testing.T) {
	// Chunks of one file often open with the same section header, so they
	// share far more than 100 leading bytes.
	header := strings.Repeat("Section 4.2 Retry policy. ", 8)
	chunkA := Document{ID: "11", Content: header + "Retries back off exponentially."}
	chunkB := Document{ID: "12", Content: header + "Retries stop after five attempts."}
	other := Document{ID: "13", Content: "Unrelated chunk."}
	another := Document{ID: "14", Content: "Another unrelated chunk."}

	type fused struct {
		id    string
		score float64 // RRF score: sum of 1/(60+rank) over the lists
	}
	tests := []struct {
		name   string
		vector []SearchResult
		bm25   []SearchResult
		k      int
		want   []fused
	}{
		{
			name:   "chunks sharing a long prefix stay separate",
			vector: ranked("vector", chunkA, chunkB),
			k:      10,
			want:   []fused{{"11", 1.0 / 61}, {"12", 1.0 / 62}},
		},
		{
			name:   "the same chunk in both lists is fused into one",
			vector: ranked("vector", chunkA, other),
			bm25:   ranked("bm25", other),
			k:      10,
			want:   []fused{{"13", 1.0/62 + 1.0/61}, {"11", 1.0 / 61}},
		},
		{
			name:   "k caps the fused list",
			vector: ranked("vector", other, another, chunkA),
			k:      2,
			want:   []fused{{"13", 1.0 / 61}, {"14", 1.0 / 62}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := reciprocalRankFusion(tt.vector, tt.bm25, tt.k)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d results %v, want %d", len(got), resultIDs(got), len(tt.want))
			}
			for i, w := range tt.want {
				g := got[i]
				if g.Document.ID != w.id || g.Rank != i+1 || g.Source != "hybrid" || math.Abs(g.Score-w.score) > 1e-12 {
					t.Errorf("result %d = {id %q, rank %d, source %q, score %v}, want {id %q, rank %d, source %q, score %v}",
						i, g.Document.ID, g.Rank, g.Source, g.Score, w.id, i+1, "hybrid", w.score)
				}
			}
		})
	}
}

func TestReciprocalRankFusionBreaksTiesByID(t *testing.T) {
	// Each rank holds a different chunk in each list, so the two chunks at
	// one rank get equal scores. Ties are ordered by ID, the same way on
	// every call; the fusion runs repeatedly because Go randomizes map
	// iteration order.
	doc := func(id string) Document { return Document{ID: id, Content: "chunk " + id} }
	vector := ranked("vector", doc("09"), doc("07"), doc("05"), doc("03"), doc("01"))
	bm25 := ranked("bm25", doc("08"), doc("06"), doc("04"), doc("02"), doc("00"))
	want := []string{"08", "09", "06", "07", "04", "05", "02", "03", "00", "01"}

	for i := range 20 {
		if got := resultIDs(reciprocalRankFusion(vector, bm25, 10)); !slices.Equal(got, want) {
			t.Fatalf("call %d: ids = %q, want %q", i+1, got, want)
		}
	}
}

func resultIDs(rs []SearchResult) []string {
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.Document.ID
	}
	return ids
}
