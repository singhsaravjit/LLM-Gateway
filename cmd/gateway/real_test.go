package main

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/api"
	"github.com/singhsaravjit/llm-gateway/internal/cache"
	"github.com/singhsaravjit/llm-gateway/internal/provider"
)

func TestRealPricingSetsCostHeader(t *testing.T) {
	s, _ := newTestServer(true, cache.CoalesceOff)
	s.cost = provider.NewRealPricing("small", "big",
		provider.Price{InPerM: 0.15, OutPerM: 0.60}, provider.Price{InPerM: 2.50, OutPerM: 10}).Cost
	// testUsage is 100 in, 200 out on the cheap model: (100*0.15 + 200*0.60) / 1M
	if got := send(t, s).Header().Get(api.HeaderCostUSD); got != "0.000135" {
		t.Errorf("miss X-Cost-USD = %s, want 0.000135", got)
	}
	if got := metric(t, s, `cost_saved_usd_total{model="cheap"}`); got != 0 {
		t.Errorf("nothing saved yet, got %v", got)
	}
	send(t, s) // cache hit: free, and saves the real price
	if got := metric(t, s, `cost_saved_usd_total{model="cheap"}`); got < 0.000134 || got > 0.000136 {
		t.Errorf("cost_saved_usd_total = %v, want 0.000135", got)
	}
}

// The provider echoes the key in its error; the gateway must not log it or
// send it to the client.
func TestRealProviderKeyNotLogged(t *testing.T) {
	const key = "sk-test-SECRET-456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"message":"bad key ` + r.Header.Get("Authorization") + `"}}`))
	}))
	defer srv.Close()

	s, _ := newTestServer(false, cache.CoalesceOff)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	s.provider = provider.NewResilient(provider.NewReal(srv.URL, key, "small", "big", time.Second),
		provider.DefaultResilientConfig(), s.metrics)

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	r.Header.Set(api.HeaderAPIKey, "Bearer client-key")
	w := httptest.NewRecorder()
	s.handleChat(w, r)

	if w.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", w.Code)
	}
	if !strings.Contains(logs.String(), "provider error") {
		t.Fatalf("expected a provider error log line, got %s", logs.String())
	}
	if strings.Contains(logs.String(), key) || strings.Contains(w.Body.String(), key) {
		t.Errorf("key leaked: logs=%s body=%s", logs.String(), w.Body.String())
	}
}
