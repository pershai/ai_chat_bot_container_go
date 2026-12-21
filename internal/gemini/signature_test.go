package gemini

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// recordingTransport keeps the body of the request it receives and answers 200.
type recordingTransport struct {
	body          []byte
	contentLength int64
}

func (rt *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		rt.body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	rt.contentLength = r.ContentLength
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

const generatePath = "/v1beta/models/gemini-flash-lite-latest:generateContent"

func TestSignatureTransport(t *testing.T) {
	tests := []struct {
		name string
		path string
		body string
		want string // "" means the body must reach the server byte for byte
	}{
		{
			// The shape MAF-Go v0.4.0 sends, captured from a live request.
			name: "signature moves onto the function call",
			path: generatePath,
			body: `{"contents":[{"role":"user","parts":[{"text":"q"}]},` +
				`{"role":"model","parts":[{"text":"","thought":true,"thoughtSignature":"c2ln"},{"functionCall":{"name":"search","args":{"query":"q"}}}]},` +
				`{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"passages":[]}}}]}]}`,
			want: `{"contents":[{"role":"user","parts":[{"text":"q"}]},` +
				`{"role":"model","parts":[{"functionCall":{"name":"search","args":{"query":"q"}},"thoughtSignature":"c2ln"}]},` +
				`{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"passages":[]}}}]}]}`,
		},
		{
			name: "thought part without a text field",
			path: "/v1beta/models/m:streamGenerateContent",
			body: `{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"c2ln"},{"functionCall":{"name":"f"}}]}]}`,
			want: `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f"},"thoughtSignature":"c2ln"}]}]}`,
		},
		{
			name: "parallel calls: only the first call carries the signature",
			path: generatePath,
			body: `{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"c2ln"},{"functionCall":{"name":"a"}},{"functionCall":{"name":"b"}}]}]}`,
			want: `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"a"},"thoughtSignature":"c2ln"},{"functionCall":{"name":"b"}}]}]}`,
		},
		{
			name: "large integer arguments keep their value",
			path: generatePath,
			body: `{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"c2ln"},{"functionCall":{"name":"f","args":{"id":12345678901234567890}}}]}]}`,
			want: `{"contents":[{"role":"model","parts":[{"functionCall":{"args":{"id":12345678901234567890},"name":"f"},"thoughtSignature":"c2ln"}]}]}`,
		},
		{
			name: "thought with text stays: it is a thought summary, not a bare signature",
			path: generatePath,
			body: `{"contents":[{"role":"model","parts":[{"text":"plan","thought":true,"thoughtSignature":"c2ln"},{"functionCall":{"name":"f"}}]}]}`,
		},
		{
			name: "function call that already has its signature",
			path: generatePath,
			body: `{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"b2xk"},{"functionCall":{"name":"f"},"thoughtSignature":"c2ln"}]}]}`,
		},
		{
			name: "signature before text, not before a call",
			path: generatePath,
			body: `{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"c2ln"},{"text":"answer"}]}]}`,
		},
		{
			name: "embeddings request is not touched",
			path: "/v1beta/models/gemini-embedding-001:batchEmbedContents",
			body: `{"contents":[{"role":"model","parts":[{"thought":true,"thoughtSignature":"c2ln"},{"functionCall":{"name":"f"}}]}]}`,
		},
		{
			name: "plain chat request keeps its bytes",
			path: generatePath,
			body: `{"contents":[{"role":"user","parts":[{"text":"<b>&</b>"}]}],"generationConfig":{"temperature":0.7}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next := &recordingTransport{}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.test"+tt.path, strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := (signatureTransport{next: next}).RoundTrip(req)
			if err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}
			_ = resp.Body.Close()

			if next.contentLength != int64(len(next.body)) {
				t.Errorf("ContentLength = %d, body has %d bytes", next.contentLength, len(next.body))
			}
			if tt.want == "" {
				if !bytes.Equal(next.body, []byte(tt.body)) {
					t.Errorf("body changed:\n got %s\nwant %s", next.body, tt.body)
				}
				return
			}
			if !jsonEqual(t, next.body, []byte(tt.want)) {
				t.Errorf("body:\n got %s\nwant %s", next.body, tt.want)
			}
		})
	}
}

// jsonEqual compares two JSON documents, ignoring key order. Numbers are
// compared as written, so a rounded large integer is a difference.
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	decode := func(raw []byte) any {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return v
	}
	ja, _ := json.Marshal(decode(a))
	jb, _ := json.Marshal(decode(b))
	return bytes.Equal(ja, jb)
}
