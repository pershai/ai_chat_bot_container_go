package rag

import (
	"fmt"
	"math"
)

// Document is a retrieved chunk of source text plus its stored metadata.
// Payloads in Qdrant follow the shape { "page_content": ..., "metadata": {...} }.
type Document struct {
	// ID is the Qdrant point id as text: an unsigned integer or a UUID. It
	// identifies the chunk when result lists are fused.
	ID       string
	Content  string
	Metadata map[string]any
}

// Source returns the originating filename from metadata, or "Unknown". When
// the chunk records the 1-based page it came from ("page", written by the
// upload), the page follows: "report.pdf p.3". Chunks of the previous version
// carry a 0-based "page_number" instead and show the filename only.
func (d Document) Source() string {
	if d.Metadata == nil {
		return "Unknown"
	}
	fn, ok := d.Metadata["filename"].(string)
	if !ok || fn == "" {
		return "Unknown"
	}
	if page, ok := pageNumber(d.Metadata["page"]); ok {
		return fmt.Sprintf("%s p.%d", fn, page)
	}
	return fn
}

// pageNumber reads a page number from metadata decoded from JSON (float64)
// or built in Go (int, int64); it accepts positive whole numbers only.
func pageNumber(v any) (int64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case int64:
		n = float64(x)
	default:
		return 0, false
	}
	if n < 1 || n != math.Trunc(n) {
		return 0, false
	}
	return int64(n), true
}

// SearchResult is a scored, ranked document from one search strategy.
type SearchResult struct {
	Document Document
	Score    float64
	Rank     int
	Source   string // "vector", "bm25", or "hybrid"
}
