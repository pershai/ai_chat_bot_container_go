package httpapi

import (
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

	response, err := api.chat.Process(r.Context(), chat.Request{
		Message:        body.Message,
		UserID:         userID,
		ConversationID: body.ConversationID,
	})
	if err != nil {
		api.log.Error("chat processing failed", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, chatResponse{Response: response})
}
