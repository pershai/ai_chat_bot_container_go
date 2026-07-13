// Package httpapi exposes the REST API and the embedded web UI (auth, chat,
// conversations).
package httpapi

import (
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/chat"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

//go:embed web/index.html
var webFS embed.FS

// API bundles the handler dependencies.
type API struct {
	auth  *auth.Service
	chat  *chat.Service
	store *store.Store
	log   *slog.Logger
}

// New constructs the API handler set.
func New(a *auth.Service, c *chat.Service, s *store.Store, log *slog.Logger) *API {
	return &API{auth: a, chat: c, store: s, log: log}
}

// Router builds the http.Handler with all routes and middleware wired up.
func (api *API) Router() http.Handler {
	mux := http.NewServeMux()

	// Public routes. "GET /{$}" matches only the exact root path, so it does
	// not conflict with the more specific protected routes below.
	mux.HandleFunc("GET /{$}", api.handleUI)
	mux.HandleFunc("GET /healthz", api.handleHealth)
	mux.HandleFunc("POST /auth/register", api.handleRegister)
	mux.HandleFunc("POST /auth/login", api.handleLogin)

	// Protected routes: each handler is wrapped with the auth middleware.
	guard := api.auth.Middleware
	mux.Handle("POST /chat", guard(http.HandlerFunc(api.handleChat)))
	mux.Handle("GET /conversations", guard(http.HandlerFunc(api.handleListConversations)))
	mux.Handle("POST /conversations", guard(http.HandlerFunc(api.handleCreateConversation)))
	mux.Handle("GET /conversations/{id}", guard(http.HandlerFunc(api.handleGetConversation)))
	mux.Handle("DELETE /conversations/{id}", guard(http.HandlerFunc(api.handleDeleteConversation)))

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
	w.ResponseWriter.WriteHeader(code)
}

func (api *API) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"message": "AI Chat Bot is running"})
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
