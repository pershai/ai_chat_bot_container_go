package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
)

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (c credentials) valid() bool {
	return strings.TrimSpace(c.Username) != "" && c.Password != ""
}

func (api *API) handleRegister(w http.ResponseWriter, r *http.Request) {
	var body credentials
	if err := decodeJSON(w, r, &body); err != nil || !body.valid() {
		writeError(w, http.StatusBadRequest, "username and password are required")
		return
	}

	if _, err := api.auth.Register(r.Context(), body.Username, body.Password); err != nil {
		if errors.Is(err, store.ErrUsernameTaken) {
			writeError(w, http.StatusConflict, "Username already registered")
			return
		}
		api.log.Error("register failed", "username", body.Username, "error", err)
		writeError(w, http.StatusInternalServerError, "registration failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "User registered successfully"})
}

func (api *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body credentials
	if err := decodeJSON(w, r, &body); err != nil || !body.valid() {
		writeError(w, http.StatusBadRequest, "username and password are required")
		return
	}

	user, err := api.auth.Authenticate(r.Context(), body.Username, body.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			writeError(w, http.StatusUnauthorized, "Incorrect username or password")
			return
		}
		writeError(w, http.StatusInternalServerError, "login failed")
		return
	}

	token, err := api.auth.CreateAccessToken(user.Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not issue token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"access_token": token,
		"token_type":   "bearer",
	})
}
