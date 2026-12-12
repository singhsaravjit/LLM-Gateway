package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/api"
	"github.com/singhsaravjit/llm-gateway/internal/cache"
)

type panicProvider struct{}

func (panicProvider) Complete(context.Context, string, *api.ChatRequest) (*api.ChatResponse, error) {
	panic("boom")
}

// okQueue answers after a delay, like a request that waited for capacity.
type okQueue struct{ delay time.Duration }

func (q okQueue) Submit(_ context.Context, model string, _ *api.ChatRequest) (*api.ChatResponse, error) {
	time.Sleep(q.delay)
	return &api.ChatResponse{ID: "q", Model: model, Usage: testUsage}, nil
}
func (okQueue) Depth(context.Context) (int64, error) { return 0, nil }
func (okQueue) Close() error                         { return nil }

// logLines parses the JSON log output.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line is not JSON: %s", l)
		}
		out = append(out, m)
	}
	return out
}

func requestLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	var out []map[string]any
	for _, m := range logLines(t, buf) {
		if m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

func post(t *testing.T, url, reqID string) *http.Response {
	t.Helper()
	r, _ := http.NewRequest(http.MethodPost, url+"/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	r.Header.Set(api.HeaderAPIKey, "Bearer test-key")
	if reqID != "" {
		r.Header.Set(api.HeaderRequestID, reqID)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestPanicReturns500AndServerKeepsWorking(t *testing.T) {
	s, _ := newTestServer(false, cache.CoalesceOff)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	s.provider = panicProvider{}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	resp := post(t, srv.URL, "panic-1")
	var body api.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || body.Error.Type != "internal_error" {
		t.Fatalf("status %d type %q, want 500 internal_error", resp.StatusCode, body.Error.Type)
	}
	if got := resp.Header.Get(api.HeaderRequestID); got != "panic-1" {
		t.Errorf("X-Request-ID = %q, want panic-1", got)
	}
	found := false
	for _, m := range logLines(t, &logs) {
		if m["msg"] == "panic recovered" && m["request_id"] == "panic-1" && m["err"] == "boom" {
			found = true
		}
	}
	if !found {
		t.Errorf("no panic log line with the request ID: %s", logs.String())
	}
	if n := len(requestLines(t, &logs)); n != 0 {
		t.Errorf("%d request lines for a panicked request, want 0", n)
	}

	s.provider = &fakeProvider{}
	resp = post(t, srv.URL, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: status %d, want 200", resp.StatusCode)
	}
}

func TestRequestIDInHeaderAndLog(t *testing.T) {
	s, _ := newTestServer(false, cache.CoalesceOff)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	resp := post(t, srv.URL, "client-id-42") // client's ID is kept
	resp.Body.Close()
	if got := resp.Header.Get(api.HeaderRequestID); got != "client-id-42" {
		t.Errorf("X-Request-ID = %q, want client-id-42", got)
	}
	resp = post(t, srv.URL, "") // no ID: one is generated
	resp.Body.Close()
	gen := resp.Header.Get(api.HeaderRequestID)
	if len(gen) != 16 {
		t.Errorf("generated X-Request-ID = %q, want 16 hex chars", gen)
	}
	lines := requestLines(t, &logs)
	if len(lines) != 2 {
		t.Fatalf("%d request lines for 2 requests, want 2: %s", len(lines), logs.String())
	}
	if lines[0]["request_id"] != "client-id-42" || lines[1]["request_id"] != gen {
		t.Errorf("log request_ids %v, %v; want client-id-42, %s", lines[0]["request_id"], lines[1]["request_id"], gen)
	}
}

func TestRequestLogHasAllFields(t *testing.T) {
	s, _ := newTestServer(true, cache.CoalesceOff)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	s.queue, s.pacer = okQueue{delay: 30 * time.Millisecond}, denyPacer{}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	for i := 0; i < 2; i++ { // queued MISS, then a HIT
		resp := post(t, srv.URL, "")
		resp.Body.Close()
	}
	lines := requestLines(t, &logs)
	if len(lines) != 2 {
		t.Fatalf("%d request lines, want 2: %s", len(lines), logs.String())
	}
	for _, m := range lines {
		for _, k := range []string{"request_id", "api_key", "team", "model", "cache", "tokens", "cost_usd",
			"cost_saved_usd", "latency_ms", "queue_wait_ms"} {
			if _, ok := m[k]; !ok {
				t.Errorf("request line has no %s: %v", k, m)
			}
		}
	}
	miss, hit := lines[0], lines[1]
	if miss["cache"] != "MISS" || miss["model"] != "cheap" || miss["tokens"] != float64(300) || miss["api_key"] != "****-key" {
		t.Errorf("miss line: %v", miss)
	}
	if w, _ := miss["queue_wait_ms"].(float64); w < 30 {
		t.Errorf("queue_wait_ms = %v, want >= 30", miss["queue_wait_ms"])
	}
	if hit["cache"] != "HIT" || hit["queue_wait_ms"] != float64(0) || hit["cost_usd"] != float64(0) {
		t.Errorf("hit line: %v", hit)
	}
}
