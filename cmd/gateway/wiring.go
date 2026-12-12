package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/api"
	"github.com/singhsaravjit/llm-gateway/internal/budget"
	"github.com/singhsaravjit/llm-gateway/internal/cache"
	"github.com/singhsaravjit/llm-gateway/internal/metrics"
	"github.com/singhsaravjit/llm-gateway/internal/provider"
	"github.com/singhsaravjit/llm-gateway/internal/queue"
	"github.com/singhsaravjit/llm-gateway/internal/ratelimit"
	"github.com/singhsaravjit/llm-gateway/internal/redisx"
	"github.com/singhsaravjit/llm-gateway/internal/router"

	"github.com/redis/go-redis/v9"
)

// setupError says which component failed to build; main logs it with the
// same message as before (e.g. "queue config").
type setupError struct {
	stage string
	err   error
}

func (e setupError) Error() string { return e.stage + ": " + e.err.Error() }
func (e setupError) Unwrap() error { return e.err }

// newServer builds every component from cfg (already validated by
// loadConfig). Each owner's Redis or in-memory version is picked by the
// *_BACKEND settings, so the handler never changes.
func newServer(cfg config, log *slog.Logger) (*server, error) {
	// One Redis client shared by every Redis-backed component (nil without REDIS_ADDR).
	rdb := newRedis(log, cfg)
	limiter := newLimiter(log, rdb, cfg)
	respCache := newCache(log, rdb, cfg)
	budgets := newBudget(log, rdb, cfg)
	reg := metrics.New()
	log.Info("cache settings", "enabled", cfg.CacheEnabled, "ttl", cfg.CacheTTL.String())
	if cfg.CheapShareOn {
		log.Info("router", "rule", "share", "cheap_share", cfg.CheapShare)
	} else {
		log.Info("router", "rule", "length", "max_cheap_chars", cfg.MaxCheapChars)
	}
	for m := range provider.Pricing { // so the dollars-saved panel starts at 0
		reg.Inc(`cost_saved_usd_total{model="`+m+`"}`, 0)
	}
	prov, cost := newProvider(log, cfg, reg)
	q, pacer, err := newQueue(log, rdb, prov, reg, cfg)
	if err != nil {
		return nil, setupError{"queue config", err}
	}
	coalescer, err := newCoalescer(log, rdb, respCache, reg, cfg)
	if err != nil {
		return nil, setupError{"coalescing config", err}
	}
	return &server{
		limiter:    limiter,
		budget:     budgets,
		cache:      cache.NewInstrumented(respCache, reg),
		cacheOn:    cfg.CacheEnabled,
		cacheTTL:   cfg.CacheTTL,
		reqTimeout: cfg.RequestTimeout,
		coalesce:   coalescer,
		router:     router.New(cfg.MaxCheapChars, cfg.CheapShare, cfg.CheapShareOn),
		provider:   prov,
		cost:       cost,
		queue:      q,
		pacer:      pacer,
		metrics:    reg,
		log:        log,
	}, nil
}

// newProvider builds one Resilient client shared by the direct path and the
// queue workers, so both get retries, breakers and fallback.
func newProvider(log *slog.Logger, cfg config, reg *metrics.Registry) (provider.Client, func(string, api.Usage) float64) {
	var base provider.Client = provider.NewHTTP(cfg.ProviderURL, cfg.ProviderAPIKey, cfg.ProviderTimeout)
	cost := provider.Cost
	if cfg.Provider == "real" {
		base = provider.NewReal(cfg.ProviderURL, cfg.ProviderAPIKey, cfg.ModelCheap, cfg.ModelStrong, cfg.ProviderTimeout)
		cost = provider.NewRealPricing(cfg.ModelCheap, cfg.ModelStrong, cfg.PriceCheap, cfg.PriceStrong).Cost
		log.Info("provider", "type", "real", "url", cfg.ProviderURL, "cheap", cfg.ModelCheap, "strong", cfg.ModelStrong,
			"cheap_usd_per_1m", cfg.PriceCheap, "strong_usd_per_1m", cfg.PriceStrong)
	} else {
		log.Info("provider", "type", "mock", "url", cfg.ProviderURL)
	}
	prov := provider.NewResilient(base,
		provider.ResilientConfig{MaxAttempts: cfg.RetryAttempts, BaseBackoff: cfg.RetryBase, MaxBackoff: cfg.RetryMax,
			BreakerFailures: cfg.BreakerFailures, BreakerOpenFor: cfg.BreakerOpen, Fallback: cfg.FallbackEnabled}, reg)
	log.Info("provider resilience", "attempts", cfg.RetryAttempts, "base_backoff", cfg.RetryBase.String(),
		"max_backoff", cfg.RetryMax.String(), "breaker_failures", cfg.BreakerFailures,
		"breaker_open", cfg.BreakerOpen.String(), "fallback", cfg.FallbackEnabled)
	return prov, cost
}

// newRedis builds the shared Redis client (nil when REDIS_ADDR is unset). An
// unreachable Redis is only a warning: each component has its own failure mode.
func newRedis(log *slog.Logger, cfg config) *redis.Client {
	if !cfg.RedisOn {
		return nil
	}
	client := redisx.New(cfg.Redis)
	o := client.Options()
	if err := redisx.Ping(context.Background(), client, time.Second); err != nil {
		log.Warn("redis unreachable at startup", "addr", o.Addr, "err", err)
	} else {
		log.Info("redis connected", "addr", o.Addr, "pool_size", o.PoolSize)
	}
	return client
}

// newLimiter: RATELIMIT_BACKEND local | redis, RATELIMIT_FAIL_MODE, RATELIMIT_REDIS_TIMEOUT_MS.
func newLimiter(log *slog.Logger, client *redis.Client, cfg config) ratelimit.Limiter {
	perMin, burst := cfg.RateLimitPerMin, cfg.RateLimitBurst
	if cfg.RateLimitBackend == "local" {
		log.Info("rate limiter", "backend", "local", "per_min", perMin, "burst", burst)
		return ratelimit.NewLocal(perMin, burst)
	}
	mode, _ := ratelimit.ParseFailMode(cfg.RateLimitFailMode) // checked in validate
	log.Info("rate limiter", "backend", "redis", "addr", client.Options().Addr, "per_min", perMin, "burst", burst,
		"fail_mode", cfg.RateLimitFailMode, "timeout", cfg.RateLimitTimeout.String())
	return ratelimit.NewRedis(client, perMin, burst,
		ratelimit.WithFailMode(mode), ratelimit.WithTimeout(cfg.RateLimitTimeout))
}

// newCache: CACHE_BACKEND memory | redis, CACHE_REDIS_TIMEOUT_MS.
func newCache(log *slog.Logger, client *redis.Client, cfg config) cache.Cache {
	if cfg.CacheBackend == "memory" {
		log.Info("cache", "backend", "memory")
		return cache.NewMemory()
	}
	log.Info("cache", "backend", "redis", "addr", client.Options().Addr, "timeout", cfg.CacheRedisTimeout.String())
	return cache.NewRedis(client, cache.WithTimeout(cfg.CacheRedisTimeout))
}

// newBudget: BUDGET_BACKEND memory | redis, TEAM_BUDGET_USD, TEAM_BUDGETS,
// BUDGET_ALERT_FRACTION, BUDGET_FAIL_MODE, BUDGET_REDIS_TIMEOUT_MS.
func newBudget(log *slog.Logger, client *redis.Client, cfg config) budget.Tracker {
	limits := cfg.Budgets
	if cfg.BudgetBackend == "memory" {
		log.Info("budget", "backend", "memory", "default_usd", limits.Default, "teams", len(limits.PerTeam))
		return budget.NewMemory(limits)
	}
	mode, _ := budget.ParseFailMode(cfg.BudgetFailMode) // checked in validate
	log.Info("budget", "backend", "redis", "default_usd", limits.Default, "teams", len(limits.PerTeam),
		"fail_mode", cfg.BudgetFailMode, "timeout", cfg.BudgetTimeout.String())
	return budget.NewRedis(client, limits, budget.WithFailMode(mode), budget.WithTimeout(cfg.BudgetTimeout))
}

// newQueue builds the overflow queue and the shared provider pacer (nil, nil
// with QUEUE_ENABLED=false, the Experiment 5 baseline). PROVIDER_RPS is shared
// by all nodes through Redis when the queue backend is redis.
func newQueue(log *slog.Logger, client *redis.Client, prov provider.Client, reg *metrics.Registry, c config) (queue.Queue, queue.Pacer, error) {
	if !c.QueueEnabled {
		log.Info("queue", "enabled", false)
		return nil, nil, nil
	}
	rps := c.ProviderRPS
	var pacer queue.Pacer = queue.Unpaced{}
	if rps > 0 {
		burst := c.ProviderBurst
		local := ratelimit.NewLocal(rps*60, burst)
		p := queue.LimiterPacer{Limiter: local, PerModel: c.ProviderRPSPerModel}
		if c.QueueBackend == "redis" {
			// Shared bucket for all nodes; while Redis errors, pace with this
			// node's own bucket instead of letting every call through.
			p.Limiter = ratelimit.NewRedis(client, rps*60, burst, ratelimit.WithKeyPrefix("rl:provider:"),
				ratelimit.WithFailMode(ratelimit.FailOpen))
			p.Fallback = local
			p.OnError = func(error) { reg.Inc("pacer_errors_total", 1) }
		}
		pacer = p
	}
	cfg := queue.Config{
		Max:         int64(c.QueueMax),
		Workers:     c.QueueWorkers,
		WaitTimeout: c.QueueWait,
		Exec:        prov.Complete,
		Pacer:       pacer,
		Obs:         reg,
	}
	if c.QueueBackend == "memory" {
		log.Info("queue", "backend", "memory", "max", cfg.Max, "workers", cfg.Workers, "provider_rps", rps)
		return queue.NewMemory(cfg), pacer, nil
	}
	node := c.NodeID
	if node == "" {
		node = hostname() + "-" + newID()[:6]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	q, err := queue.NewRedis(ctx, client, queue.RedisConfig{Config: cfg, NodeID: node, Visibility: c.QueueVisibility})
	if err != nil {
		return nil, nil, err
	}
	// While Redis is unavailable, requests wait in a local queue on this
	// node (same settings, local pacing) instead of going to the provider
	// directly, so provider 429s still never reach the client.
	localCfg := cfg
	if lp, ok := pacer.(queue.LimiterPacer); ok && lp.Fallback != nil {
		localCfg.Pacer = queue.LimiterPacer{Limiter: lp.Fallback, PerModel: lp.PerModel}
	}
	log.Info("queue", "backend", "redis", "node", node, "max", cfg.Max, "workers", cfg.Workers, "provider_rps", rps,
		"local_fallback", true)
	return &queue.Fallback{Primary: q, Local: queue.NewMemory(localCfg), Obs: reg}, pacer, nil
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "gateway"
	}
	return h
}

// newCoalescer: CACHE_COALESCE off | local | redis, CACHE_COALESCE_WAIT_MS,
// CACHE_COALESCE_POLL_MS. The redis lock TTL is REQUEST_TIMEOUT_MS + 1 s (the
// longest a direct provider call can take), so a crashed holder frees the key.
func newCoalescer(log *slog.Logger, client *redis.Client, c cache.Cache, reg *metrics.Registry, cfg config) (*cache.Coalescer, error) {
	mode := cfg.Coalesce
	if mode != cache.CoalesceRedis {
		log.Info("coalescing", "mode", mode)
		return cache.NewCoalescer(mode, c, reg)
	}
	lockTTL := cfg.RequestTimeout + time.Second // covers a direct provider call with its retries
	log.Info("coalescing", "mode", mode, "lock_ttl", lockTTL.String(), "wait", cfg.CoalesceWait.String(), "poll", cfg.CoalescePoll.String())
	return cache.NewCoalescer(mode, c, reg, cache.WithRedisLock(client, lockTTL),
		cache.WithWait(cfg.CoalesceWait, cfg.CoalescePoll), cache.WithLockTimeout(cfg.CacheRedisTimeout))
}
