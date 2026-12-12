package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/api"
	"github.com/singhsaravjit/llm-gateway/internal/budget"
	"github.com/singhsaravjit/llm-gateway/internal/cache"
	"github.com/singhsaravjit/llm-gateway/internal/queue"
	"github.com/singhsaravjit/llm-gateway/internal/ratelimit"
	"github.com/singhsaravjit/llm-gateway/internal/redisx/redistest"
)

// clearAllEnv is clearConfigEnv plus the component settings moved in #30.
func clearAllEnv(t *testing.T) {
	clearConfigEnv(t)
	for _, k := range []string{"REDIS_ADDR", "REDIS_POOL_SIZE", "REDIS_DIAL_TIMEOUT_MS", "REDIS_READ_TIMEOUT_MS",
		"REDIS_WRITE_TIMEOUT_MS", "REDIS_MAX_RETRIES", "RATE_LIMIT_PER_MIN", "RATE_LIMIT_BURST", "RATELIMIT_BACKEND",
		"RATELIMIT_FAIL_MODE", "RATELIMIT_REDIS_TIMEOUT_MS", "CACHE_BACKEND", "CACHE_REDIS_TIMEOUT_MS", "CACHE_COALESCE",
		"CACHE_COALESCE_WAIT_MS", "CACHE_COALESCE_POLL_MS", "TEAM_BUDGET_USD", "TEAM_BUDGETS", "BUDGET_ALERT_FRACTION",
		"BUDGET_BACKEND", "BUDGET_FAIL_MODE", "BUDGET_REDIS_TIMEOUT_MS", "QUEUE_ENABLED", "QUEUE_BACKEND", "QUEUE_MAX",
		"QUEUE_WORKERS", "QUEUE_WAIT_TIMEOUT_MS", "QUEUE_VISIBILITY_TIMEOUT_MS", "PROVIDER_RPS", "PROVIDER_BURST",
		"PROVIDER_RPS_PER_MODEL", "NODE_ID"} {
		t.Setenv(k, "")
	}
}

func TestLoadConfigComponentDefaults(t *testing.T) {
	clearAllEnv(t)
	c, err := loadConfig()
	if err != nil {
		t.Fatalf("defaults should be valid: %v", err)
	}
	if c.RedisOn || c.RateLimitBackend != "local" || c.CacheBackend != "memory" || c.BudgetBackend != "memory" ||
		c.QueueBackend != "memory" {
		t.Errorf("without REDIS_ADDR want in-memory backends: %+v", c)
	}
	if c.RateLimitPerMin != 100 || c.RateLimitBurst != 20 || c.RateLimitTimeout != 50*time.Millisecond ||
		c.CacheRedisTimeout != 50*time.Millisecond || c.BudgetTimeout != 50*time.Millisecond {
		t.Errorf("unexpected limiter/redis defaults: %+v", c)
	}
	if c.Coalesce != cache.CoalesceOff || c.CoalesceWait != 5*time.Second || c.CoalescePoll != 50*time.Millisecond {
		t.Errorf("unexpected coalescing defaults: %+v", c)
	}
	if c.Budgets.Default != 0 || len(c.Budgets.PerTeam) != 0 || c.Budgets.AlertFraction != 0.8 {
		t.Errorf("unexpected budget defaults: %+v", c.Budgets)
	}
	if !c.QueueEnabled || c.QueueMax != 1000 || c.QueueWorkers != 8 || c.QueueWait != 30*time.Second ||
		c.QueueVisibility != 0 || c.ProviderRPS != 45 || c.ProviderBurst != 45 || c.ProviderRPSPerModel || c.NodeID != "" {
		t.Errorf("unexpected queue defaults: %+v", c)
	}

	t.Setenv("REDIS_ADDR", "localhost:6379")
	t.Setenv("PROVIDER_RPS", "10") // burst follows the rate when not set
	c, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !c.RedisOn || c.Redis.Addr != "localhost:6379" || c.RateLimitBackend != "redis" || c.CacheBackend != "redis" ||
		c.BudgetBackend != "redis" || c.QueueBackend != "redis" || c.ProviderBurst != 10 {
		t.Errorf("with REDIS_ADDR want redis backends: %+v", c)
	}
	t.Setenv("RATELIMIT_BACKEND", "local") // explicit backend wins
	t.Setenv("CACHE_BACKEND", "memory")
	if c, _ = loadConfig(); c.RateLimitBackend != "local" || c.CacheBackend != "memory" {
		t.Errorf("explicit backends ignored: %s %s", c.RateLimitBackend, c.CacheBackend)
	}
}

func TestLoadConfigComponentSettings(t *testing.T) {
	clearAllEnv(t)
	for k, v := range map[string]string{"RATE_LIMIT_PER_MIN": "600", "RATE_LIMIT_BURST": "10", "TEAM_BUDGETS": "a=5, b=2.5",
		"TEAM_BUDGET_USD": "1", "BUDGET_ALERT_FRACTION": "0", "QUEUE_MAX": "100", "QUEUE_WAIT_TIMEOUT_MS": "500",
		"PROVIDER_BURST": "7", "PROVIDER_RPS_PER_MODEL": "true", "NODE_ID": "n1", "CACHE_COALESCE": "local"} {
		t.Setenv(k, v)
	}
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.RateLimitPerMin != 600 || c.RateLimitBurst != 10 || c.Budgets.PerTeam["b"] != 2.5 || c.Budgets.Default != 1 ||
		c.Budgets.AlertFraction != 0 || c.QueueMax != 100 || c.QueueWait != 500*time.Millisecond || c.ProviderBurst != 7 ||
		!c.ProviderRPSPerModel || c.NodeID != "n1" || c.Coalesce != cache.CoalesceLocal {
		t.Errorf("settings not read: %+v", c)
	}
}

// QUEUE_ENABLED keeps its old meaning: off only for "false" or "0".
func TestLoadConfigQueueEnabled(t *testing.T) {
	for v, want := range map[string]bool{"": true, "true": true, "1": true, "false": false, "0": false} {
		clearAllEnv(t)
		t.Setenv("QUEUE_ENABLED", v)
		if c, err := loadConfig(); err != nil || c.QueueEnabled != want {
			t.Errorf("QUEUE_ENABLED=%q: enabled=%v err=%v, want %v", v, c.QueueEnabled, err, want)
		}
	}
}

func TestLoadConfigBadComponentSettings(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"RATELIMIT_BACKEND=memcached", `unknown RATELIMIT_BACKEND "memcached"`},
		{"RATELIMIT_BACKEND=redis", "RATELIMIT_BACKEND=redis requires REDIS_ADDR"},
		{"CACHE_BACKEND=redis", "CACHE_BACKEND=redis requires REDIS_ADDR"},
		{"BUDGET_BACKEND=redis", "BUDGET_BACKEND=redis requires REDIS_ADDR"},
		{"QUEUE_BACKEND=kafka", `unknown QUEUE_BACKEND "kafka"`},
		{"RATELIMIT_FAIL_MODE=half", "RATELIMIT_FAIL_MODE"},
		{"BUDGET_FAIL_MODE=shut", "BUDGET_FAIL_MODE"},
		{"TEAM_BUDGETS=a=lots", "TEAM_BUDGETS"},
		{"BUDGET_ALERT_FRACTION=2", "BUDGET_ALERT_FRACTION"},
		{"TEAM_BUDGET_USD=ten", "TEAM_BUDGET_USD"},
		{"RATE_LIMIT_PER_MIN=1e3", "RATE_LIMIT_PER_MIN"},
		{"RATE_LIMIT_BURST=-1", "RATE_LIMIT_BURST must be >= 0"},
		{"QUEUE_MAX=-5", "QUEUE_MAX must be >= 0"},
		{"QUEUE_WORKERS=many", "QUEUE_WORKERS"},
		{"PROVIDER_RPS=-1", "PROVIDER_RPS must be >= 0"},
		{"QUEUE_ENABLED=nope", "QUEUE_ENABLED"},
		{"PROVIDER_RPS_PER_MODEL=1", "PROVIDER_RPS_PER_MODEL"},
		{"CACHE_COALESCE=global", "CACHE_COALESCE"},
		{"CACHE_COALESCE=redis", "CACHE_COALESCE=redis requires REDIS_ADDR and the redis cache backend"},
		{"REDIS_ADDR=localhost:6379 REDIS_POOL_SIZE=big", "REDIS_POOL_SIZE"},
	} {
		clearAllEnv(t)
		for _, kv := range strings.Fields(tc.env) {
			k, v, _ := strings.Cut(kv, "=")
			t.Setenv(k, v)
		}
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error containing %q, got %v", tc.env, tc.want, err)
		}
	}
}

func TestLoadConfigRedisCoalescingNeedsCache(t *testing.T) {
	clearAllEnv(t)
	t.Setenv("REDIS_ADDR", "localhost:6379")
	t.Setenv("CACHE_COALESCE", "redis")
	if _, err := loadConfig(); err != nil {
		t.Fatalf("redis coalescing with a redis cache should be valid: %v", err)
	}
	t.Setenv("CACHE_ENABLED", "false")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "needs the cache on") {
		t.Errorf("want cache-on error, got %v", err)
	}
	t.Setenv("CACHE_ENABLED", "")
	t.Setenv("CACHE_BACKEND", "memory")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "redis cache backend") {
		t.Errorf("want redis cache backend error, got %v", err)
	}
}

// mockLLM is a tiny provider that answers every chat request.
func mockLLM(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.ChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(api.ChatResponse{ID: "m", Model: req.Model, Usage: testUsage})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func sendTo(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	r.Header.Set(api.HeaderAPIKey, "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w
}

func TestNewServerInMemory(t *testing.T) {
	clearAllEnv(t)
	t.Setenv("PROVIDER_URL", mockLLM(t).URL)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.queue.Close()
	if _, ok := s.limiter.(*ratelimit.Local); !ok {
		t.Errorf("limiter is %T, want *ratelimit.Local", s.limiter)
	}
	if _, ok := s.budget.(*budget.Memory); !ok {
		t.Errorf("budget is %T, want *budget.Memory", s.budget)
	}
	if _, ok := s.queue.(*queue.Memory); !ok {
		t.Errorf("queue is %T, want *queue.Memory", s.queue)
	}
	if s.coalesce.Mode() != cache.CoalesceOff || !s.cacheOn {
		t.Errorf("coalesce=%s cacheOn=%v", s.coalesce.Mode(), s.cacheOn)
	}

	h := s.routes()
	if got := sendTo(t, h).Header().Get(api.HeaderCache); got != "MISS" {
		t.Errorf("first request X-Cache=%s, want MISS", got)
	}
	w := sendTo(t, h)
	if w.Header().Get(api.HeaderCache) != "HIT" || w.Header().Get(api.HeaderRequestID) == "" {
		t.Errorf("second request X-Cache=%s X-Request-ID=%q, want HIT and an ID",
			w.Header().Get(api.HeaderCache), w.Header().Get(api.HeaderRequestID))
	}
}

// Same with REDIS_ADDR set: every component gets its Redis version.
func TestNewServerRedis(t *testing.T) {
	mr, _ := redistest.Start(t)
	clearAllEnv(t)
	t.Setenv("PROVIDER_URL", mockLLM(t).URL)
	t.Setenv("REDIS_ADDR", mr.Addr())
	t.Setenv("CACHE_COALESCE", "redis")
	t.Setenv("NODE_ID", "test-node")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.queue.Close()
	if _, ok := s.limiter.(*ratelimit.Redis); !ok {
		t.Errorf("limiter is %T, want *ratelimit.Redis", s.limiter)
	}
	if _, ok := s.budget.(*budget.Redis); !ok {
		t.Errorf("budget is %T, want *budget.Redis", s.budget)
	}
	if _, ok := s.queue.(*queue.Fallback); !ok {
		t.Errorf("queue is %T, want *queue.Fallback", s.queue)
	}
	if s.coalesce.Mode() != cache.CoalesceRedis {
		t.Errorf("coalesce=%s, want redis", s.coalesce.Mode())
	}
	h := s.routes()
	sendTo(t, h)
	if got := sendTo(t, h).Header().Get(api.HeaderCache); got != "HIT" {
		t.Errorf("second request X-Cache=%s, want HIT from Redis", got)
	}
	if len(mr.Keys()) == 0 {
		t.Error("nothing was written to Redis")
	}
}
