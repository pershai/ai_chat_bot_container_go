package rag

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestDocumentSource reads each payload through Search, so the metadata is
// decoded from JSON as in production: numbers arrive as float64.
func TestDocumentSource(t *testing.T) {
	tests := []struct {
		name     string
		metadata string
		want     string
	}{
		{"pdf chunk with a page", `{"filename":"report.pdf","user_id":7,"page":3}`, "report.pdf p.3"},
		{"text chunk without a page", `{"filename":"notes.txt","user_id":7}`, "notes.txt"},
		{"previous version's chunk (0-based page_number only)", `{"filename":"old.pdf","user_id":7,"page_number":0}`, "old.pdf"},
		{"page that is not a positive whole number", `{"filename":"odd.pdf","user_id":7,"page":0}`, "odd.pdf"},
		{"no filename", `{"user_id":7,"page":2}`, "Unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"result":[{"id":1,"version":0,"score":0.9,"payload":{"page_content":"x","metadata":%s}}],"status":"ok","time":0.001}`, tt.metadata)
			}))
			t.Cleanup(srv.Close)

			got, err := NewQdrant(srv.URL, "", "documents").Search(t.Context(), []float32{0.1}, 7, 1)
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("%d results, want 1", len(got))
			}
			if src := got[0].Document.Source(); src != tt.want {
				t.Errorf("Source() = %q, want %q", src, tt.want)
			}
		})
	}
}
