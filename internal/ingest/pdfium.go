package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// PDFium extracts PDF text with PDFium compiled to WebAssembly (go-pdfium on
// wazero), so the binary stays static and without cgo. The module is compiled
// on the first PDF, not at startup: compiling takes a few seconds and a
// few hundred MB at peak, which a service that never sees a PDF should not pay.
type PDFium struct {
	instances int

	mu   sync.Mutex
	pool pdfium.Pool
}

// NewPDFium returns an extractor running at most instances PDFs at a time.
func NewPDFium(instances int) *PDFium {
	return &PDFium{instances: max(instances, 1)}
}

func (p *PDFium) getPool() (pdfium.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil {
		return p.pool, nil
	}
	pool, err := webassembly.Init(webassembly.Config{
		MinIdle:  1,
		MaxIdle:  1,
		MaxTotal: p.instances,
		// No host directories: documents are passed as bytes, and by default
		// go-pdfium would mount the whole root file system into the sandbox.
		FSConfig: wazero.NewFSConfig(),
		// CloseOnContextDone lets Kill interrupt a call stuck inside PDFium
		// (a hostile PDF); the bundled module needs exception handling.
		RuntimeConfig: wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithCloseOnContextDone(true),
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	if err != nil {
		return nil, fmt.Errorf("init pdfium: %w", err)
	}
	p.pool = pool
	return pool, nil
}

// killGrace is how long ExtractPages waits, after killing an instance, for the
// extraction goroutine to notice.
const killGrace = 5 * time.Second

// ExtractPages returns the raw text of every page. When ctx ends first the
// instance is killed, which interrupts PDFium, and ctx's error is returned.
func (p *PDFium) ExtractPages(ctx context.Context, data []byte, maxRunes int) ([]string, error) {
	pool, err := p.getPool()
	if err != nil {
		return nil, err
	}
	inst, err := pool.GetInstanceWithContext(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("get pdfium instance: %w", err)
	}

	type result struct {
		pages []string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		pages, err := extractAll(inst, data, maxRunes)
		done <- result{pages, err}
	}()

	select {
	case r := <-done:
		_ = inst.Close()
		return r.pages, r.err
	case <-ctx.Done():
		_ = inst.Kill()
		select {
		case <-done:
		case <-time.After(killGrace):
		}
		return nil, ctx.Err()
	}
}

func extractAll(inst pdfium.Pdfium, data []byte, maxRunes int) ([]string, error) {
	doc, err := inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadablePDF, err)
	}
	defer func() { _, _ = inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document}) }()

	count, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil {
		return nil, fmt.Errorf("%w: page count: %w", ErrUnreadablePDF, err)
	}
	pages := make([]string, 0, count.PageCount)
	total := 0
	for i := range count.PageCount {
		text, err := inst.GetPageText(&requests.GetPageText{
			Page: requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: i}},
		})
		if err != nil {
			return nil, fmt.Errorf("%w: page %d: %w", ErrUnreadablePDF, i+1, err)
		}
		total += utf8.RuneCountInString(text.Text)
		if total > maxRunes {
			return nil, ErrTooManyChunks
		}
		pages = append(pages, text.Text)
	}
	return pages, nil
}

// Close releases the WebAssembly runtime, if it was started.
func (p *PDFium) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool == nil {
		return nil
	}
	err := p.pool.Close()
	p.pool = nil
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
