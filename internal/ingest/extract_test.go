package ingest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCleanFilename(t *testing.T) {
	long := strings.Repeat("a", 300) + ".pdf"
	tests := []struct{ in, want string }{
		{"report.pdf", "report.pdf"},
		{`..\..\x.pdf`, "x.pdf"},
		{"../../etc/passwd.txt", "passwd.txt"},
		{"a\x00b\x1f\u0085.txt", "ab.txt"},
		{"bad\xff.txt", "bad.txt"},
		{"  spaced name.md  ", "spaced name.md"},
		{"", "document"},
		{"/", "document"},
		{"..", "document"},
		{long, strings.Repeat("a", 251) + ".pdf"},
		{strings.Repeat("я", 300) + ".md", strings.Repeat("я", 252) + ".md"},
	}
	for _, tt := range tests {
		if got := CleanFilename(tt.in); got != tt.want {
			t.Errorf("CleanFilename(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestDetectType(t *testing.T) {
	pdf := []byte("%PDF-1.4\n...")
	tests := []struct {
		name     string
		filename string
		data     []byte
		want     string
		wantErr  error
	}{
		{"pdf", "report.pdf", pdf, "pdf", nil},
		{"upper-case extension", "REPORT.PDF", pdf, "pdf", nil},
		{"text", "notes.txt", []byte("hi"), "txt", nil},
		{"markdown", "readme.md", []byte("# hi"), "md", nil},
		{"pdf without the signature", "fake.pdf", []byte("hello"), "", ErrUnsupportedType},
		{"docx", "file.docx", []byte("PK..."), "", ErrUnsupportedType},
		{"no extension", "README", []byte("hi"), "", ErrUnsupportedType},
		{"empty text file", "empty.txt", nil, "", ErrEmptyFile},
		{"empty pdf", "empty.pdf", nil, "", ErrEmptyFile},
		{"empty docx is still the wrong type", "empty.docx", nil, "", ErrUnsupportedType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := detectType(tt.filename, tt.data)
			if !errors.Is(err, tt.wantErr) || got != tt.want {
				t.Errorf("detectType = %q, %v; want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// stubPDF returns fixed pages, or an error.
type stubPDF struct {
	pages []string
	err   error
}

func (s stubPDF) ExtractPages(context.Context, []byte, int) ([]string, error) { return s.pages, s.err }

// recordingPDF is a stubPDF that keeps the text budget it was given.
type recordingPDF struct {
	stubPDF
	maxRunes int
}

func (r *recordingPDF) ExtractPages(ctx context.Context, data []byte, maxRunes int) ([]string, error) {
	r.maxRunes = maxRunes
	return r.stubPDF.ExtractPages(ctx, data, maxRunes)
}

// testBudget is the text budget of the extraction tests: room for every
// fixture, and small enough to exceed on purpose.
const testBudget = 1000

func TestExtractPages(t *testing.T) {
	tests := []struct {
		name    string
		typ     string
		data    string
		pdf     PDFExtractor
		want    []Page
		wantErr error
	}{
		{
			name: "text: BOM dropped, line ends normalised, no page number",
			typ:  "txt", data: "\uFEFFline one\r\nline two\rline three",
			want: []Page{{Number: 0, Text: "line one\nline two\nline three"}},
		},
		{
			name: "text: invalid UTF-8",
			typ:  "txt", data: "caf\xe9",
			wantErr: ErrInvalidText,
		},
		{
			name: "markdown: whitespace only",
			typ:  "md", data: " \n\t\n",
			wantErr: ErrNoText,
		},
		{
			name: "pdf: pages numbered from 1, line ends normalised",
			typ:  "pdf", data: "%PDF-",
			pdf:  stubPDF{pages: []string{"first\r\npage", "second"}},
			want: []Page{{Number: 1, Text: "first\npage"}, {Number: 2, Text: "second"}},
		},
		{
			name: "pdf: no text layer",
			typ:  "pdf", data: "%PDF-",
			pdf:     stubPDF{pages: []string{"", " \r\n"}},
			wantErr: ErrNoText,
		},
		{
			name: "pdf: extractor error passes through",
			typ:  "pdf", data: "%PDF-",
			pdf:     stubPDF{err: ErrUnreadablePDF},
			wantErr: ErrUnreadablePDF,
		},
		{
			name: "text over the character budget",
			typ:  "txt", data: strings.Repeat("a", testBudget+1),
			wantErr: ErrTooManyChunks,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := extractPages(t.Context(), tt.typ, []byte(tt.data), tt.pdf, testBudget)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pages = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// One PDFium pool for the whole package: compiling the module takes seconds.
var (
	pdfiumOnce   sync.Once
	sharedPDFium *PDFium
)

func testPDFium(t *testing.T) *PDFium {
	t.Helper()
	pdfiumOnce.Do(func() { sharedPDFium = NewPDFium(2) })
	return sharedPDFium
}

func TestPDFium(t *testing.T) {
	p := testPDFium(t)

	t.Run("text and pages", func(t *testing.T) {
		pages, err := p.ExtractPages(t.Context(), twoPagePDF(), testBudget)
		if err != nil {
			t.Fatalf("ExtractPages: %v", err)
		}
		want := []string{
			"Retry policy\r\nRetries stop after five attempts.",
			"Backoff\r\nThe backoff between retries is exponential.",
		}
		if !reflect.DeepEqual(pages, want) {
			t.Errorf("pages = %q, want %q", pages, want)
		}
	})

	t.Run("image-only pages have no text", func(t *testing.T) {
		pages, err := p.ExtractPages(t.Context(), buildPDF([][]string{nil, nil}), testBudget)
		if err != nil {
			t.Fatalf("ExtractPages: %v", err)
		}
		if !reflect.DeepEqual(pages, []string{"", ""}) {
			t.Errorf("pages = %q, want two empty pages", pages)
		}
	})

	t.Run("garbage behind a PDF signature", func(t *testing.T) {
		_, err := p.ExtractPages(t.Context(), []byte("%PDF-1.4\nnot a pdf at all\n"), testBudget)
		if !errors.Is(err, ErrUnreadablePDF) {
			t.Errorf("err = %v, want ErrUnreadablePDF", err)
		}
	})

	t.Run("text over the budget stops early", func(t *testing.T) {
		_, err := p.ExtractPages(t.Context(), twoPagePDF(), 10)
		if !errors.Is(err, ErrTooManyChunks) {
			t.Errorf("err = %v, want ErrTooManyChunks", err)
		}
	})

	t.Run("a deadline stops a long extraction", func(t *testing.T) {
		line := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 2)
		big := make([][]string, 1500)
		for i := range big {
			big[i] = make([]string, 60)
			for j := range big[i] {
				big[i][j] = line
			}
		}
		data := buildPDF(big)

		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := p.ExtractPages(ctx, data, 1<<30)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("returned after %v, want soon after the 300ms deadline", elapsed)
		}

		// The pool still works after an instance was killed.
		if _, err := p.ExtractPages(t.Context(), twoPagePDF(), testBudget); err != nil {
			t.Errorf("after the kill: %v", err)
		}
	})
}
