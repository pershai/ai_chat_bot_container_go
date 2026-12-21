package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

// newUser creates a fresh user for a test.
func newUser(t *testing.T, st *Store) int64 {
	t.Helper()
	u, err := st.CreateUser(context.Background(), fmt.Sprintf("doc-user-%d", time.Now().UnixNano()), "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u.ID
}

func newDoc(userID int64, hash string, chunks int) NewDocument {
	return NewDocument{
		UserID: userID, Filename: "report.pdf", FileType: "pdf",
		ContentHash: hash, SizeBytes: 1234, ChunkCount: chunks,
	}
}

// docStatus reads a row's status straight from the table ("" when the row is gone).
func docStatus(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var status string
	err := st.pool.QueryRow(context.Background(), `SELECT status FROM documents WHERE id = $1`, id).Scan(&status)
	if err != nil {
		return ""
	}
	return status
}

func docsVersion(t *testing.T, st *Store, userID int64) int64 {
	t.Helper()
	var v int64
	if err := st.pool.QueryRow(context.Background(), `SELECT docs_version FROM users WHERE id = $1`, userID).Scan(&v); err != nil {
		t.Fatalf("read docs_version: %v", err)
	}
	return v
}

// readyDoc reserves a document and marks it ready.
func readyDoc(t *testing.T, st *Store, d NewDocument) *models.Document {
	t.Helper()
	ctx := context.Background()
	doc, err := st.ReserveDocument(ctx, d, 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}
	if err := st.MarkDocumentReady(ctx, doc.ID); err != nil {
		t.Fatalf("MarkDocumentReady: %v", err)
	}
	return doc
}

func TestReserveDocument(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	t.Run("inserts an indexing row", func(t *testing.T) {
		uid := newUser(t, st)
		doc, err := st.ReserveDocument(ctx, newDoc(uid, "h1", 7), 5000)
		if err != nil {
			t.Fatalf("ReserveDocument: %v", err)
		}
		if doc.ID == 0 || doc.UserID != uid || doc.Filename != "report.pdf" || doc.FileType != "pdf" || doc.ChunkCount != 7 {
			t.Errorf("document = %+v", doc)
		}
		if doc.UploadDate.IsZero() {
			t.Error("upload_date not set")
		}
		if got := docStatus(t, st, doc.ID); got != models.DocumentIndexing {
			t.Errorf("status = %q, want %q", got, models.DocumentIndexing)
		}
	})

	t.Run("second upload while one is indexing", func(t *testing.T) {
		uid := newUser(t, st)
		if _, err := st.ReserveDocument(ctx, newDoc(uid, "a", 1), 5000); err != nil {
			t.Fatalf("first: %v", err)
		}
		_, err := st.ReserveDocument(ctx, newDoc(uid, "b", 1), 5000)
		if !errors.Is(err, ErrUploadInProgress) {
			t.Errorf("second: err = %v, want ErrUploadInProgress", err)
		}
	})

	t.Run("same content as a ready document", func(t *testing.T) {
		uid := newUser(t, st)
		first := readyDoc(t, st, newDoc(uid, "same", 3))
		_, err := st.ReserveDocument(ctx, newDoc(uid, "same", 3), 5000)
		var dup *DuplicateError
		if !errors.As(err, &dup) {
			t.Fatalf("err = %v, want *DuplicateError", err)
		}
		if dup.Existing.ID != first.ID {
			t.Errorf("existing id = %d, want %d", dup.Existing.ID, first.ID)
		}
	})

	t.Run("same content as a failed upload is allowed", func(t *testing.T) {
		uid := newUser(t, st)
		doc, err := st.ReserveDocument(ctx, newDoc(uid, "again", 3), 5000)
		if err != nil {
			t.Fatalf("first: %v", err)
		}
		if _, err := st.MarkDocumentFailed(ctx, doc.ID); err != nil {
			t.Fatalf("MarkDocumentFailed: %v", err)
		}
		if _, err := st.ReserveDocument(ctx, newDoc(uid, "again", 3), 5000); err != nil {
			t.Errorf("retry after failure: err = %v, want nil", err)
		}
	})

	t.Run("same content for another user is allowed", func(t *testing.T) {
		readyDoc(t, st, newDoc(newUser(t, st), "shared", 3))
		if _, err := st.ReserveDocument(ctx, newDoc(newUser(t, st), "shared", 3), 5000); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})

	t.Run("quota counts ready chunks, not failed ones", func(t *testing.T) {
		uid := newUser(t, st)
		readyDoc(t, st, newDoc(uid, "r", 60))
		failed, err := st.ReserveDocument(ctx, newDoc(uid, "f", 30), 100)
		if err != nil {
			t.Fatalf("reserve: %v", err)
		}
		if _, err := st.MarkDocumentFailed(ctx, failed.ID); err != nil {
			t.Fatalf("MarkDocumentFailed: %v", err)
		}
		// 60 ready + 40 new = 100: at the limit, allowed.
		ok, err := st.ReserveDocument(ctx, newDoc(uid, "n", 40), 100)
		if err != nil {
			t.Fatalf("at the limit: err = %v, want nil", err)
		}
		if _, err := st.MarkDocumentFailed(ctx, ok.ID); err != nil {
			t.Fatalf("MarkDocumentFailed: %v", err)
		}
		// 60 ready + 41 new = 101: over.
		if _, err := st.ReserveDocument(ctx, newDoc(uid, "o", 41), 100); !errors.Is(err, ErrQuotaExceeded) {
			t.Errorf("over the limit: err = %v, want ErrQuotaExceeded", err)
		}
	})

	t.Run("unknown user", func(t *testing.T) {
		if _, err := st.ReserveDocument(ctx, newDoc(-1, "x", 1), 5000); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	})
}

func TestReserveDocument_Concurrent(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	uid := newUser(t, st)

	const n = 5
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			// Same content and a quota that fits only one: every way to win twice is covered.
			_, errs[i] = st.ReserveDocument(ctx, newDoc(uid, "race", 60), 100)
		})
	}
	close(start)
	wg.Wait()

	wins := 0
	for i, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrUploadInProgress):
		default:
			t.Errorf("reserve %d: unexpected error %v", i, err)
		}
	}
	if wins != 1 {
		t.Errorf("%d reservations succeeded, want exactly 1", wins)
	}
	var rows int
	if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM documents WHERE user_id = $1`, uid).Scan(&rows); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 1 {
		t.Errorf("%d rows, want 1", rows)
	}
}

func TestMarkDocumentReady(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	uid := newUser(t, st)

	doc, err := st.ReserveDocument(ctx, newDoc(uid, "m", 2), 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}
	before := docsVersion(t, st, uid)
	if err := st.MarkDocumentReady(ctx, doc.ID); err != nil {
		t.Fatalf("MarkDocumentReady: %v", err)
	}
	if got := docStatus(t, st, doc.ID); got != models.DocumentReady {
		t.Errorf("status = %q, want ready", got)
	}
	if got := docsVersion(t, st, uid); got != before+1 {
		t.Errorf("docs_version = %d, want %d", got, before+1)
	}

	// No longer indexing: nothing changes.
	if err := st.MarkDocumentReady(ctx, doc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second call: err = %v, want ErrNotFound", err)
	}
	if got := docsVersion(t, st, uid); got != before+1 {
		t.Errorf("docs_version after the second call = %d, want %d", got, before+1)
	}
}

func TestMarkDocumentFailed(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	uid := newUser(t, st)

	ready := readyDoc(t, st, newDoc(uid, "ready", 2))
	changed, err := st.MarkDocumentFailed(ctx, ready.ID)
	if err != nil || changed {
		t.Errorf("ready row: changed = %v, err = %v; want false, nil", changed, err)
	}
	if got := docStatus(t, st, ready.ID); got != models.DocumentReady {
		t.Errorf("ready row status = %q, want ready", got)
	}

	indexing, err := st.ReserveDocument(ctx, newDoc(uid, "indexing", 2), 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}
	changed, err = st.MarkDocumentFailed(ctx, indexing.ID)
	if err != nil || !changed {
		t.Errorf("indexing row: changed = %v, err = %v; want true, nil", changed, err)
	}
	if got := docStatus(t, st, indexing.ID); got != models.DocumentFailed {
		t.Errorf("status = %q, want failed", got)
	}
}

func TestDeleteDocument(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	alice, bob := newUser(t, st), newUser(t, st)

	doc := readyDoc(t, st, newDoc(alice, "del", 2))

	if err := st.DeleteDocument(ctx, doc.ID, bob); !errors.Is(err, ErrNotFound) {
		t.Errorf("another user's document: err = %v, want ErrNotFound", err)
	}
	if got := docStatus(t, st, doc.ID); got != models.DocumentReady {
		t.Fatalf("row after a foreign delete: status = %q, want ready", got)
	}
	if _, err := st.GetReadyDocument(ctx, doc.ID, bob); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetReadyDocument by another user: err = %v, want ErrNotFound", err)
	}

	before := docsVersion(t, st, alice)
	if err := st.DeleteDocument(ctx, doc.ID, alice); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}
	if got := docStatus(t, st, doc.ID); got != "" {
		t.Errorf("row still there with status %q", got)
	}
	if got := docsVersion(t, st, alice); got != before+1 {
		t.Errorf("docs_version = %d, want %d", got, before+1)
	}
	if err := st.DeleteDocument(ctx, doc.ID, alice); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: err = %v, want ErrNotFound", err)
	}

	indexing, err := st.ReserveDocument(ctx, newDoc(alice, "idx", 2), 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}
	if err := st.DeleteDocument(ctx, indexing.ID, alice); !errors.Is(err, ErrNotFound) {
		t.Errorf("indexing document: err = %v, want ErrNotFound", err)
	}
}

func TestListDocumentsAndStats(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	uid := newUser(t, st)

	// A row as the Python version left it: no hash, no status given.
	var legacyID int64
	err := st.pool.QueryRow(ctx,
		`INSERT INTO documents (filename, user_id, file_type, chunk_count) VALUES ('old.pdf', $1, 'pdf', 4) RETURNING id`,
		uid).Scan(&legacyID)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	ready := readyDoc(t, st, newDoc(uid, "ok", 3))
	failed, err := st.ReserveDocument(ctx, newDoc(uid, "bad", 3), 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}
	if _, err := st.MarkDocumentFailed(ctx, failed.ID); err != nil {
		t.Fatalf("MarkDocumentFailed: %v", err)
	}
	if _, err := st.ReserveDocument(ctx, newDoc(uid, "busy", 3), 5000); err != nil { // stays indexing
		t.Fatalf("ReserveDocument: %v", err)
	}

	docs, err := st.ListDocuments(ctx, uid)
	if err != nil {
		t.Fatalf("ListDocuments: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("listed %d documents, want 2 (ready + legacy): %+v", len(docs), docs)
	}
	if docs[0].ID != ready.ID || docs[0].Legacy {
		t.Errorf("first = %+v, want the new ready document, not legacy", docs[0])
	}
	if docs[1].ID != legacyID || !docs[1].Legacy || docs[1].ChunkCount != 4 {
		t.Errorf("second = %+v, want the legacy document with 4 chunks", docs[1])
	}

	got, err := st.GetReadyDocument(ctx, legacyID, uid)
	if err != nil || !got.Legacy {
		t.Errorf("GetReadyDocument(legacy) = %+v, %v; want legacy", got, err)
	}

	count, version, err := st.DocumentStats(ctx, uid)
	if err != nil {
		t.Fatalf("DocumentStats: %v", err)
	}
	if count != 2 {
		t.Errorf("count = %d, want 2", count)
	}
	if version != 1 { // one MarkDocumentReady
		t.Errorf("version = %d, want 1", version)
	}
	if _, _, err := st.DocumentStats(ctx, -1); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown user: err = %v, want ErrNotFound", err)
	}

	empty, err := st.ListDocuments(ctx, newUser(t, st))
	if err != nil || len(empty) != 0 {
		t.Errorf("user without documents: %v, %v", empty, err)
	}
}

func TestSweepQueries(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	uid := newUser(t, st)

	stale, err := st.ReserveDocument(ctx, newDoc(uid, "stale", 1), 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE documents SET upload_date = now() - interval '10 minutes' WHERE id = $1`, stale.ID); err != nil {
		t.Fatalf("age the row: %v", err)
	}
	fresh, err := st.ReserveDocument(ctx, newDoc(newUser(t, st), "fresh", 1), 5000)
	if err != nil {
		t.Fatalf("ReserveDocument: %v", err)
	}

	n, err := st.FailStaleUploads(ctx, 4*time.Minute)
	if err != nil {
		t.Fatalf("FailStaleUploads: %v", err)
	}
	if n < 1 {
		t.Errorf("FailStaleUploads changed %d rows, want at least 1", n)
	}
	if got := docStatus(t, st, stale.ID); got != models.DocumentFailed {
		t.Errorf("stale row status = %q, want failed", got)
	}
	if got := docStatus(t, st, fresh.ID); got != models.DocumentIndexing {
		t.Errorf("fresh row status = %q, want indexing", got)
	}

	failed, err := st.FailedDocuments(ctx, 1000)
	if err != nil {
		t.Fatalf("FailedDocuments: %v", err)
	}
	found := false
	for _, d := range failed {
		if d.ID == stale.ID {
			found = d.UserID == uid
		}
		if d.ID == fresh.ID {
			t.Errorf("FailedDocuments returned the fresh indexing row")
		}
	}
	if !found {
		t.Errorf("FailedDocuments did not return the stale row with its owner: %+v", failed)
	}

	if err := st.DeleteFailedDocument(ctx, stale.ID); err != nil {
		t.Fatalf("DeleteFailedDocument: %v", err)
	}
	if got := docStatus(t, st, stale.ID); got != "" {
		t.Errorf("row still there with status %q", got)
	}
	ready := readyDoc(t, st, newDoc(uid, "keep", 1))
	if err := st.DeleteFailedDocument(ctx, ready.ID); err != nil {
		t.Fatalf("DeleteFailedDocument(ready): %v", err)
	}
	if got := docStatus(t, st, ready.ID); got != models.DocumentReady {
		t.Errorf("DeleteFailedDocument removed a ready row (status now %q)", got)
	}
}

func TestMigrate_Idempotent(t *testing.T) {
	st := testStore(t) // migrates once
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}
