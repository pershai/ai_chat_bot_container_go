package ingest

import (
	"strings"
	"unicode/utf8"
)

// Page is the text of one page; Number is 1-based, 0 for files without pages.
type Page struct {
	Number int
	Text   string
}

// Chunk is one piece of a document as it is embedded and stored.
type Chunk struct {
	Text  string
	Page  int // 0 for files without pages
	Index int // position in the document, from 0
}

// splitPages chunks every page on its own, so a chunk never spans two pages,
// and numbers the chunks across the document.
func splitPages(pages []Page, size, overlap int) []Chunk {
	var out []Chunk
	for _, p := range pages {
		for _, text := range splitText(p.Text, size, overlap) {
			out = append(out, Chunk{Text: text, Page: p.Number, Index: len(out)})
		}
	}
	return out
}

// separators are tried in order: paragraphs, lines, sentences, words, and as
// a last resort single characters.
var separators = []string{"\n\n", "\n", ". ", " ", ""}

// splitText cuts text into chunks of at most size characters (runes). It
// splits on the coarsest separator present, packs the pieces into chunks and
// starts each next chunk with the last pieces of the previous one, up to
// overlap characters; a piece longer than size is split again on the next
// separator. The approach follows LangChain's RecursiveCharacterTextSplitter,
// which the Python version used with the same size and overlap. Separators
// stay attached to the piece before them, so no text is lost; chunks are
// trimmed of surrounding whitespace, and empty ones are dropped.
func splitText(text string, size, overlap int) []string {
	return splitRecursive(text, separators, size, overlap)
}

func splitRecursive(text string, seps []string, size, overlap int) []string {
	sep, rest := "", []string(nil)
	for i, s := range seps {
		if s == "" || strings.Contains(text, s) {
			sep, rest = s, seps[i+1:]
			break
		}
	}

	var pieces []string
	if sep == "" {
		pieces = strings.Split(text, "") // single characters
	} else {
		pieces = strings.SplitAfter(text, sep)
	}

	var out, fitting []string
	for _, p := range pieces {
		if utf8.RuneCountInString(p) <= size {
			fitting = append(fitting, p)
			continue
		}
		if len(fitting) > 0 {
			out = append(out, merge(fitting, size, overlap)...)
			fitting = nil
		}
		// sep != "" here: a single character always fits.
		out = append(out, splitRecursive(p, rest, size, overlap)...)
	}
	if len(fitting) > 0 {
		out = append(out, merge(fitting, size, overlap)...)
	}
	return out
}

// merge packs pieces (each at most size characters) into chunks of at most
// size characters, carrying up to overlap characters of whole pieces over
// into the next chunk.
func merge(pieces []string, size, overlap int) []string {
	var out, cur []string
	total := 0
	emit := func() {
		if chunk := strings.TrimSpace(strings.Join(cur, "")); chunk != "" {
			out = append(out, chunk)
		}
	}
	for _, p := range pieces {
		n := utf8.RuneCountInString(p)
		if total+n > size && len(cur) > 0 {
			emit()
			for total > overlap || (total+n > size && total > 0) {
				total -= utf8.RuneCountInString(cur[0])
				cur = cur[1:]
			}
		}
		cur = append(cur, p)
		total += n
	}
	emit()
	return out
}
