// Package gemini builds the genai client the service uses for the Gemini API:
// the LLM agent and the embedder share it.
package gemini

import (
	"context"
	"net/http"
	"time"

	"google.golang.org/genai"
)

// APIVersion is the Gemini API version the client calls. genai v1.63 used
// v1beta by default and v1.85 uses v1, where the "-latest" model aliases this
// service is configured with answer 404.
const APIVersion = "v1beta"

// Config configures NewClient.
type Config struct {
	APIKey string
	// BaseURL replaces Google's endpoint; empty in production, a fake in tests.
	BaseURL string
}

// NewClient builds a genai client for the Gemini API. Every request goes
// through signatureTransport (see its doc). Each call is also bounded by the
// caller's context: /chat by CHAT_TIMEOUT, startup by its probe timeout.
func NewClient(ctx context.Context, cfg Config) (*genai.Client, error) {
	return genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:      cfg.APIKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{APIVersion: APIVersion, BaseURL: cfg.BaseURL},
		HTTPClient: &http.Client{
			Transport: signatureTransport{next: http.DefaultTransport},
			Timeout:   60 * time.Second,
		},
	})
}
