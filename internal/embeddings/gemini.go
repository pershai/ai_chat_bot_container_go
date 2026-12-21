// Package embeddings produces text embeddings via the Gemini embedding API.
package embeddings

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"google.golang.org/genai"
)

// Task types tell the model what the vector is for: a search query, or a
// passage to be found by one.
const (
	taskQuery    = "RETRIEVAL_QUERY"
	taskDocument = "RETRIEVAL_DOCUMENT"
)

// Client produces embedding vectors with a Gemini embedding model.
type Client struct {
	genai       *genai.Client
	model       string
	batchSize   int           // texts per batchEmbedContents request
	maxAttempts int           // per batch, the first try included
	baseDelay   time.Duration // first backoff; doubles per retry
}

// New wraps a genai client with the embedding model name (e.g. gemini-embedding-001).
func New(g *genai.Client, model string) *Client {
	return &Client{genai: g, model: model, batchSize: 100, maxAttempts: 3, baseDelay: time.Second}
}

// Embed returns the embedding vector of a search query. It makes one attempt:
// it runs inside the chat budget, where a retry would only delay the answer.
func (c *Client) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := c.embedBatch(ctx, []string{text}, taskQuery)
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// EmbedDocuments returns one vector per text, in order, for passages to be
// stored. Texts go in batches; a batch that fails with 408, 429, 5xx or a
// transport error is retried with exponential backoff, waiting at least the
// delay a 429 reports (google.rpc.RetryInfo). It gives up at once, without
// waiting, when the wait would pass ctx's deadline.
func (c *Client) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.batchSize {
		end := min(start+c.batchSize, len(texts))
		vecs, err := c.embedWithRetry(ctx, texts[start:end])
		if err != nil {
			return nil, fmt.Errorf("embed texts %d-%d of %d: %w", start+1, end, len(texts), err)
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (c *Client) embedWithRetry(ctx context.Context, batch []string) ([][]float32, error) {
	for attempt := 1; ; attempt++ {
		vecs, err := c.embedBatch(ctx, batch, taskDocument)
		if err == nil {
			return vecs, nil
		}
		if attempt >= c.maxAttempts || !retryable(ctx, err) {
			return nil, err
		}
		wait := c.baseDelay << (attempt - 1)
		if reported, ok := reportedDelay(err); ok && reported > wait {
			wait = reported
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return nil, fmt.Errorf("retry in %v would pass the deadline: %w", wait, err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (last error: %w)", ctx.Err(), err)
		case <-time.After(wait):
		}
	}
}

func (c *Client) embedBatch(ctx context.Context, batch []string, task string) ([][]float32, error) {
	contents := make([]*genai.Content, len(batch))
	for i, t := range batch {
		contents[i] = genai.NewContentFromText(t, genai.RoleUser)
	}
	resp, err := c.genai.Models.EmbedContent(ctx, c.model, contents, &genai.EmbedContentConfig{TaskType: task})
	if err != nil {
		return nil, fmt.Errorf("embed content: %w", err)
	}
	if len(resp.Embeddings) != len(batch) {
		return nil, fmt.Errorf("embed content: %d vectors for %d texts", len(resp.Embeddings), len(batch))
	}
	out := make([][]float32, len(batch))
	for i, e := range resp.Embeddings {
		if e == nil || len(e.Values) == 0 {
			return nil, fmt.Errorf("embed content: empty vector for text %d", i+1)
		}
		out[i] = e.Values
	}
	return out, nil
}

// apiError finds a Gemini API error in err's chain; genai returns it by value.
func apiError(err error) (genai.APIError, bool) {
	if e, ok := errors.AsType[genai.APIError](err); ok {
		return e, true
	}
	if e, ok := errors.AsType[*genai.APIError](err); ok && e != nil {
		return *e, true
	}
	return genai.APIError{}, false
}

// retryable reports whether a failed batch is worth sending again: an API
// error with a transient status, or a transport error (timeout, reset) while
// the caller's context is still alive. Other 4xx are never retried.
func retryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if e, ok := apiError(err); ok {
		switch e.Code {
		case 408, 429, 500, 502, 503, 504:
			return true
		}
		return false
	}
	_, isTransport := errors.AsType[*url.Error](err)
	return isTransport
}

// reportedDelay returns the wait a Gemini 429 asks for. The API puts it in the
// error body as google.rpc.RetryInfo {"retryDelay": "17s"}.
func reportedDelay(err error) (time.Duration, bool) {
	e, ok := apiError(err)
	if !ok {
		return 0, false
	}
	for _, d := range e.Details {
		typ, _ := d["@type"].(string)
		if !strings.HasSuffix(typ, "google.rpc.RetryInfo") {
			continue
		}
		s, _ := d["retryDelay"].(string)
		if dur, err := time.ParseDuration(s); err == nil && dur > 0 {
			return dur, true
		}
	}
	return 0, false
}

// Dimension probes the embedding model's output dimensionality.
func (c *Client) Dimension(ctx context.Context) (int, error) {
	v, err := c.Embed(ctx, "dimension probe")
	if err != nil {
		return 0, err
	}
	return len(v), nil
}
