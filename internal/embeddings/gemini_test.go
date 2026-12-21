package embeddings

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pershai/ai_chat_bot_container_go/internal/gemini"
	"google.golang.org/genai"
)

// embedRequest is the batchEmbedContents body the Gemini API receives.
type embedRequest struct {
	Requests []struct {
		Model   string `json:"model"`
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
		TaskType string `json:"taskType"`
	} `json:"requests"`
}

// fakeGemini answers batchEmbedContents. Each call is recorded; reply decides
// the answer by call number (1-based) and returns a status and a body; a zero
// status means "embed every text normally".
type fakeGemini struct {
	mu    sync.Mutex
	calls []embedRequest
	reply func(call int, req embedRequest) (int, string)
	delay func(call int) time.Duration
}

func (f *fakeGemini) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, ":batchEmbedContents") {
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		return
	}
	var req embedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	call := len(f.calls)
	f.mu.Unlock()

	if f.delay != nil {
		select {
		case <-time.After(f.delay(call)):
		case <-r.Context().Done():
			return
		}
	}
	status, body := 0, ""
	if f.reply != nil {
		status, body = f.reply(call, req)
	}
	w.Header().Set("Content-Type", "application/json")
	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	// Normal answer: the vector of text "tN" is [N, call].
	var embs []string
	for _, rq := range req.Requests {
		var n int
		_, _ = fmt.Sscanf(rq.Content.Parts[0].Text, "t%d", &n)
		embs = append(embs, fmt.Sprintf(`{"values":[%d,%d]}`, n, call))
	}
	_, _ = fmt.Fprintf(w, `{"embeddings":[%s]}`, strings.Join(embs, ","))
}

func (f *fakeGemini) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newTestClient(t *testing.T, f *fakeGemini, httpTimeout time.Duration) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	var g *genai.Client
	var err error
	if httpTimeout == 0 {
		g, err = gemini.NewClient(t.Context(), gemini.Config{APIKey: "test-key", BaseURL: srv.URL})
	} else {
		g, err = genai.NewClient(t.Context(), &genai.ClientConfig{
			APIKey: "test-key", Backend: genai.BackendGeminiAPI,
			HTTPOptions: genai.HTTPOptions{APIVersion: gemini.APIVersion, BaseURL: srv.URL},
			HTTPClient:  &http.Client{Timeout: httpTimeout},
		})
	}
	if err != nil {
		t.Fatalf("new genai client: %v", err)
	}
	c := New(g, "test-embedding")
	c.baseDelay = time.Millisecond
	return c
}

func texts(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("t%d", i)
	}
	return out
}

func TestEmbed_QueryTaskType(t *testing.T) {
	f := &fakeGemini{}
	c := newTestClient(t, f, 0)

	vec, err := c.Embed(t.Context(), "t7")
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vec) != 2 || vec[0] != 7 {
		t.Errorf("vector = %v, want [7 1]", vec)
	}
	if len(f.calls) != 1 || len(f.calls[0].Requests) != 1 {
		t.Fatalf("calls = %+v, want one request with one text", f.calls)
	}
	if got := f.calls[0].Requests[0].TaskType; got != "RETRIEVAL_QUERY" {
		t.Errorf("taskType = %q, want RETRIEVAL_QUERY", got)
	}
}

func TestEmbedDocuments_Batches(t *testing.T) {
	f := &fakeGemini{}
	c := newTestClient(t, f, 0)
	c.batchSize = 2

	vecs, err := c.EmbedDocuments(t.Context(), texts(5))
	if err != nil {
		t.Fatalf("EmbedDocuments: %v", err)
	}
	if f.callCount() != 3 {
		t.Fatalf("%d requests, want 3 (batches of 2, 2, 1)", f.callCount())
	}
	wantSizes := []int{2, 2, 1}
	for i, call := range f.calls {
		if len(call.Requests) != wantSizes[i] {
			t.Errorf("request %d has %d texts, want %d", i+1, len(call.Requests), wantSizes[i])
		}
		for _, rq := range call.Requests {
			if rq.TaskType != "RETRIEVAL_DOCUMENT" {
				t.Errorf("request %d: taskType = %q, want RETRIEVAL_DOCUMENT", i+1, rq.TaskType)
			}
		}
	}
	// Order kept across batches: text tN gets [N, batch].
	want := [][2]float32{{0, 1}, {1, 1}, {2, 2}, {3, 2}, {4, 3}}
	if len(vecs) != len(want) {
		t.Fatalf("%d vectors, want %d", len(vecs), len(want))
	}
	for i, w := range want {
		if len(vecs[i]) != 2 || vecs[i][0] != w[0] || vecs[i][1] != w[1] {
			t.Errorf("vector %d = %v, want %v", i, vecs[i], w)
		}
	}
}

func TestEmbedDocuments_Retries(t *testing.T) {
	const quota429 = `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED",
		"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"0.2s"}]}}`
	const unavailable = `{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`
	const badRequest = `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`

	tests := []struct {
		name      string
		reply     func(call int, req embedRequest) (int, string)
		delay     func(call int) time.Duration
		timeout   time.Duration // client HTTP timeout; 0 = the production client
		ctxBudget time.Duration // 0 = no deadline
		wantCalls int
		wantErr   bool
		minTime   time.Duration
		maxTime   time.Duration
	}{
		{
			name: "429 waits the reported delay, then succeeds",
			reply: func(call int, _ embedRequest) (int, string) {
				if call == 1 {
					return 429, quota429
				}
				return 0, ""
			},
			wantCalls: 2, minTime: 200 * time.Millisecond, maxTime: 2 * time.Second,
		},
		{
			name:      "400 is not retried",
			reply:     func(int, embedRequest) (int, string) { return 400, badRequest },
			wantCalls: 1, wantErr: true,
		},
		{
			name:      "503 gives up after three attempts",
			reply:     func(int, embedRequest) (int, string) { return 503, unavailable },
			wantCalls: 3, wantErr: true,
		},
		{
			name: "a reported delay past the deadline ends the call at once",
			reply: func(int, embedRequest) (int, string) {
				return 429, strings.Replace(quota429, "0.2s", "30s", 1)
			},
			ctxBudget: 2 * time.Second,
			wantCalls: 1, wantErr: true, maxTime: time.Second,
		},
		{
			name: "a timed-out request is retried",
			delay: func(call int) time.Duration {
				if call == 1 {
					return time.Second
				}
				return 0
			},
			timeout:   200 * time.Millisecond,
			wantCalls: 2, maxTime: 3 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGemini{reply: tt.reply, delay: tt.delay}
			c := newTestClient(t, f, tt.timeout)

			ctx := t.Context()
			if tt.ctxBudget > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.ctxBudget)
				defer cancel()
			}
			start := time.Now()
			vecs, err := c.EmbedDocuments(ctx, texts(2))
			elapsed := time.Since(start)

			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && len(vecs) != 2 {
				t.Errorf("%d vectors, want 2", len(vecs))
			}
			if got := f.callCount(); got != tt.wantCalls {
				t.Errorf("%d requests, want %d", got, tt.wantCalls)
			}
			if tt.minTime > 0 && elapsed < tt.minTime {
				t.Errorf("took %v, want at least %v", elapsed, tt.minTime)
			}
			if tt.maxTime > 0 && elapsed > tt.maxTime {
				t.Errorf("took %v, want at most %v", elapsed, tt.maxTime)
			}
		})
	}
}

func TestEmbedDocuments_CountMismatch(t *testing.T) {
	f := &fakeGemini{reply: func(int, embedRequest) (int, string) {
		return 200, `{"embeddings":[{"values":[1,2]}]}` // one vector for two texts
	}}
	c := newTestClient(t, f, 0)
	if _, err := c.EmbedDocuments(t.Context(), texts(2)); err == nil {
		t.Fatal("err = nil, want an error for a missing vector")
	}
}
