package rag

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// BM25 is a keyword ranking function over an in-memory corpus. It uses the
// standard parameters (k1=1.5, b=0.75); see tokenize for how text is split.
type BM25 struct {
	k1 float64
	b  float64
}

// NewBM25 returns a BM25 scorer with standard parameters.
func NewBM25() *BM25 { return &BM25{k1: 1.5, b: 0.75} }

// tokenize lowercases text and splits it on every rune that is neither a
// letter nor a digit, so "timeout," and "timeout" are the same term.
func tokenize(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Search ranks documents against the query and returns the top-k results.
func (m *BM25) Search(query string, docs []Document, k int) []SearchResult {
	if len(docs) == 0 {
		return nil
	}

	corpusTokens := make([][]string, len(docs))
	docLen := make([]int, len(docs))
	var totalLen int
	docFreq := map[string]int{}

	for i, d := range docs {
		toks := tokenize(d.Content)
		corpusTokens[i] = toks
		docLen[i] = len(toks)
		totalLen += len(toks)

		seen := map[string]struct{}{}
		for _, t := range toks {
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				docFreq[t]++
			}
		}
	}

	avgdl := 0.0
	if len(docLen) > 0 {
		avgdl = float64(totalLen) / float64(len(docLen))
	}

	numDocs := len(docs)
	idf := make(map[string]float64, len(docFreq))
	for term, freq := range docFreq {
		idf[term] = math.Log((float64(numDocs)-float64(freq)+0.5)/(float64(freq)+0.5) + 1.0)
	}

	queryTokens := tokenize(query)
	type scored struct {
		idx   int
		score float64
	}
	scores := make([]scored, len(docs))

	for i, toks := range corpusTokens {
		termFreq := map[string]int{}
		for _, t := range toks {
			termFreq[t]++
		}
		var score float64
		for _, qt := range queryTokens {
			termIDF, ok := idf[qt]
			if !ok {
				continue
			}
			tf := float64(termFreq[qt])
			numerator := tf * (m.k1 + 1)
			denominator := tf + m.k1*(1-m.b+m.b*(float64(docLen[i])/avgdl))
			if denominator != 0 {
				score += termIDF * (numerator / denominator)
			}
		}
		scores[i] = scored{idx: i, score: score}
	}

	sort.SliceStable(scores, func(a, b int) bool { return scores[a].score > scores[b].score })
	if k > len(scores) {
		k = len(scores)
	}

	results := make([]SearchResult, 0, k)
	for _, s := range scores[:k] {
		// A document with no query term scores 0. It is not a match, and
		// listing it would earn it RRF credit. Scores are sorted descending,
		// so the rest score 0 as well.
		if s.score <= 0 {
			break
		}
		results = append(results, SearchResult{
			Document: docs[s.idx],
			Score:    s.score,
			Rank:     len(results) + 1,
			Source:   "bm25",
		})
	}
	return results
}
