package ingest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPointID(t *testing.T) {
	a := pointID(5, 3)
	if a != pointID(5, 3) {
		t.Error("the same document and chunk give different ids")
	}
	if a == pointID(5, 4) || a == pointID(6, 3) || pointID(53, 1) == pointID(5, 31) {
		t.Error("different chunks share an id")
	}
	if len(a) != 36 || strings.Count(a, "-") != 4 || a[14] != '5' {
		t.Errorf("id %q is not a version-5 UUID", a)
	}
}

// recordingQdrant answers every request with status and records it.
type recordingQdrant struct {
	status int
	reqs   []*http.Request
	bodies []string
}

func (f *recordingQdrant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.reqs = append(f.reqs, r)
	f.bodies = append(f.bodies, string(b))
	w.WriteHeader(f.status)
	_, _ = w.Write([]byte(`{"status":{"error":"boom"},"time":0}`))
}

func TestPoints_Requests(t *testing.T) {
	f := &recordingQdrant{status: http.StatusOK}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	p := NewPoints(srv.URL, "secret", "docs")

	if err := p.DeleteDocument(t.Context(), 7, 42); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}
	r := f.reqs[0]
	if r.Method != http.MethodPost || r.URL.Path != "/collections/docs/points/delete" || r.URL.Query().Get("wait") != "true" {
		t.Errorf("request = %s %s", r.Method, r.URL)
	}
	if r.Header.Get("api-key") != "secret" {
		t.Errorf("api-key header = %q", r.Header.Get("api-key"))
	}
	var body struct {
		Filter struct {
			Must []struct {
				Key   string `json:"key"`
				Match struct {
					Value json.Number `json:"value"`
				} `json:"match"`
			} `json:"must"`
		} `json:"filter"`
	}
	if err := json.Unmarshal([]byte(f.bodies[0]), &body); err != nil {
		t.Fatalf("decode body %s: %v", f.bodies[0], err)
	}
	got := map[string]string{}
	for _, m := range body.Filter.Must {
		got[m.Key] = m.Match.Value.String()
	}
	if got["metadata.user_id"] != "7" || got["metadata.document_id"] != "42" || len(got) != 2 {
		t.Errorf("filter = %s, want user_id 7 and document_id 42 as numbers", f.bodies[0])
	}

	if err := p.Upsert(t.Context(), []Point{{ID: pointID(1, 0), Vector: []float32{1}, Payload: map[string]any{}}}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	r = f.reqs[1]
	if r.Method != http.MethodPut || r.URL.Path != "/collections/docs/points" || r.URL.Query().Get("wait") != "true" {
		t.Errorf("upsert request = %s %s", r.Method, r.URL)
	}

	if err := p.Upsert(t.Context(), nil); err != nil || len(f.reqs) != 2 {
		t.Errorf("Upsert(nil) = %v after %d requests; want nil and no request", err, len(f.reqs))
	}
}

func TestPoints_ErrorStatus(t *testing.T) {
	f := &recordingQdrant{status: http.StatusInternalServerError}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	p := NewPoints(srv.URL, "", "docs")

	for name, call := range map[string]func() error{
		"upsert":  func() error { return p.Upsert(t.Context(), []Point{{ID: pointID(1, 0), Vector: []float32{1}}}) },
		"delete":  func() error { return p.DeleteDocument(t.Context(), 1, 1) },
		"indexes": func() error { return p.EnsureIndexes(t.Context()) },
	} {
		err := call()
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Errorf("%s: err = %v, want one naming status 500", name, err)
		}
	}
}
