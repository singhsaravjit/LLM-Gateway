package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/api"
	"github.com/singhsaravjit/llm-gateway/internal/metrics"
)

const testKey = "sk-test-SECRET-123"

// models records the model names the fake provider received.
type models struct {
	mu   sync.Mutex
	list []string
}

func (m *models) add(s string) { m.mu.Lock(); m.list = append(m.list, s); m.mu.Unlock() }

func (m *models) get() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.list...)
}

func (m *models) reset() { m.mu.Lock(); m.list = nil; m.mu.Unlock() }

// fakeOpenAI answers like OpenAI. status picks the answer per model name.
func fakeOpenAI(t *testing.T, status func(model string) int) (*httptest.Server, *models) {
	seen := &models{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["no_cache"]; ok {
			t.Error("no_cache was sent to the provider")
		}
		model, _ := body["model"].(string)
		seen.add(model)
		if code := status(model); code != 200 {
			w.WriteHeader(code)
			// worst case: the provider echoes the key back
			w.Write([]byte(`{"error":{"message":"bad key ` + r.Header.Get("Authorization") + `"}}`))
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
			t.Errorf("Authorization = %q", got)
		}
		w.Write([]byte(`{"id":"chatcmpl-1","model":"` + model + `-2024-07-18","choices":[{"index":0,
			"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

func newTestReal(url string) *Real {
	return NewReal(url+"/v1/", testKey, "small-model", "big-model", 5*time.Second)
}

var testReq = &api.ChatRequest{Model: "auto", Messages: []api.Message{{Role: "user", Content: "hello"}}, NoCache: true}

func TestRealMapsModelNames(t *testing.T) {
	srv, seen := fakeOpenAI(t, func(string) int { return 200 })
	p := newTestReal(srv.URL)
	for tier, name := range map[string]string{"cheap": "small-model", "strong": "big-model"} {
		seen.reset()
		resp, err := p.Complete(context.Background(), tier, testReq)
		if err != nil {
			t.Fatal(err)
		}
		if got := seen.get(); len(got) != 1 || got[0] != name {
			t.Errorf("%s: provider got model %v, want %s", tier, got, name)
		}
		if resp.Model != tier || resp.Usage.TotalTokens != 15 || resp.Choices[0].Message.Content != "hi" {
			t.Errorf("%s: bad response %+v", tier, resp)
		}
	}
	// a concrete model name is passed through unchanged
	seen.reset()
	resp, err := p.Complete(context.Background(), "other-model", testReq)
	if got := seen.get(); err != nil || len(got) != 1 || got[0] != "other-model" || resp.Model != "other-model-2024-07-18" {
		t.Errorf("concrete model: seen=%v resp=%+v err=%v", got, resp, err)
	}
}

func TestRealPassesStatusThrough(t *testing.T) {
	for _, code := range []int{429, 500, 503} {
		srv, _ := fakeOpenAI(t, func(string) int { return code })
		_, err := newTestReal(srv.URL).Complete(context.Background(), "cheap", testReq)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != code {
			t.Errorf("status %d: got %v", code, err)
		}
	}
}

func TestRealKeyNotInErrors(t *testing.T) {
	srv, _ := fakeOpenAI(t, func(string) int { return 401 })
	_, err := newTestReal(srv.URL).Complete(context.Background(), "cheap", testReq)
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("error leaks the key or is nil: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("want the echoed key redacted: %v", err)
	}
	// connection error: the url.Error has the URL but not the key
	_, err = NewReal("http://127.0.0.1:1/v1", testKey, "a", "b", time.Second).Complete(context.Background(), "cheap", testReq)
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("connection error leaks the key or is nil: %v", err)
	}
}

// Through Resilient: 5xx is retried and falls back, 429 is returned unchanged
// (so the queue sees it), and resp.Model stays cheap/strong.
func TestRealWithResilient(t *testing.T) {
	srv, seen := fakeOpenAI(t, func(model string) int {
		if model == "small-model" {
			return 500
		}
		return 200
	})
	r := NewResilient(newTestReal(srv.URL), testConfig(), metrics.New())
	resp, err := r.Complete(context.Background(), "cheap", testReq)
	if err != nil || resp.Model != "strong" {
		t.Fatalf("want fallback to strong, got %+v err=%v", resp, err)
	}
	if n := strings.Count(strings.Join(seen.get(), ","), "small-model"); n != 3 {
		t.Errorf("small-model tried %d times, want 3", n)
	}

	srv429, seen429 := fakeOpenAI(t, func(string) int { return 429 })
	r = NewResilient(newTestReal(srv429.URL), testConfig(), metrics.New())
	_, err = r.Complete(context.Background(), "cheap", testReq)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 429 {
		t.Errorf("want 429 back, got %v", err)
	}
	if got := seen429.get(); len(got) != 1 {
		t.Errorf("429 should not be retried or fall back, provider saw %v", got)
	}
}
