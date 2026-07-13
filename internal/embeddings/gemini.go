// Package embeddings produces text embeddings using the Gemini API. It reuses
// the same genai client as the LLM agent.
package embeddings

import (
	"context"
	"fmt"

	"google.golang.org/genai"
)

// Client generates embeddings with a configured Gemini embedding model.
type Client struct {
	genai *genai.Client
	model string
}

// New wraps a genai client with the embedding model name (e.g. text-embedding-004).
func New(g *genai.Client, model string) *Client {
	return &Client{genai: g, model: model}
}

// Embed returns the embedding vector for a single piece of text.
func (c *Client) Embed(ctx context.Context, text string) ([]float32, error) {
	resp, err := c.genai.Models.EmbedContent(ctx, c.model, genai.Text(text), nil)
	if err != nil {
		return nil, fmt.Errorf("embed content: %w", err)
	}
	if len(resp.Embeddings) == 0 || len(resp.Embeddings[0].Values) == 0 {
		return nil, fmt.Errorf("embed content: empty embedding returned")
	}
	return resp.Embeddings[0].Values, nil
}

// Dimension probes the embedding model's output dimensionality.
func (c *Client) Dimension(ctx context.Context) (int, error) {
	v, err := c.Embed(ctx, "dimension probe")
	if err != nil {
		return 0, err
	}
	return len(v), nil
}
