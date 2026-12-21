package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// signatureTransport works around MAF-Go v0.4.0 sending Gemini 3 thought
// signatures back in the wrong place.
//
// Gemini 3 returns the thought signature of a function call on the part that
// carries the call, and rejects the next request with 400 "Function call is
// missing a thought_signature in functionCall parts" unless the signature
// comes back on that same part. MAF-Go keeps the signature but replays it as a
// separate, text-less thought part placed just before the call. In
// generateContent requests this transport moves such a signature onto the
// function call that follows it and drops the empty thought part.
//
// Any other request, and any request with nothing to move, reaches the server
// byte for byte. Once MAF-Go replays signatures in place this is a no-op.
// Checked against the live API on 2026-12-21; internal/agent has a live test
// (GEMINI_LIVE_TEST=1) to rerun after MAF-Go or genai updates.
type signatureTransport struct {
	next http.RoundTripper
}

func (t signatureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || r.Body == nil || r.Body == http.NoBody || !isGenerate(r.URL.Path) {
		return t.next.RoundTrip(r)
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("gemini: read request body: %w", err)
	}
	body = moveSignatures(body)

	// A RoundTripper must not modify the request it was given.
	out := r.Clone(r.Context())
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.ContentLength = int64(len(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return t.next.RoundTrip(out)
}

func isGenerate(path string) bool {
	return strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent")
}

// moveSignatures returns body with each bare signature moved onto the function
// call after it, or body itself when there is nothing to move or it is not the
// expected JSON.
func moveSignatures(body []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep large integer arguments exact
	var req map[string]any
	if err := dec.Decode(&req); err != nil {
		return body
	}
	contents, _ := req["contents"].([]any)
	changed := false
	for _, c := range contents {
		content, _ := c.(map[string]any)
		parts, _ := content["parts"].([]any)
		kept := make([]any, 0, len(parts))
		for i := 0; i < len(parts); i++ {
			if i+1 < len(parts) && moveOnto(parts[i], parts[i+1]) {
				changed = true
				continue // the empty thought part is dropped
			}
			kept = append(kept, parts[i])
		}
		if len(kept) != len(parts) {
			content["parts"] = kept
		}
	}
	if !changed {
		return body
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return body
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// moveOnto moves the signature of thought onto call when thought is a bare
// signature (a thought part without text) and call is a function call without
// a signature of its own. It reports whether it moved one.
func moveOnto(thought, call any) bool {
	t, _ := thought.(map[string]any)
	c, _ := call.(map[string]any)
	if t == nil || c == nil || t["thought"] != true {
		return false
	}
	sig, ok := t["thoughtSignature"]
	if !ok {
		return false
	}
	if text, _ := t["text"].(string); text != "" {
		return false
	}
	if _, isCall := c["functionCall"]; !isCall {
		return false
	}
	if _, has := c["thoughtSignature"]; has {
		return false
	}
	c["thoughtSignature"] = sig
	return true
}
