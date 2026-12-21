package ingest

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

// events is the order of side effects across the fakes.
type events struct {
	mu  sync.Mutex
	log []string
}

func (e *events) add(s string) { e.mu.Lock(); e.log = append(e.log, s); e.mu.Unlock() }
func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.log)
}

// fakeStore keeps the contract of *store.Store: statuses, the duplicate,
// in-progress and quota checks, ErrNotFound, docs_version.
type fakeStore struct {
	mu      sync.Mutex
	ev      *events
	nextID  int64
	docs    map[int64]*models.Document
	version map[int64]int64

	failMarkReady   error // returned by MarkDocumentReady, row unchanged
	readyThenErr    bool  // MarkDocumentReady commits, then reports an error
	failDeleteFirst error // returned by the next DeleteDocument call only
}

func newFakeStore(ev *events) *fakeStore {
	return &fakeStore{ev: ev, nextID: 100, docs: map[int64]*models.Document{}, version: map[int64]int64{}}
}

// put stores a document as it is, for test setup.
func (f *fakeStore) put(d models.Document) *models.Document {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	d.ID = f.nextID
	if d.UploadDate.IsZero() {
		d.UploadDate = time.Now()
	}
	d.Legacy = d.ContentHash == ""
	f.docs[d.ID] = &d
	return &d
}

func (f *fakeStore) status(id int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.docs[id]; ok {
		return d.Status
	}
	return ""
}

func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.docs)
}

func (f *fakeStore) ReserveDocument(_ context.Context, d store.NewDocument, maxUserChunks int) (*models.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	used := 0
	for _, x := range f.docs {
		if x.UserID != d.UserID {
			continue
		}
		if x.Status == models.DocumentIndexing {
			return nil, store.ErrUploadInProgress
		}
	}
	for _, x := range f.docs {
		if x.UserID == d.UserID && x.ContentHash == d.ContentHash && x.Status != models.DocumentFailed {
			return nil, &store.DuplicateError{Existing: *x}
		}
		if x.UserID == d.UserID && x.Status != models.DocumentFailed {
			used += x.ChunkCount
		}
	}
	if used+d.ChunkCount > maxUserChunks {
		return nil, store.ErrQuotaExceeded
	}
	f.nextID++
	doc := &models.Document{
		ID: f.nextID, Filename: d.Filename, UserID: d.UserID, FileType: d.FileType,
		ChunkCount: d.ChunkCount, UploadDate: time.Now(), Status: models.DocumentIndexing,
		ContentHash: d.ContentHash, SizeBytes: d.SizeBytes,
	}
	f.docs[doc.ID] = doc
	f.ev.add("reserve")
	c := *doc
	return &c, nil
}

func (f *fakeStore) MarkDocumentReady(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failMarkReady != nil {
		return f.failMarkReady
	}
	d, ok := f.docs[id]
	if !ok || d.Status != models.DocumentIndexing {
		return store.ErrNotFound
	}
	d.Status = models.DocumentReady
	f.version[d.UserID]++
	f.ev.add("ready")
	if f.readyThenErr {
		return errors.New("commit outcome unknown: timeout")
	}
	return nil
}

func (f *fakeStore) MarkDocumentFailed(_ context.Context, id int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.Status != models.DocumentIndexing {
		return false, nil
	}
	d.Status = models.DocumentFailed
	f.ev.add("failed")
	return true, nil
}

func (f *fakeStore) DeleteFailedDocument(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.docs[id]; ok && d.Status == models.DocumentFailed {
		delete(f.docs, id)
		f.ev.add("delete-row")
	}
	return nil
}

func (f *fakeStore) GetReadyDocument(_ context.Context, id, userID int64) (*models.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.UserID != userID || d.Status != models.DocumentReady {
		return nil, store.ErrNotFound
	}
	c := *d
	return &c, nil
}

func (f *fakeStore) DeleteDocument(_ context.Context, id, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failDeleteFirst; err != nil {
		f.failDeleteFirst = nil
		return err
	}
	d, ok := f.docs[id]
	if !ok || d.UserID != userID || d.Status != models.DocumentReady {
		return store.ErrNotFound
	}
	delete(f.docs, id)
	f.version[userID]++
	f.ev.add("delete-row")
	return nil
}

func (f *fakeStore) ListDocuments(_ context.Context, userID int64) ([]models.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []models.Document{}
	for _, d := range f.docs {
		if d.UserID == userID && d.Status == models.DocumentReady {
			out = append(out, *d)
		}
	}
	return out, nil
}

func (f *fakeStore) FailStaleUploads(_ context.Context, olderThan time.Duration) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, d := range f.docs {
		if d.Status == models.DocumentIndexing && time.Since(d.UploadDate) > olderThan {
			d.Status = models.DocumentFailed
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) FailedDocuments(_ context.Context, limit int) ([]models.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []models.Document
	for _, d := range f.docs {
		if d.Status == models.DocumentFailed && len(out) < limit {
			out = append(out, *d)
		}
	}
	return out, nil
}

// fakeVectors stores points in memory and deletes by owner and document, as
// the Qdrant filter does.
type fakeVectors struct {
	mu         sync.Mutex
	ev         *events
	points     map[string]Point
	failUpsert error
	failDelete error
	onUpsert   func(ctx context.Context) error // runs instead of storing when set
}

func newFakeVectors(ev *events) *fakeVectors {
	return &fakeVectors{ev: ev, points: map[string]Point{}}
}

func (f *fakeVectors) Upsert(ctx context.Context, pts []Point) error {
	if f.onUpsert != nil {
		if err := f.onUpsert(ctx); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUpsert != nil {
		return f.failUpsert
	}
	for _, p := range pts {
		f.points[p.ID] = p
	}
	f.ev.add("upsert")
	return nil
}

func (f *fakeVectors) DeleteDocument(_ context.Context, userID, documentID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDelete != nil {
		return f.failDelete
	}
	for id, p := range f.points {
		meta := p.Payload["metadata"].(map[string]any)
		if meta["user_id"] == userID && meta["document_id"] == documentID {
			delete(f.points, id)
		}
	}
	f.ev.add("delete-points")
	return nil
}

func (f *fakeVectors) ofDocument(documentID int64) []Point {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Point
	for _, p := range f.points {
		if p.Payload["metadata"].(map[string]any)["document_id"] == documentID {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Point) int {
		return a.Payload["metadata"].(map[string]any)["chunk_index"].(int) - b.Payload["metadata"].(map[string]any)["chunk_index"].(int)
	})
	return out
}

// fakeEmbedder returns a one-number vector per text.
type fakeEmbedder struct {
	mu    sync.Mutex
	calls int
	err   error
	block bool // wait for the context to end, then fail with its error
}

func (f *fakeEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{float32(i)}
	}
	return out, nil
}

func (f *fakeEmbedder) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type harness struct {
	ev      *events
	store   *fakeStore
	vectors *fakeVectors
	emb     *fakeEmbedder
	svc     *Service
}

func newHarness(pdf PDFExtractor) *harness { return newHarnessLimit(pdf, 0) }

// newHarnessLimit builds the service with maxChunks as its per-document
// limit (0: the default).
func newHarnessLimit(pdf PDFExtractor, maxChunks int) *harness {
	ev := &events{}
	h := &harness{ev: ev, store: newFakeStore(ev), vectors: newFakeVectors(ev), emb: &fakeEmbedder{}}
	h.svc = NewService(h.store, h.emb, h.vectors, pdf, maxChunks, slog.New(slog.DiscardHandler))
	return h
}

// paragraphs returns n paragraphs that the chunker puts in n chunks.
func paragraphs(n int) string { return strings.Repeat(strings.Repeat("a", 990)+"\n\n", n) }

const sampleText = "First paragraph about retries.\n\nSecond paragraph about backoff."

func TestUpload_Text(t *testing.T) {
	h := newHarness(nil)
	doc, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: `..\notes.txt`, Data: []byte(sampleText)})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if doc.Filename != "notes.txt" || doc.FileType != "txt" || doc.ChunkCount != 1 || doc.UserID != 7 {
		t.Errorf("document = %+v", doc)
	}
	if got := h.store.status(doc.ID); got != models.DocumentReady {
		t.Errorf("status = %q, want ready", got)
	}
	pts := h.vectors.ofDocument(doc.ID)
	if len(pts) != 1 {
		t.Fatalf("%d points, want 1", len(pts))
	}
	p := pts[0]
	if p.ID != pointID(doc.ID, 0) {
		t.Errorf("point id = %s, want pointID(%d, 0)", p.ID, doc.ID)
	}
	if p.Payload["page_content"] != sampleText {
		t.Errorf("page_content = %q", p.Payload["page_content"])
	}
	meta := p.Payload["metadata"].(map[string]any)
	want := map[string]any{
		"user_id": int64(7), "document_id": doc.ID, "filename": "notes.txt", "file_type": "txt",
		"chunk_index": 0, "upload_date": doc.UploadDate.UTC().Format(time.RFC3339),
	}
	for k, v := range want {
		if meta[k] != v {
			t.Errorf("metadata[%s] = %#v, want %#v", k, meta[k], v)
		}
	}
	if _, ok := meta["page"]; ok {
		t.Errorf("a text file's chunk has a page: %v", meta["page"])
	}
	if len(p.Vector) != 1 {
		t.Errorf("vector = %v", p.Vector)
	}
}

func TestUpload_PDFPages(t *testing.T) {
	h := newHarness(stubPDF{pages: []string{"Text of page one.", "", "Text of page three."}})
	doc, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "report.pdf", Data: []byte("%PDF-1.4 ...")})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	pts := h.vectors.ofDocument(doc.ID)
	if len(pts) != 2 || doc.ChunkCount != 2 {
		t.Fatalf("%d points, chunk_count %d; want 2 and 2", len(pts), doc.ChunkCount)
	}
	for i, wantPage := range []int{1, 3} {
		meta := pts[i].Payload["metadata"].(map[string]any)
		if meta["page"] != wantPage || meta["chunk_index"] != i {
			t.Errorf("point %d: page %v, chunk_index %v; want %d, %d", i, meta["page"], meta["chunk_index"], wantPage, i)
		}
	}
}

func TestUpload_Rejections(t *testing.T) {
	tooLong := paragraphs(DefaultMaxChunksPerDoc + 1)
	tests := []struct {
		name     string
		filename string
		data     string
		pdf      PDFExtractor
		setup    func(s *fakeStore)
		wantErr  error
	}{
		{name: "unsupported type", filename: "a.docx", data: "PK", wantErr: ErrUnsupportedType},
		{name: "pdf without the signature", filename: "a.pdf", data: "hello", wantErr: ErrUnsupportedType},
		{name: "empty file", filename: "a.txt", data: "", wantErr: ErrEmptyFile},
		{name: "invalid UTF-8", filename: "a.txt", data: "caf\xe9", wantErr: ErrInvalidText},
		{name: "blank text", filename: "a.md", data: "  \n ", wantErr: ErrNoText},
		{name: "scanned pdf", filename: "a.pdf", data: "%PDF-", pdf: stubPDF{pages: []string{"", ""}}, wantErr: ErrNoText},
		{name: "unreadable pdf", filename: "a.pdf", data: "%PDF-", pdf: stubPDF{err: ErrUnreadablePDF}, wantErr: ErrUnreadablePDF},
		{name: "too many chunks", filename: "a.txt", data: tooLong, wantErr: ErrTooManyChunks},
		{
			name: "upload in progress", filename: "a.txt", data: sampleText, wantErr: ErrUploadInProgress,
			setup: func(s *fakeStore) {
				s.put(models.Document{UserID: 7, Status: models.DocumentIndexing, ContentHash: "other", ChunkCount: 1})
			},
		},
		{
			name: "quota", filename: "a.txt", data: sampleText, wantErr: ErrQuotaExceeded,
			setup: func(s *fakeStore) {
				s.put(models.Document{UserID: 7, Status: models.DocumentReady, ContentHash: "big", ChunkCount: MaxChunksPerUser})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(tt.pdf)
			if tt.setup != nil {
				tt.setup(h.store)
			}
			before := h.store.count()
			_, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: tt.filename, Data: []byte(tt.data)})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if h.emb.callCount() != 0 {
				t.Errorf("embedder called %d times, want 0", h.emb.callCount())
			}
			if h.store.count() != before {
				t.Errorf("rows %d -> %d, want unchanged", before, h.store.count())
			}
			if len(h.vectors.points) != 0 {
				t.Errorf("%d points written", len(h.vectors.points))
			}
		})
	}
}

func TestUpload_Duplicate(t *testing.T) {
	h := newHarness(nil)
	first, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.txt", Data: []byte(sampleText)})
	if err != nil {
		t.Fatalf("first Upload: %v", err)
	}
	_, err = h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "copy.txt", Data: []byte(sampleText)})
	dup, ok := errors.AsType[*DuplicateError](err)
	if !ok {
		t.Fatalf("err = %v, want *DuplicateError", err)
	}
	if dup.Existing.ID != first.ID || dup.Existing.Filename != "a.txt" {
		t.Errorf("existing = %+v, want document %d a.txt", dup.Existing, first.ID)
	}
	if h.emb.callCount() != 1 {
		t.Errorf("embedder called %d times, want 1 (the first upload only)", h.emb.callCount())
	}
}

func TestUpload_FailureRollsBack(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name         string
		setup        func(h *harness)
		wantUpstream bool
	}{
		{name: "embedding fails", setup: func(h *harness) { h.emb.err = boom }, wantUpstream: true},
		{name: "upsert fails", setup: func(h *harness) { h.vectors.failUpsert = boom }, wantUpstream: true},
		{name: "marking ready fails", setup: func(h *harness) { h.store.failMarkReady = boom }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(nil)
			tt.setup(h)
			_, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.txt", Data: []byte(sampleText)})
			if err == nil {
				t.Fatal("err = nil, want a failure")
			}
			if errors.Is(err, ErrUpstream) != tt.wantUpstream {
				t.Errorf("errors.Is(err, ErrUpstream) = %v, want %v (err %v)", !tt.wantUpstream, tt.wantUpstream, err)
			}
			if h.store.count() != 0 {
				t.Errorf("%d rows left, want 0", h.store.count())
			}
			if len(h.vectors.points) != 0 {
				t.Errorf("%d points left, want 0", len(h.vectors.points))
			}
			ev := h.ev.all()
			fi, pi, ri := slices.Index(ev, "failed"), slices.Index(ev, "delete-points"), slices.Index(ev, "delete-row")
			if fi < 0 || pi < fi || ri < pi {
				t.Errorf("events = %v, want failed, then delete-points, then delete-row", ev)
			}
		})
	}
}

func TestUpload_ReadyCommittedDespiteError(t *testing.T) {
	h := newHarness(nil)
	h.store.readyThenErr = true
	_, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.txt", Data: []byte(sampleText)})
	if err == nil {
		t.Fatal("err = nil, want the reported error")
	}
	docs, _ := h.store.ListDocuments(t.Context(), 7)
	if len(docs) != 1 {
		t.Fatalf("%d ready documents, want 1", len(docs))
	}
	if got := len(h.vectors.ofDocument(docs[0].ID)); got != 1 {
		t.Errorf("%d points, want 1: a ready document must keep its chunks", got)
	}
}

func TestUpload_ClientGoneStillRollsBack(t *testing.T) {
	h := newHarness(nil)
	ctx, cancel := context.WithCancel(t.Context())
	h.vectors.onUpsert = func(context.Context) error {
		cancel() // the client disconnects mid-upload
		return context.Canceled
	}
	_, err := h.svc.Upload(ctx, Upload{UserID: 7, Filename: "a.txt", Data: []byte(sampleText)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if h.store.count() != 0 {
		t.Errorf("%d rows left, want 0", h.store.count())
	}
	if !slices.Contains(h.ev.all(), "delete-points") {
		t.Errorf("events = %v, want the chunks deleted", h.ev.all())
	}
}

func TestUpload_Deadline(t *testing.T) {
	h := newHarness(nil)
	h.emb.block = true
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := h.svc.Upload(ctx, Upload{UserID: 7, Filename: "a.txt", Data: []byte(sampleText)})
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUpstream) {
		t.Errorf("err = %v, want context.DeadlineExceeded and not ErrUpstream", err)
	}
	if h.store.count() != 0 {
		t.Errorf("%d rows left, want 0", h.store.count())
	}
}

func TestDelete(t *testing.T) {
	setup := func(t *testing.T) (*harness, *models.Document) {
		h := newHarness(nil)
		doc, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.txt", Data: []byte(sampleText)})
		if err != nil {
			t.Fatalf("Upload: %v", err)
		}
		return h, doc
	}

	t.Run("chunks first, then the row", func(t *testing.T) {
		h, doc := setup(t)
		if err := h.svc.Delete(t.Context(), 7, doc.ID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		ev := h.ev.all()
		pi, ri := slices.Index(ev, "delete-points"), slices.Index(ev, "delete-row")
		if pi < 0 || ri < pi {
			t.Errorf("events = %v, want delete-points before delete-row", ev)
		}
		if h.store.count() != 0 || len(h.vectors.points) != 0 {
			t.Errorf("rows %d, points %d; want 0, 0", h.store.count(), len(h.vectors.points))
		}
	})

	t.Run("another user's document", func(t *testing.T) {
		h, doc := setup(t)
		if err := h.svc.Delete(t.Context(), 8, doc.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
		if len(h.vectors.ofDocument(doc.ID)) != 1 {
			t.Error("chunks deleted through another user")
		}
	})

	t.Run("legacy document", func(t *testing.T) {
		h := newHarness(nil)
		legacy := h.store.put(models.Document{UserID: 7, Status: models.DocumentReady, ChunkCount: 3})
		if err := h.svc.Delete(t.Context(), 7, legacy.ID); !errors.Is(err, ErrLegacy) {
			t.Errorf("err = %v, want ErrLegacy", err)
		}
		if h.store.status(legacy.ID) != models.DocumentReady || slices.Contains(h.ev.all(), "delete-points") {
			t.Errorf("legacy document touched: status %q, events %v", h.store.status(legacy.ID), h.ev.all())
		}
	})

	t.Run("vector store fails, then the retry works", func(t *testing.T) {
		h, doc := setup(t)
		h.vectors.failDelete = errors.New("qdrant down")
		if err := h.svc.Delete(t.Context(), 7, doc.ID); !errors.Is(err, ErrUpstream) {
			t.Fatalf("err = %v, want ErrUpstream", err)
		}
		if h.store.status(doc.ID) != models.DocumentReady {
			t.Fatalf("row status = %q after a failed delete, want ready", h.store.status(doc.ID))
		}
		h.vectors.failDelete = nil
		if err := h.svc.Delete(t.Context(), 7, doc.ID); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if h.store.count() != 0 {
			t.Error("row still there after the retry")
		}
	})

	t.Run("row deletion fails, the retry works", func(t *testing.T) {
		h, doc := setup(t)
		h.store.failDeleteFirst = errors.New("db down")
		if err := h.svc.Delete(t.Context(), 7, doc.ID); err == nil {
			t.Fatal("err = nil, want the database error")
		}
		if err := h.svc.Delete(t.Context(), 7, doc.ID); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if h.store.count() != 0 {
			t.Error("row still there after the retry")
		}
	})
}

func TestSweep(t *testing.T) {
	h := newHarness(nil)
	old := time.Now().Add(-10 * time.Minute)
	stale := h.store.put(models.Document{UserID: 7, Status: models.DocumentIndexing, ContentHash: "s", UploadDate: old})
	fresh := h.store.put(models.Document{UserID: 8, Status: models.DocumentIndexing, ContentHash: "f"})
	h.vectors.points[pointID(stale.ID, 0)] = Point{ID: pointID(stale.ID, 0), Payload: map[string]any{
		"metadata": map[string]any{"user_id": int64(7), "document_id": stale.ID, "chunk_index": 0},
	}}

	if err := h.svc.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if got := h.store.status(stale.ID); got != "" {
		t.Errorf("stale row status = %q, want removed", got)
	}
	if len(h.vectors.ofDocument(stale.ID)) != 0 {
		t.Error("stale chunks left")
	}
	if got := h.store.status(fresh.ID); got != models.DocumentIndexing {
		t.Errorf("fresh row status = %q, want indexing", got)
	}

	// While Qdrant fails, a failed row waits for the next sweep.
	failed := h.store.put(models.Document{UserID: 9, Status: models.DocumentFailed, ContentHash: "x"})
	h.vectors.failDelete = errors.New("qdrant down")
	if err := h.svc.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if got := h.store.status(failed.ID); got != models.DocumentFailed {
		t.Errorf("row status = %q while Qdrant fails, want failed", got)
	}
}

func TestNewService_MaxChunksPerDocument(t *testing.T) {
	tests := []struct{ give, want int }{
		{give: 0, want: 250},
		{give: -1, want: 250},
		{give: 3, want: 3},
		{give: 5000, want: 5000},
		{give: 5001, want: 5000}, // no document can outgrow the user's quota
	}
	for _, tt := range tests {
		svc := NewService(nil, nil, nil, nil, tt.give, slog.New(slog.DiscardHandler))
		if got := svc.MaxChunksPerDocument(); got != tt.want {
			t.Errorf("NewService(..., %d): limit %d, want %d", tt.give, got, tt.want)
		}
	}
}

func TestUpload_ChunkLimit(t *testing.T) {
	t.Run("at the limit", func(t *testing.T) {
		h := newHarnessLimit(nil, 3)
		doc, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.txt", Data: []byte(paragraphs(3))})
		if err != nil {
			t.Fatalf("Upload: %v", err)
		}
		if doc.ChunkCount != 3 {
			t.Errorf("chunk count %d, want 3", doc.ChunkCount)
		}
	})

	t.Run("over the limit", func(t *testing.T) {
		h := newHarnessLimit(nil, 3)
		_, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.txt", Data: []byte(paragraphs(4))})
		tooMany, ok := errors.AsType[*TooManyChunksError](err)
		if !ok {
			t.Fatalf("err = %v, want *TooManyChunksError", err)
		}
		if tooMany.Limit != 3 {
			t.Errorf("limit %d, want 3", tooMany.Limit)
		}
		if !errors.Is(err, ErrTooManyChunks) {
			t.Error("errors.Is(err, ErrTooManyChunks) = false")
		}
		if want := "more than 3 chunks"; !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not contain %q", err.Error(), want)
		}
		if h.emb.callCount() != 0 || h.store.count() != 0 {
			t.Errorf("embedder calls %d, rows %d; want 0, 0", h.emb.callCount(), h.store.count())
		}
	})

	t.Run("the PDF text budget follows the limit", func(t *testing.T) {
		pdf := &recordingPDF{stubPDF: stubPDF{pages: []string{"some text"}}}
		h := newHarnessLimit(pdf, 3)
		if _, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.pdf", Data: []byte("%PDF-")}); err != nil {
			t.Fatalf("Upload: %v", err)
		}
		if pdf.maxRunes != 6000 { // 2 x 3 chunks x 1000 runes
			t.Errorf("text budget %d, want 6000", pdf.maxRunes)
		}
	})

	t.Run("a PDF over the budget names the limit", func(t *testing.T) {
		h := newHarnessLimit(stubPDF{err: ErrTooManyChunks}, 3)
		_, err := h.svc.Upload(t.Context(), Upload{UserID: 7, Filename: "a.pdf", Data: []byte("%PDF-")})
		if tooMany, ok := errors.AsType[*TooManyChunksError](err); !ok || tooMany.Limit != 3 {
			t.Errorf("err = %v, want *TooManyChunksError with limit 3", err)
		}
	})
}
