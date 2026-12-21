package ingest

import (
	"bytes"
	"context"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PDFExtractor returns the text of every page of a PDF. It stops with
// ErrTooManyChunks once the text passes maxRunes, and answers ErrUnreadablePDF
// for a file it cannot open.
type PDFExtractor interface {
	ExtractPages(ctx context.Context, data []byte, maxRunes int) ([]string, error)
}

// CleanFilename reduces a client-supplied file name to something safe to
// store and show: the base name only (both slash kinds), valid UTF-8, no
// control characters, at most maxFilenameRunes characters with the extension
// kept. An empty result becomes "document".
func CleanFilename(name string) string {
	name = strings.ToValidUTF8(name, "")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "document"
	}
	if utf8.RuneCountInString(name) > maxFilenameRunes {
		ext := []rune(path.Ext(name))
		if len(ext) >= maxFilenameRunes {
			ext = nil
		}
		stem := []rune(strings.TrimSuffix(name, string(ext)))
		name = string(stem[:maxFilenameRunes-len(ext)]) + string(ext)
	}
	return name
}

// detectType returns "pdf", "txt" or "md" from the extension, checking that a
// PDF starts with the PDF signature. An unknown extension is
// ErrUnsupportedType even for an empty file; a known one with no bytes is
// ErrEmptyFile.
func detectType(filename string, data []byte) (string, error) {
	typ := strings.TrimPrefix(strings.ToLower(path.Ext(filename)), ".")
	switch typ {
	case "pdf", "txt", "md":
	default:
		return "", ErrUnsupportedType
	}
	if len(data) == 0 {
		return "", ErrEmptyFile
	}
	if typ == "pdf" && !bytes.HasPrefix(data, []byte("%PDF-")) {
		return "", ErrUnsupportedType
	}
	return typ, nil
}

// extractPages returns the text of the file by page: one unnumbered page for
// TXT and MD, pages numbered from 1 for a PDF. Line ends become "\n" and
// control characters other than line breaks and tabs are dropped. No text at
// all is ErrNoText.
func extractPages(ctx context.Context, typ string, data []byte, pdf PDFExtractor, maxRunes int) ([]Page, error) {
	var pages []Page
	switch typ {
	case "pdf":
		texts, err := pdf.ExtractPages(ctx, data, maxRunes)
		if err != nil {
			return nil, err
		}
		for i, t := range texts {
			pages = append(pages, Page{Number: i + 1, Text: normalize(t)})
		}
	default:
		if !utf8.Valid(data) {
			return nil, ErrInvalidText
		}
		if utf8.RuneCount(data) > maxRunes {
			return nil, ErrTooManyChunks
		}
		text := strings.TrimPrefix(string(data), "\uFEFF")
		pages = []Page{{Number: 0, Text: normalize(text)}}
	}

	for _, p := range pages {
		if strings.TrimSpace(p.Text) != "" {
			return pages, nil
		}
	}
	return nil, ErrNoText
}

func normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
