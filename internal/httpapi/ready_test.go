package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHandleReady(t *testing.T) {
	ok := func(context.Context) error { return nil }
	down := func(context.Context) error { return errors.New("dial tcp 10.1.2.3:5432: connect: secret-host refused") }

	tests := []struct {
		name       string
		checks     []ReadyCheck
		wantStatus int
		wantBody   readyBody
	}{
		{
			name: "all dependencies up",
			checks: []ReadyCheck{
				{Name: "postgres", Ping: ok, Required: true},
				{Name: "redis", Ping: ok},
			},
			wantStatus: http.StatusOK,
			wantBody:   readyBody{Status: "ready", Checks: map[string]string{"postgres": "ok", "redis": "ok"}},
		},
		{
			name: "required dependency down",
			checks: []ReadyCheck{
				{Name: "postgres", Ping: down, Required: true},
				{Name: "redis", Ping: ok},
			},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   readyBody{Status: "not ready", Checks: map[string]string{"postgres": "unavailable", "redis": "ok"}},
		},
		{
			name: "optional dependency down",
			checks: []ReadyCheck{
				{Name: "postgres", Ping: ok, Required: true},
				{Name: "redis", Ping: down},
			},
			wantStatus: http.StatusOK,
			wantBody:   readyBody{Status: "degraded", Checks: map[string]string{"postgres": "ok", "redis": "unavailable"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := New(nil, nil, nil, slog.New(slog.DiscardHandler), time.Minute, tt.checks...).Router()

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "secret-host") {
				t.Errorf("body leaks the dependency error: %s", rec.Body)
			}
			var got readyBody
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode body %q: %v", rec.Body, err)
			}
			if got.Status != tt.wantBody.Status {
				t.Errorf("status field = %q, want %q", got.Status, tt.wantBody.Status)
			}
			if len(got.Checks) != len(tt.wantBody.Checks) {
				t.Fatalf("checks = %v, want %v", got.Checks, tt.wantBody.Checks)
			}
			for name, want := range tt.wantBody.Checks {
				if got.Checks[name] != want {
					t.Errorf("check %s = %q, want %q", name, got.Checks[name], want)
				}
			}
		})
	}
}

type readyBody struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}
