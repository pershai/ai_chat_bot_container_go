package rag

// Document is a retrieved chunk of source text plus its stored metadata.
// Payloads in Qdrant follow the shape { "page_content": ..., "metadata": {...} }.
type Document struct {
	Content  string
	Metadata map[string]any
}

// Source returns the originating filename from metadata, or "Unknown".
func (d Document) Source() string {
	if d.Metadata != nil {
		if fn, ok := d.Metadata["filename"].(string); ok && fn != "" {
			return fn
		}
	}
	return "Unknown"
}

// SearchResult is a scored, ranked document from one search strategy.
type SearchResult struct {
	Document Document
	Score    float64
	Rank     int
	Source   string // "vector", "bm25", or "hybrid"
}
