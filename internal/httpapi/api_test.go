package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
)

func TestErrorResponsesAreNotCached(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	authSvc := auth.NewService(fakeUsers{"alice": 1}, "test-secret")
	// None of these requests reaches the chat service.
	router := New(authSvc, nil, nil, log, time.Minute).Router()

	tests := []struct {
		name        string
		method      string
		path        string
		body        string
		wantStatus  int
		wantNoStore bool
		wantJSON    bool
	}{
		{name: "missing token", method: http.MethodPost, path: "/chat", body: `{"message":"hi"}`,
			wantStatus: http.StatusUnauthorized, wantNoStore: true, wantJSON: true},
		{name: "malformed body", method: http.MethodPost, path: "/auth/login", body: `{`,
			wantStatus: http.StatusBadRequest, wantNoStore: true, wantJSON: true},
		{name: "unknown route", method: http.MethodGet, path: "/no-such-route",
			wantStatus: http.StatusNotFound, wantNoStore: true},
		{name: "success keeps its caching", method: http.MethodGet, path: "/healthz",
			wantStatus: http.StatusOK, wantNoStore: false, wantJSON: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body)
			}
			if got := rec.Header().Get("Cache-Control") == "no-store"; got != tt.wantNoStore {
				t.Errorf("Cache-Control = %q, want no-store: %v", rec.Header().Get("Cache-Control"), tt.wantNoStore)
			}
			if tt.wantJSON && !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
				t.Errorf("Content-Type = %q, want application/json", rec.Header().Get("Content-Type"))
			}
		})
	}
}
