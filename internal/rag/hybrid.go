package rag

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/pershai/ai_chat_bot_container_go/internal/embeddings"
)

// rrfK is the Reciprocal Rank Fusion constant.
const rrfK = 60

// HybridSearch combines vector similarity with BM25 keyword search, fusing the
// two rankings via Reciprocal Rank Fusion (RRF).
type HybridSearch struct {
	qdrant   *Qdrant
	embedder *embeddings.Client
	bm25     *BM25
	// scrollPageSize is the points per scroll request when loading the BM25
	// corpus; the scroll pages through all of the user's documents.
	scrollPageSize int
	log            *slog.Logger
}

// NewHybridSearch wires the vector store and embedder together.
func NewHybridSearch(qdrant *Qdrant, embedder *embeddings.Client, log *slog.Logger) *HybridSearch {
	return &HybridSearch{
		qdrant:         qdrant,
		embedder:       embedder,
		bm25:           NewBM25(),
		scrollPageSize: 1000,
		log:            log,
	}
}

// vectorSearch embeds the query and runs similarity search in Qdrant.
func (h *HybridSearch) vectorSearch(ctx context.Context, query string, userID int64, k int) ([]SearchResult, error) {
	vec, err := h.embedder.Embed(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	return h.qdrant.Search(ctx, vec, userID, k)
}

// bm25Search fetches the user's documents and ranks them by BM25.
func (h *HybridSearch) bm25Search(ctx context.Context, query string, userID int64, k int) ([]SearchResult, error) {
	docs, err := h.qdrant.ScrollDocuments(ctx, userID, h.scrollPageSize)
	if err != nil {
		return nil, fmt.Errorf("scroll documents: %w", err)
	}
	if len(docs) == 0 {
		return nil, nil
	}
	return h.bm25.Search(query, docs, k), nil
}

// reciprocalRankFusion merges two result lists into one ranked list.
func reciprocalRankFusion(vectorResults, bm25Results []SearchResult, k int) []SearchResult {
	rrfScores := map[string]float64{}
	docMap := map[string]SearchResult{}

	accumulate := func(results []SearchResult) {
		for _, r := range results {
			id := r.Document.ID
			rrfScores[id] += 1.0 / float64(rrfK+r.Rank)
			if _, ok := docMap[id]; !ok {
				docMap[id] = r
			}
		}
	}
	accumulate(vectorResults)
	accumulate(bm25Results)

	type kv struct {
		id    string
		score float64
	}
	sorted := make([]kv, 0, len(rrfScores))
	for id, score := range rrfScores {
		sorted = append(sorted, kv{id, score})
	}
	// Highest score first. Equal scores are ordered by ID (as text, not
	// numerically), so the order does not depend on map iteration.
	slices.SortFunc(sorted, func(a, b kv) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})

	if k > len(sorted) {
		k = len(sorted)
	}
	out := make([]SearchResult, 0, k)
	for i := 0; i < k; i++ {
		base := docMap[sorted[i].id]
		out = append(out, SearchResult{
			Document: base.Document,
			Score:    sorted[i].score,
			Rank:     i + 1,
			Source:   "hybrid",
		})
	}
	return out
}

// Search runs the full hybrid pipeline. If useHybrid is false, only vector
// search is used. On BM25 failure it degrades to the vector results.
func (h *HybridSearch) Search(ctx context.Context, query string, userID int64, k int, useHybrid bool) ([]SearchResult, error) {
	if !useHybrid {
		return h.vectorSearch(ctx, query, userID, k)
	}

	searchK := k * 2
	vectorResults, err := h.vectorSearch(ctx, query, userID, searchK)
	if err != nil {
		return nil, err
	}
	h.log.Info("vector search complete", "results", len(vectorResults))

	bm25Results, err := h.bm25Search(ctx, query, userID, searchK)
	if err != nil {
		h.log.Warn("bm25 search failed, using vector results only", "error", err)
		if len(vectorResults) > k {
			return vectorResults[:k], nil
		}
		return vectorResults, nil
	}
	h.log.Info("bm25 search complete", "results", len(bm25Results))

	fused := reciprocalRankFusion(vectorResults, bm25Results, k)
	h.log.Info("hybrid search complete", "results", len(fused))
	return fused, nil
}
