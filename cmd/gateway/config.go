package main

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/provider"
)

// Core gateway settings. Component settings (limiter, budget, queue, cache
// backend) are still read in their new* functions until #30.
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
	errs = append(errs, c.validate()...)
	return c, errors.Join(errs...)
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
	return errs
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
