package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/chat"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/ingest"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
)

// fakeDocuments records what reached the service and answers with err.
type fakeDocuments struct {
	mu       sync.Mutex
	uploads  []ingest.Upload
	deletes  [][2]int64 // user id, document id
	listed   []int64
	err      error
	docs     []models.Document
	uploaded *models.Document
}

func (f *fakeDocuments) Upload(_ context.Context, u ingest.Upload) (*models.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, u)
	if f.err != nil {
		return nil, f.err
	}
	if f.uploaded != nil {
		return f.uploaded, nil
	}
	return &models.Document{ID: 42, Filename: u.Filename, UserID: u.UserID, FileType: "pdf", ChunkCount: 3}, nil
}

func (f *fakeDocuments) List(_ context.Context, userID int64) ([]models.Document, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = append(f.listed, userID)
	if f.err != nil {
		return nil, f.err
	}
	return f.docs, nil
}

func (f *fakeDocuments) Delete(_ context.Context, userID, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, [2]int64{userID, id})
	return f.err
}

func (f *fakeDocuments) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uploads) + len(f.deletes) + len(f.listed)
}

// nopCache never has an entry.
type nopCache struct{}

func (nopCache) Get(context.Context, string) (string, bool)               { return "", false }
func (nopCache) Set(context.Context, string, string, time.Duration) error { return nil }

type docTestEnv struct {
	api    *API
	router http.Handler
	docs   *fakeDocuments
	token  string
}

func newDocTestEnv(t *testing.T) *docTestEnv {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	authSvc := auth.NewService(fakeUsers{"alice": 1}, "test-secret")
	chatSvc := chat.NewService(echoRunner{}, fakeConversations{}, nopCache{}, guard.NewDefault(guard.Config{}), log)
	docs := &fakeDocuments{}
	api := New(authSvc, chatSvc, nil, log, time.Minute).WithDocuments(docs)
	token, err := authSvc.CreateAccessToken("alice")
	if err != nil {
		t.Fatalf("CreateAccessToken: %v", err)
	}
	return &docTestEnv{api: api, router: api.Router(), docs: docs, token: token}
}

// multipartBody builds a form with the given parts; a part with a filename is
// a file part.
type formPart struct{ field, filename, content string }

func multipartBody(t *testing.T, parts ...formPart) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		var w io.Writer
		var err error
		if p.filename != "" {
			w, err = mw.CreateFormFile(p.field, p.filename)
		} else {
			w, err = mw.CreateFormField(p.field)
		}
		if err != nil {
			t.Fatalf("create part: %v", err)
		}
		_, _ = io.WriteString(w, p.content)
	}
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func (e *docTestEnv) do(t *testing.T, method, path string, body io.Reader, contentType string, withToken bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if withToken {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *docTestEnv) upload(t *testing.T, parts ...formPart) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := multipartBody(t, parts...)
	return e.do(t, http.MethodPost, "/documents", body, ct, true)
}

func detail(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return body.Detail
}

func TestDocuments_RequireAuth(t *testing.T) {
	e := newDocTestEnv(t)
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/documents"}, {http.MethodGet, "/documents"}, {http.MethodDelete, "/documents/1"},
	} {
		rec := e.do(t, r.method, r.path, nil, "", false)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: status %d, want 401", r.method, r.path, rec.Code)
		}
	}
	if e.docs.calls() != 0 {
		t.Errorf("service called %d times without a token", e.docs.calls())
	}
}

func TestUploadDocument_Created(t *testing.T) {
	e := newDocTestEnv(t)
	rec := e.upload(t, formPart{"file", "report.pdf", "%PDF-1.4 data"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc["id"] != float64(42) || doc["filename"] != "report.pdf" || doc["legacy"] != false {
		t.Errorf("body = %s", rec.Body)
	}
	for _, hidden := range []string{"Status", "status", "content_hash", "ContentHash"} {
		if _, ok := doc[hidden]; ok {
			t.Errorf("body exposes %q: %s", hidden, rec.Body)
		}
	}
	if len(e.docs.uploads) != 1 {
		t.Fatalf("%d uploads reached the service, want 1", len(e.docs.uploads))
	}
	u := e.docs.uploads[0]
	if u.UserID != 1 || u.Filename != "report.pdf" || string(u.Data) != "%PDF-1.4 data" {
		t.Errorf("upload = {user %d, %q, %q}", u.UserID, u.Filename, u.Data)
	}
}

func TestUploadDocument_Errors(t *testing.T) {
	existing := models.Document{ID: 7, Filename: "first.pdf", UserID: 1}
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantDetail string // "" = not checked
		wantRetry  bool
		wantDocID  float64
	}{
		{"unsupported type", ingest.ErrUnsupportedType, 415, ingest.ErrUnsupportedType.Error(), false, 0},
		{"empty", ingest.ErrEmptyFile, 422, ingest.ErrEmptyFile.Error(), false, 0},
		{"invalid text", ingest.ErrInvalidText, 422, ingest.ErrInvalidText.Error(), false, 0},
		{"no text", ingest.ErrNoText, 422, ingest.ErrNoText.Error(), false, 0},
		{"unreadable pdf, internals hidden", fmt.Errorf("%w: open: 3: incorrect format", ingest.ErrUnreadablePDF), 422, ingest.ErrUnreadablePDF.Error(), false, 0},
		{"too many chunks", ingest.ErrTooManyChunks, 422, ingest.ErrTooManyChunks.Error(), false, 0},
		{"too many chunks, with the limit", &ingest.TooManyChunksError{Limit: 250}, 422, "the document is too long: it would take more than 250 chunks of up to 1000 characters", false, 0},
		{"quota", ingest.ErrQuotaExceeded, 422, ingest.ErrQuotaExceeded.Error(), false, 0},
		{"upload in progress", ingest.ErrUploadInProgress, 429, ingest.ErrUploadInProgress.Error(), true, 0},
		{"duplicate", &ingest.DuplicateError{Existing: existing}, 409, "", false, 7},
		{"dependency failed", fmt.Errorf("%w: embed chunks: 503", ingest.ErrUpstream), 502, "", false, 0},
		{"deadline", fmt.Errorf("embed chunks: %w", context.DeadlineExceeded), 504, "", false, 0},
		{"anything else", errors.New("db down"), 500, "", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newDocTestEnv(t)
			e.docs.err = tt.err
			rec := e.upload(t, formPart{"file", "a.pdf", "%PDF-"})
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.wantDetail != "" {
				if got := detail(t, rec); got != tt.wantDetail {
					t.Errorf("detail = %q, want %q", got, tt.wantDetail)
				}
			}
			if strings.Contains(rec.Body.String(), "db down") || strings.Contains(rec.Body.String(), "incorrect format") {
				t.Errorf("body leaks an internal error: %s", rec.Body)
			}
			if got := rec.Header().Get("Retry-After") != ""; got != tt.wantRetry {
				t.Errorf("Retry-After present = %v, want %v", got, tt.wantRetry)
			}
			if tt.wantDocID != 0 {
				var body struct {
					Document map[string]any `json:"document"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				if body.Document["id"] != tt.wantDocID {
					t.Errorf("document in body = %v, want id %v", body.Document, tt.wantDocID)
				}
			}
		})
	}
}

func TestUploadDocument_BadRequests(t *testing.T) {
	e := newDocTestEnv(t)

	notMultipart := e.do(t, http.MethodPost, "/documents", strings.NewReader(`{"file":"x"}`), "application/json", true)
	wrongField := e.upload(t, formPart{"upload", "a.pdf", "%PDF-"})
	noFilename := e.upload(t, formPart{"file", "", "%PDF-"})
	twoParts := e.upload(t, formPart{"file", "a.pdf", "%PDF-"}, formPart{"note", "", "hi"})
	twoFiles := e.upload(t, formPart{"file", "a.pdf", "%PDF-"}, formPart{"file", "b.pdf", "%PDF-"})
	tooLarge := e.upload(t, formPart{"file", "big.txt", strings.Repeat("a", ingest.MaxFileBytes+1)})

	for name, tt := range map[string]struct {
		rec  *httptest.ResponseRecorder
		want int
	}{
		"not multipart":            {notMultipart, 400},
		"wrong field name":         {wrongField, 400},
		"file part without a name": {noFilename, 400},
		"an extra field":           {twoParts, 400},
		"two files":                {twoFiles, 400},
		"file over the limit":      {tooLarge, 413},
	} {
		if tt.rec.Code != tt.want {
			t.Errorf("%s: status = %d, want %d (body %s)", name, tt.rec.Code, tt.want, tt.rec.Body)
		}
	}
	if len(e.docs.uploads) != 0 {
		t.Errorf("%d bad requests reached the service", len(e.docs.uploads))
	}
}

func TestUploadDocument_GlobalCap(t *testing.T) {
	e := newDocTestEnv(t)
	for range cap(e.api.uploadSlots) {
		e.api.uploadSlots <- struct{}{}
	}
	rec := e.upload(t, formPart{"file", "a.pdf", "%PDF-"})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("status = %d, Retry-After %q; want 429 with Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
	if len(e.docs.uploads) != 0 {
		t.Error("upload reached the service while all slots were taken")
	}
	<-e.api.uploadSlots // one slot frees up
	if rec := e.upload(t, formPart{"file", "a.pdf", "%PDF-"}); rec.Code != http.StatusCreated {
		t.Errorf("after a slot freed: status = %d, want 201", rec.Code)
	}
	if got := len(e.api.uploadSlots); got != cap(e.api.uploadSlots)-1 {
		t.Errorf("slots taken after the upload = %d, want %d: the slot was not returned", got, cap(e.api.uploadSlots)-1)
	}
}

func TestListDocuments(t *testing.T) {
	e := newDocTestEnv(t)
	empty := e.do(t, http.MethodGet, "/documents", nil, "", true)
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Errorf("no documents: status %d, body %s; want 200 []", empty.Code, empty.Body)
	}
	e.docs.docs = []models.Document{{ID: 1, Filename: "a.pdf", Legacy: true}}
	rec := e.do(t, http.MethodGet, "/documents", nil, "", true)
	var docs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &docs); err != nil || len(docs) != 1 || docs[0]["legacy"] != true {
		t.Errorf("body = %s, err %v", rec.Body, err)
	}
	if e.docs.listed[0] != 1 {
		t.Errorf("listed for user %d, want 1", e.docs.listed[0])
	}
}

func TestDeleteDocument(t *testing.T) {
	tests := []struct {
		name string
		path string
		err  error
		want int
	}{
		{"deleted", "/documents/5", nil, 204},
		{"not found", "/documents/5", ingest.ErrNotFound, 404},
		{"legacy", "/documents/5", ingest.ErrLegacy, 409},
		{"vector store down", "/documents/5", fmt.Errorf("%w: delete chunks", ingest.ErrUpstream), 502},
		{"invalid id", "/documents/abc", nil, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newDocTestEnv(t)
			e.docs.err = tt.err
			rec := e.do(t, http.MethodDelete, tt.path, nil, "", true)
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d (body %s)", rec.Code, tt.want, rec.Body)
			}
			if tt.want == 204 {
				if rec.Body.Len() != 0 {
					t.Errorf("204 with a body: %s", rec.Body)
				}
				if len(e.docs.deletes) != 1 || e.docs.deletes[0] != [2]int64{1, 5} {
					t.Errorf("deletes = %v, want user 1, document 5", e.docs.deletes)
				}
			}
		})
	}
}

// TestUploadDocument_ReadDeadline runs a real server whose ReadTimeout is far
// shorter than the time the body takes to arrive: /documents extends its own
// deadline and accepts it, /chat does not.
func TestUploadDocument_ReadDeadline(t *testing.T) {
	e := newDocTestEnv(t)
	srv := httptest.NewUnstartedServer(e.router)
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)

	slowPost := func(path, contentType string, body []byte) (int, error) {
		pr, pw := io.Pipe()
		go func() {
			// The body trickles in over about a second.
			for i := 0; i < len(body); i += len(body)/10 + 1 {
				end := min(i+len(body)/10+1, len(body))
				if _, err := pw.Write(body[i:end]); err != nil {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			_ = pw.Close()
		}()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, pr)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+e.token)
		resp, err := srv.Client().Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil
	}

	body, ct := multipartBody(t, formPart{"file", "slow.txt", strings.Repeat("slow text ", 50)})
	raw, _ := io.ReadAll(body)
	status, err := slowPost("/documents", ct, raw)
	if err != nil || status != http.StatusCreated {
		t.Errorf("/documents with a slow body: status %d, err %v; want 201", status, err)
	}

	chatBody := []byte(`{"message":"` + strings.Repeat("x", 500) + `"}`)
	// Control: the same body sent at once is answered.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/chat", bytes.NewReader(chatBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("fast /chat: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fast /chat: status %d, want 200", resp.StatusCode)
	}
	chatStatus, err := slowPost("/chat", "application/json", chatBody)
	if err == nil && chatStatus == http.StatusOK {
		t.Errorf("/chat accepted a body slower than the server's ReadTimeout")
	}
}
