package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

type ctxKey string

const userContextKey ctxKey = "auth.user.id"

// Middleware returns an HTTP middleware that validates the Bearer token and
// injects the authenticated user's ID into the request context.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authz := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(authz, "Bearer ")
		if !ok || token == "" {
			unauthorized(w)
			return
		}

		username, err := s.verifyToken(token)
		if err != nil {
			unauthorized(w)
			return
		}

		user, err := s.store.GetUserByUsername(r.Context(), username)
		if err != nil {
			unauthorized(w)
			return
		}

		ctx := context.WithValue(r.Context(), userContextKey, user.ID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// UserIDFromContext extracts the authenticated user ID set by Middleware.
func UserIDFromContext(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(userContextKey).(int64)
	return id, ok
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"detail":"Could not validate credentials"}` + "\n"))
}

// Compile-time assertion that *store.Store satisfies UserStore.
var _ UserStore = (*store.Store)(nil)
