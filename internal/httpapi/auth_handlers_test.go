package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/models"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

// registerUsers keeps the contract of *store.Store.CreateUser: the new user
// with an ID, store.ErrUsernameTaken for a taken name, or a wrapped error.
type registerUsers struct{ createErr error }

func (f registerUsers) CreateUser(_ context.Context, username, hashed string) (*models.User, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &models.User{ID: 1, Username: username, HashedPassword: hashed}, nil
}

func (f registerUsers) GetUserByUsername(context.Context, string) (*models.User, error) {
	return nil, store.ErrNotFound
}

func TestHandleRegister(t *testing.T) {
	tests := []struct {
		name       string
		createErr  error
		wantStatus int
		wantBody   string // substring of the response body
	}{
		{name: "new user", wantStatus: http.StatusOK, wantBody: "User registered successfully"},
		{name: "taken username is a conflict", createErr: store.ErrUsernameTaken,
			wantStatus: http.StatusConflict, wantBody: "Username already registered"},
		{name: "storage failure is not reported as a taken name", createErr: errors.New("create user: connection refused"),
			wantStatus: http.StatusInternalServerError, wantBody: "registration failed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := slog.New(slog.DiscardHandler)
			router := New(auth.NewService(registerUsers{createErr: tt.createErr}, "test-secret"), nil, nil, log, time.Minute).Router()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/auth/register", strings.NewReader(`{"username":"alice","password":"pw"}`))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("body = %s, want it to contain %q", rec.Body, tt.wantBody)
			}
			if strings.Contains(rec.Body.String(), "connection refused") {
				t.Errorf("body leaks the storage error: %s", rec.Body)
			}
		})
	}
}
