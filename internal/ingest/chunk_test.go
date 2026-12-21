package ingest

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitText(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		size    int
		overlap int
		want    []string
	}{
		{
			name: "words packed up to the size",
			text: "aaaa bbbb cccc", size: 10, overlap: 0,
			want: []string{"aaaa bbbb", "cccc"},
		},
		{
			name: "overlap repeats the tail of the previous chunk",
			text: "aaaa bbbb cccc", size: 10, overlap: 5,
			want: []string{"aaaa bbbb", "bbbb cccc"},
		},
		{
			name: "paragraphs split before lines and words",
			text: "p1 line\n\np2 line", size: 10, overlap: 0,
			want: []string{"p1 line", "p2 line"},
		},
		{
			name: "sentences keep their full stop",
			text: "One. Two. Three.", size: 10, overlap: 0,
			want: []string{"One. Two.", "Three."},
		},
		{
			name: "a word longer than the size is cut by characters with overlap",
			text: "abcdefghijklmnopqrstuvwxy", size: 10, overlap: 2,
			want: []string{"abcdefghij", "ijklmnopqr", "qrstuvwxy"},
		},
		{
			name: "length counts characters, not bytes",
			text: "привет мир", size: 6, overlap: 0,
			want: []string{"привет", "мир"},
		},
		{
			name: "text that fits is one chunk, trimmed",
			text: "  short text \n", size: 1000, overlap: 200,
			want: []string{"short text"},
		},
		{
			name: "whitespace only gives nothing",
			text: " \n\n \t ", size: 10, overlap: 2,
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := splitText(tt.text, tt.size, tt.overlap)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitText(%q, %d, %d) = %q, want %q", tt.text, tt.size, tt.overlap, got, tt.want)
			}
		})
	}
}

func TestSplitText_LongTextInvariants(t *testing.T) {
	// 300 sentences of mixed scripts in one paragraph: every chunk within the
	// size, valid UTF-8, and consecutive chunks overlap. (Overlap works on
	// whole pieces: between paragraphs longer than the overlap there is none,
	// and none is needed, since no sentence is cut there.)
	var b strings.Builder
	for i := range 300 {
		b.WriteString("Это предложение номер ")
		b.WriteString(strings.Repeat("x", i%13))
		b.WriteString(". Sentence with words. ")
	}
	chunks := splitText(b.String(), ChunkSize, ChunkOverlap)
	if len(chunks) < 5 {
		t.Fatalf("%d chunks, want several", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c); n > ChunkSize || n == 0 {
			t.Errorf("chunk %d has %d characters, want 1..%d", i, n, ChunkSize)
		}
		if !utf8.ValidString(c) {
			t.Errorf("chunk %d is not valid UTF-8", i)
		}
	}
	for i := 1; i < len(chunks); i++ {
		prev := chunks[i-1]
		tail := prev[len(prev)-20:]
		if !strings.Contains(chunks[i], tail) {
			t.Errorf("chunk %d does not start with the tail of chunk %d (%q)", i, i-1, tail)
		}
	}
}

func TestSplitPages(t *testing.T) {
	pages := []Page{
		{Number: 1, Text: "aaaa bbbb cccc"},
		{Number: 2, Text: "   "},
		{Number: 3, Text: "dddd"},
	}
	got := splitPages(pages, 10, 0)
	want := []Chunk{
		{Text: "aaaa bbbb", Page: 1, Index: 0},
		{Text: "cccc", Page: 1, Index: 1},
		{Text: "dddd", Page: 3, Index: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("splitPages = %+v\nwant %+v", got, want)
	}
}
