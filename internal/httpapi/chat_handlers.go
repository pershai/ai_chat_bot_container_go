package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/chat"
)

type chatRequest struct {
	Message        string `json:"message"`
	ConversationID int64  `json:"conversation_id"`
}

type chatResponse struct {
	Response string `json:"response"`
}

func (api *API) handleChat(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var body chatRequest
	if err := decodeJSON(w, r, &body); err != nil || strings.TrimSpace(body.Message) == "" {
		writeError(w, http.StatusBadRequest, "message is required")
		return
	}

	ctx := r.Context()
	if api.chatTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, api.chatTimeout)
		defer cancel()
	}

	response, err := api.chat.Process(ctx, chat.Request{
		Message:        body.Message,
		UserID:         userID,
		ConversationID: body.ConversationID,
	})
	if err != nil {
		if errors.Is(err, chat.ErrConversationNotFound) {
			writeError(w, http.StatusNotFound, "Conversation not found")
			return
		}
		// Checked on ctx, not on err: a driver need not wrap the context error.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			api.log.Warn("chat request timed out", "timeout", api.chatTimeout, "error", err)
			writeError(w, http.StatusGatewayTimeout, "chat request timed out")
			return
		}
		api.log.Error("chat processing failed", "error", err)
		writeError(w, http.StatusInternalServerError, "chat processing failed")
		return
	}
	writeJSON(w, http.StatusOK, chatResponse{Response: response})
}
