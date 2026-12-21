// Package httpapi exposes the REST API and the embedded web UI (auth, chat,
// conversations).
package httpapi

import (
	"context"
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/chat"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

//go:embed web/index.html
var webFS embed.FS

// API bundles the handler dependencies.
type API struct {
	auth        *auth.Service
	chat        *chat.Service
	store       *store.Store
	docs        Documents
	log         *slog.Logger
	chatTimeout time.Duration
	checks      []ReadyCheck
	// uploadSlots caps uploads in flight across the service: each one holds
	// its file, text and vectors in memory.
	uploadSlots chan struct{}
}

// ReadyCheck is a dependency that /readyz reports on.
type ReadyCheck struct {
	Name     string
	Ping     func(ctx context.Context) error
	Required bool // a failing required check makes /readyz answer 503
}

// New constructs the API handler set. chatTimeout bounds the processing of one
// /chat request (0 means no limit); checks are the dependencies /readyz
// reports on.
func New(a *auth.Service, c *chat.Service, s *store.Store, log *slog.Logger,
	chatTimeout time.Duration, checks ...ReadyCheck) *API {
	return &API{auth: a, chat: c, store: s, log: log, chatTimeout: chatTimeout, checks: checks,
		uploadSlots: make(chan struct{}, maxConcurrentUploads)}
}

// WithDocuments enables the /documents routes.
func (api *API) WithDocuments(d Documents) *API {
	api.docs = d
	return api
}

// Router builds the http.Handler with all routes and middleware wired up.
func (api *API) Router() http.Handler {
	mux := http.NewServeMux()

	// Public routes. "GET /{$}" matches only the exact root path, so it does
	// not conflict with the more specific protected routes below.
	mux.HandleFunc("GET /{$}", api.handleUI)
	mux.HandleFunc("GET /healthz", api.handleHealth)
	mux.HandleFunc("GET /readyz", api.handleReady)
	mux.HandleFunc("POST /auth/register", api.handleRegister)
	mux.HandleFunc("POST /auth/login", api.handleLogin)

	// Protected routes: each handler is wrapped with the auth middleware.
	guard := api.auth.Middleware
	mux.Handle("POST /chat", guard(http.HandlerFunc(api.handleChat)))
	mux.Handle("GET /conversations", guard(http.HandlerFunc(api.handleListConversations)))
	mux.Handle("POST /conversations", guard(http.HandlerFunc(api.handleCreateConversation)))
	mux.Handle("GET /conversations/{id}", guard(http.HandlerFunc(api.handleGetConversation)))
	mux.Handle("DELETE /conversations/{id}", guard(http.HandlerFunc(api.handleDeleteConversation)))
	mux.Handle("POST /documents", guard(http.HandlerFunc(api.handleUploadDocument)))
	mux.Handle("GET /documents", guard(http.HandlerFunc(api.handleListDocuments)))
	mux.Handle("DELETE /documents/{id}", guard(http.HandlerFunc(api.handleDeleteDocument)))

	return api.logRequests(mux)
}

// logRequests is a structured access-log middleware.
func (api *API) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		api.log.Info("request processed",
			"method", r.Method,
			"url", r.URL.Path,
			"status_code", sw.status,
			"process_time", time.Since(start).Seconds(),
		)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	if code >= 400 {
		// A CDN or proxy must not keep an error and serve it after the cause
		// is fixed. Every response passes through here, so this also covers
		// errors written by the mux (404/405) and the auth middleware.
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection behind the
// wrapper: the upload handler sets its own read and write deadlines through it.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (api *API) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"message": "AI Chat Bot is running"})
}

// readyTimeout bounds one /readyz probe, all checks together.
const readyTimeout = 3 * time.Second

// handleReady reports whether the dependencies answer. /healthz stays a
// liveness check. A failing required check answers 503, so the instance is
// taken out of rotation; a failing optional one answers 200 "degraded".
// Error details go to the log only: the body says "unavailable".
func (api *API) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
	defer cancel()

	results := make([]error, len(api.checks))
	var wg sync.WaitGroup
	for i, c := range api.checks {
		wg.Go(func() { results[i] = c.Ping(ctx) })
	}
	wg.Wait()

	status, code := "ready", http.StatusOK
	checks := make(map[string]string, len(api.checks))
	for i, c := range api.checks {
		if results[i] == nil {
			checks[c.Name] = "ok"
			continue
		}
		api.log.Warn("readiness check failed", "check", c.Name, "error", results[i])
		checks[c.Name] = "unavailable"
		switch {
		case c.Required:
			status, code = "not ready", http.StatusServiceUnavailable
		case code == http.StatusOK:
			status = "degraded"
		}
	}
	writeJSON(w, code, map[string]any{"status": status, "checks": checks})
}

func (api *API) handleUI(w http.ResponseWriter, r *http.Request) {
	// Only serve the UI at exactly "/"; other unmatched paths 404.
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "UI not available", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

// --- JSON helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
