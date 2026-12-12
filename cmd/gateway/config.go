package main

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/budget"
	"github.com/singhsaravjit/llm-gateway/internal/cache"
	"github.com/singhsaravjit/llm-gateway/internal/provider"
	"github.com/singhsaravjit/llm-gateway/internal/ratelimit"
	"github.com/singhsaravjit/llm-gateway/internal/redisx"
)

// All gateway settings, read once from the environment (names and defaults
// in docs/api.md). wiring.go builds the components from this.
type config struct {
	Port            string
	Provider        string // mock | real
	ProviderURL     string
	ProviderAPIKey  string
	ModelCheap      string // real provider model names for cheap / strong
	ModelStrong     string
	PriceCheap      provider.Price // USD per 1M tokens, PROVIDER=real only
	PriceStrong     provider.Price
	ProviderTimeout time.Duration // one provider attempt
	RequestTimeout  time.Duration // whole provider step, including retries
	ShutdownTimeout time.Duration
	MaxCheapChars   int
	CheapShare      float64 // ROUTER_CHEAP_SHARE, used only when CheapShareOn
	CheapShareOn    bool
	CacheEnabled    bool
	CacheTTL        time.Duration
	RetryAttempts   int // attempts per model, including the first
	RetryBase       time.Duration
	RetryMax        time.Duration
	BreakerFailures int
	BreakerOpen     time.Duration
	FallbackEnabled bool

	// Shared Redis client (REDIS_*, parsed by internal/redisx). RedisOn is
	// false without REDIS_ADDR. The *Backend fields below default to redis
	// when RedisOn, else to the in-memory version.
	Redis   redisx.Config
	RedisOn bool

	RateLimitPerMin   int
	RateLimitBurst    int
	RateLimitBackend  string // local | redis
	RateLimitFailMode string // as given, "" = open
	RateLimitTimeout  time.Duration

	CacheBackend      string // memory | redis
	CacheRedisTimeout time.Duration
	Coalesce          cache.CoalesceMode
	CoalesceWait      time.Duration
	CoalescePoll      time.Duration

	Budgets        budget.Limits // TEAM_BUDGET_USD, TEAM_BUDGETS, BUDGET_ALERT_FRACTION
	BudgetBackend  string        // memory | redis
	BudgetFailMode string        // as given, "" = open
	BudgetTimeout  time.Duration

	QueueEnabled        bool
	QueueBackend        string // memory | redis
	QueueMax            int
	QueueWorkers        int
	QueueWait           time.Duration
	QueueVisibility     time.Duration // 0 = queue default (wait + 30s)
	ProviderRPS         int           // 0 = no pacing
	ProviderBurst       int
	ProviderRPSPerModel bool
	NodeID              string // "" = hostname + random suffix
}

func loadConfig() (config, error) {
	var errs []error
	ms := func(key string, def int) time.Duration {
		return time.Duration(parseInt(key, def, &errs)) * time.Millisecond
	}
	prov := env("PROVIDER", "mock")
	defURL := "http://localhost:9000"
	if prov == "real" {
		defURL = "https://api.openai.com/v1"
	}
	c := config{
		Port:            env("PORT", "8080"),
		Provider:        prov,
		ProviderURL:     env("PROVIDER_URL", defURL),
		ProviderAPIKey:  os.Getenv("PROVIDER_API_KEY"),
		ModelCheap:      os.Getenv("MODEL_CHEAP"),
		ModelStrong:     os.Getenv("MODEL_STRONG"),
		ProviderTimeout: ms("PROVIDER_TIMEOUT_MS", 30000),
		RequestTimeout:  ms("REQUEST_TIMEOUT_MS", 60000),
		ShutdownTimeout: ms("SHUTDOWN_TIMEOUT_MS", 20000),
		MaxCheapChars:   parseInt("ROUTER_MAX_CHEAP_CHARS", 500, &errs),
		CacheEnabled:    parseBool("CACHE_ENABLED", true, &errs),
		CacheTTL:        time.Duration(parseInt("CACHE_TTL_SECONDS", 300, &errs)) * time.Second,
		RetryAttempts:   parseInt("RETRY_MAX_ATTEMPTS", 3, &errs),
		RetryBase:       ms("RETRY_BASE_BACKOFF_MS", 100),
		RetryMax:        ms("RETRY_MAX_BACKOFF_MS", 2000),
		BreakerFailures: parseInt("BREAKER_FAILURE_THRESHOLD", 5, &errs),
		BreakerOpen:     ms("BREAKER_OPEN_MS", 10000),
		FallbackEnabled: parseBool("FALLBACK_ENABLED", true, &errs),

		RateLimitPerMin:   parseInt("RATE_LIMIT_PER_MIN", 100, &errs),
		RateLimitBurst:    parseInt("RATE_LIMIT_BURST", 20, &errs),
		RateLimitFailMode: os.Getenv("RATELIMIT_FAIL_MODE"),
		RateLimitTimeout:  ms("RATELIMIT_REDIS_TIMEOUT_MS", 50),

		CacheRedisTimeout: ms("CACHE_REDIS_TIMEOUT_MS", 50),
		CoalesceWait:      ms("CACHE_COALESCE_WAIT_MS", 5000),
		CoalescePoll:      ms("CACHE_COALESCE_POLL_MS", 50),

		BudgetFailMode: os.Getenv("BUDGET_FAIL_MODE"),
		BudgetTimeout:  ms("BUDGET_REDIS_TIMEOUT_MS", 50),

		QueueMax:        parseInt("QUEUE_MAX", 1000, &errs),
		QueueWorkers:    parseInt("QUEUE_WORKERS", 8, &errs),
		QueueWait:       ms("QUEUE_WAIT_TIMEOUT_MS", 30000),
		QueueVisibility: ms("QUEUE_VISIBILITY_TIMEOUT_MS", 0),
		ProviderRPS:     parseInt("PROVIDER_RPS", 45, &errs),
		NodeID:          os.Getenv("NODE_ID"),
	}
	// -1 = not set; PROVIDER=real requires all four
	c.PriceCheap = provider.Price{InPerM: parseFloat("PRICE_CHEAP_IN_PER_M", -1, &errs),
		OutPerM: parseFloat("PRICE_CHEAP_OUT_PER_M", -1, &errs)}
	c.PriceStrong = provider.Price{InPerM: parseFloat("PRICE_STRONG_IN_PER_M", -1, &errs),
		OutPerM: parseFloat("PRICE_STRONG_OUT_PER_M", -1, &errs)}
	if os.Getenv("ROUTER_CHEAP_SHARE") != "" {
		c.CheapShareOn = true
		c.CheapShare = parseFloat("ROUTER_CHEAP_SHARE", 0, &errs)
	}

	rc, ok, err := redisx.ConfigFromEnv()
	if err != nil {
		errs = append(errs, err)
	}
	c.Redis, c.RedisOn = rc, ok
	c.RateLimitBackend = backendOr("RATELIMIT_BACKEND", "local", c.RedisOn)
	c.CacheBackend = backendOr("CACHE_BACKEND", "memory", c.RedisOn)
	c.BudgetBackend = backendOr("BUDGET_BACKEND", "memory", c.RedisOn)
	c.QueueBackend = backendOr("QUEUE_BACKEND", "memory", c.RedisOn)

	c.Coalesce, err = cache.ParseCoalesceMode(os.Getenv("CACHE_COALESCE"))
	if err != nil {
		errs = append(errs, err)
	}
	c.Budgets, err = budget.ParseLimits(os.Getenv("TEAM_BUDGETS"),
		parseFloat("TEAM_BUDGET_USD", 0, &errs), parseFloat("BUDGET_ALERT_FRACTION", 0.8, &errs))
	if err != nil {
		errs = append(errs, fmt.Errorf("TEAM_BUDGETS / BUDGET_ALERT_FRACTION: %w", err))
	}
	c.ProviderBurst = parseInt("PROVIDER_BURST", c.ProviderRPS, &errs)

	// These two were never parsed as bools: the queue is off only for
	// "false" or "0", per-model pacing is on only for "true". Keep that, and
	// reject anything else instead of guessing.
	switch v := os.Getenv("QUEUE_ENABLED"); v {
	case "", "true", "1":
		c.QueueEnabled = true
	case "false", "0":
	default:
		errs = append(errs, fmt.Errorf("QUEUE_ENABLED=%q is not true or false", v))
	}
	switch v := os.Getenv("PROVIDER_RPS_PER_MODEL"); v {
	case "true":
		c.ProviderRPSPerModel = true
	case "", "false":
	default:
		errs = append(errs, fmt.Errorf("PROVIDER_RPS_PER_MODEL=%q is not true or false", v))
	}

	errs = append(errs, c.validate()...)
	return c, errors.Join(errs...)
}

// backendOr returns env var key, or the default: redis when REDIS_ADDR is set.
func backendOr(key, local string, redisOn bool) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	if redisOn {
		return "redis"
	}
	return local
}

func (c config) validate() []error {
	var errs []error
	if p, err := strconv.Atoi(c.Port); err != nil || p < 1 || p > 65535 {
		errs = append(errs, fmt.Errorf("PORT %q is not a valid port", c.Port))
	}
	if u, err := url.Parse(c.ProviderURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("PROVIDER_URL %q must look like http://host:port", c.ProviderURL))
	}
	switch c.Provider {
	case "mock":
	case "real":
		if c.ProviderAPIKey == "" {
			errs = append(errs, errors.New("PROVIDER=real requires PROVIDER_API_KEY"))
		}
		if c.ModelCheap == "" || c.ModelStrong == "" {
			errs = append(errs, errors.New("PROVIDER=real requires MODEL_CHEAP and MODEL_STRONG"))
		}
		prices := map[string]float64{
			"PRICE_CHEAP_IN_PER_M": c.PriceCheap.InPerM, "PRICE_CHEAP_OUT_PER_M": c.PriceCheap.OutPerM,
			"PRICE_STRONG_IN_PER_M": c.PriceStrong.InPerM, "PRICE_STRONG_OUT_PER_M": c.PriceStrong.OutPerM,
		}
		for _, k := range []string{"PRICE_CHEAP_IN_PER_M", "PRICE_CHEAP_OUT_PER_M", "PRICE_STRONG_IN_PER_M", "PRICE_STRONG_OUT_PER_M"} {
			if prices[k] < 0 {
				errs = append(errs, fmt.Errorf("PROVIDER=real requires %s (USD per 1M tokens, >= 0)", k))
			}
		}
	default:
		errs = append(errs, fmt.Errorf("PROVIDER %q must be mock or real", c.Provider))
	}
	if c.ProviderTimeout <= 0 {
		errs = append(errs, errors.New("PROVIDER_TIMEOUT_MS must be > 0"))
	}
	if c.RequestTimeout < c.ProviderTimeout {
		errs = append(errs, errors.New("REQUEST_TIMEOUT_MS must be >= PROVIDER_TIMEOUT_MS"))
	}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("SHUTDOWN_TIMEOUT_MS must be > 0"))
	}
	if c.MaxCheapChars < 0 {
		errs = append(errs, errors.New("ROUTER_MAX_CHEAP_CHARS must be >= 0"))
	}
	if c.CheapShareOn && (c.CheapShare < 0 || c.CheapShare > 1) {
		errs = append(errs, errors.New("ROUTER_CHEAP_SHARE must be between 0 and 1"))
	}
	if c.CacheEnabled && c.CacheTTL <= 0 {
		errs = append(errs, errors.New("CACHE_TTL_SECONDS must be > 0 when the cache is on"))
	}
	if c.RetryAttempts < 1 {
		errs = append(errs, errors.New("RETRY_MAX_ATTEMPTS must be >= 1"))
	}
	if c.RetryBase <= 0 {
		errs = append(errs, errors.New("RETRY_BASE_BACKOFF_MS must be > 0"))
	}
	if c.RetryMax < c.RetryBase {
		errs = append(errs, errors.New("RETRY_MAX_BACKOFF_MS must be >= RETRY_BASE_BACKOFF_MS"))
	}
	if c.BreakerFailures < 1 {
		errs = append(errs, errors.New("BREAKER_FAILURE_THRESHOLD must be >= 1"))
	}
	if c.BreakerOpen <= 0 {
		errs = append(errs, errors.New("BREAKER_OPEN_MS must be > 0"))
	}
	return append(errs, c.validateComponents()...)
}

// validateComponents checks the limiter, cache, budget and queue settings.
// Backend errors keep the messages the new* functions used to return.
func (c config) validateComponents() []error {
	var errs []error
	backend := func(name, val string, want ...string) {
		for _, w := range want {
			if val == w {
				if val == "redis" && !c.RedisOn {
					errs = append(errs, fmt.Errorf("%s=redis requires REDIS_ADDR", name))
				}
				return
			}
		}
		errs = append(errs, fmt.Errorf("unknown %s %q (want %s|%s)", name, val, want[0], want[1]))
	}
	backend("RATELIMIT_BACKEND", c.RateLimitBackend, "local", "redis")
	backend("CACHE_BACKEND", c.CacheBackend, "memory", "redis")
	backend("BUDGET_BACKEND", c.BudgetBackend, "memory", "redis")
	backend("QUEUE_BACKEND", c.QueueBackend, "memory", "redis")

	if _, err := ratelimit.ParseFailMode(c.RateLimitFailMode); err != nil {
		errs = append(errs, fmt.Errorf("RATELIMIT_FAIL_MODE: %w", err))
	}
	if _, err := budget.ParseFailMode(c.BudgetFailMode); err != nil {
		errs = append(errs, fmt.Errorf("BUDGET_FAIL_MODE: %w", err))
	}
	if c.Coalesce == cache.CoalesceRedis {
		if !c.RedisOn || c.CacheBackend != "redis" {
			errs = append(errs, errors.New("CACHE_COALESCE=redis requires REDIS_ADDR and the redis cache backend"))
		}
		if !c.CacheEnabled || c.CacheTTL <= 0 {
			errs = append(errs, errors.New("CACHE_COALESCE=redis needs the cache on with CACHE_TTL_SECONDS > 0 (waiters read the answer from the cache)"))
		}
		if c.CoalesceWait < 0 || c.CoalescePoll <= 0 {
			errs = append(errs, errors.New("CACHE_COALESCE_WAIT_MS must be >= 0 and CACHE_COALESCE_POLL_MS > 0"))
		}
	}

	for _, v := range []struct {
		name string
		n    int64
	}{
		{"RATE_LIMIT_PER_MIN", int64(c.RateLimitPerMin)}, {"RATE_LIMIT_BURST", int64(c.RateLimitBurst)},
		{"RATELIMIT_REDIS_TIMEOUT_MS", int64(c.RateLimitTimeout)}, {"CACHE_REDIS_TIMEOUT_MS", int64(c.CacheRedisTimeout)},
		{"BUDGET_REDIS_TIMEOUT_MS", int64(c.BudgetTimeout)}, {"QUEUE_MAX", int64(c.QueueMax)},
		{"QUEUE_WORKERS", int64(c.QueueWorkers)}, {"QUEUE_WAIT_TIMEOUT_MS", int64(c.QueueWait)},
		{"QUEUE_VISIBILITY_TIMEOUT_MS", int64(c.QueueVisibility)}, {"PROVIDER_RPS", int64(c.ProviderRPS)},
		{"PROVIDER_BURST", int64(c.ProviderBurst)},
	} {
		if v.n < 0 {
			errs = append(errs, fmt.Errorf("%s must be >= 0", v.name))
		}
	}
	return errs
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func parseInt(key string, def int, errs *[]error) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s=%q is not a whole number", key, v))
		return def
	}
	return n
}

func parseFloat(key string, def float64, errs *[]error) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) {
		*errs = append(*errs, fmt.Errorf("%s=%q is not a number", key, v))
		return def
	}
	return f
}

func parseBool(key string, def bool, errs *[]error) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s=%q is not true or false", key, v))
		return def
	}
	return b
}
