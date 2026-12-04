package main

import (
	"strings"
	"testing"
	"time"
)

func clearConfigEnv(t *testing.T) {
	for _, k := range []string{"PORT", "PROVIDER_URL", "PROVIDER_API_KEY", "PROVIDER_TIMEOUT_MS", "REQUEST_TIMEOUT_MS",
		"SHUTDOWN_TIMEOUT_MS", "ROUTER_MAX_CHEAP_CHARS", "CACHE_ENABLED", "CACHE_TTL_SECONDS", "RETRY_MAX_ATTEMPTS",
		"RETRY_BASE_BACKOFF_MS", "RETRY_MAX_BACKOFF_MS", "BREAKER_FAILURE_THRESHOLD", "BREAKER_OPEN_MS", "FALLBACK_ENABLED", "ROUTER_CHEAP_SHARE", "PROVIDER", "MODEL_CHEAP", "MODEL_STRONG",
		"PRICE_CHEAP_IN_PER_M", "PRICE_CHEAP_OUT_PER_M", "PRICE_STRONG_IN_PER_M", "PRICE_STRONG_OUT_PER_M"} {
		t.Setenv(k, "")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	clearConfigEnv(t)
	c, err := loadConfig()
	if err != nil {
		t.Fatalf("defaults should be valid: %v", err)
	}
	if c.Port != "8080" || c.ProviderTimeout != 30*time.Second || c.RequestTimeout != 60*time.Second ||
		!c.CacheEnabled || c.CacheTTL != 5*time.Minute || c.MaxCheapChars != 500 {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if c.RetryAttempts != 3 || c.RetryBase != 100*time.Millisecond || c.RetryMax != 2*time.Second ||
		c.BreakerFailures != 5 || c.BreakerOpen != 10*time.Second || !c.FallbackEnabled {
		t.Errorf("unexpected retry/breaker defaults: %+v", c)
	}
	if c.CheapShareOn {
		t.Error("ROUTER_CHEAP_SHARE should be off by default")
	}
	if c.Provider != "mock" || c.ProviderURL != "http://localhost:9000" {
		t.Errorf("want the mock provider by default: %s %s", c.Provider, c.ProviderURL)
	}
}

func TestLoadConfigRealProvider(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("PROVIDER", "real")
	t.Setenv("PROVIDER_API_KEY", "sk-secret-value")
	_, err := loadConfig()
	if err == nil || !strings.Contains(err.Error(), "MODEL_CHEAP") {
		t.Errorf("want MODEL_CHEAP error, got %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "sk-secret-value") {
		t.Error("config error leaks the API key")
	}

	t.Setenv("PROVIDER_API_KEY", "")
	t.Setenv("MODEL_CHEAP", "gpt-4o-mini")
	t.Setenv("MODEL_STRONG", "gpt-4o")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "PROVIDER_API_KEY") {
		t.Errorf("want PROVIDER_API_KEY error, got %v", err)
	}

	t.Setenv("PROVIDER_API_KEY", "sk-secret-value")
	_, err = loadConfig()
	for _, k := range []string{"PRICE_CHEAP_IN_PER_M", "PRICE_CHEAP_OUT_PER_M", "PRICE_STRONG_IN_PER_M", "PRICE_STRONG_OUT_PER_M"} {
		if err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("want %s error, got %v", k, err)
		}
	}

	t.Setenv("PRICE_CHEAP_IN_PER_M", "0.15")
	t.Setenv("PRICE_CHEAP_OUT_PER_M", "0.60")
	t.Setenv("PRICE_STRONG_IN_PER_M", "2.50")
	t.Setenv("PRICE_STRONG_OUT_PER_M", "10")
	c, err := loadConfig()
	if err != nil || c.ProviderURL != "https://api.openai.com/v1" || c.ModelCheap != "gpt-4o-mini" ||
		c.PriceCheap.OutPerM != 0.60 || c.PriceStrong.InPerM != 2.50 {
		t.Errorf("valid real config: %+v err=%v", c, err)
	}

	t.Setenv("PRICE_STRONG_OUT_PER_M", "-1")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "PRICE_STRONG_OUT_PER_M") {
		t.Errorf("want PRICE_STRONG_OUT_PER_M error for a negative price, got %v", err)
	}

	clearConfigEnv(t)
	t.Setenv("PROVIDER", "openai")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "PROVIDER") {
		t.Errorf("want PROVIDER error, got %v", err)
	}
}

func TestLoadConfigCheapShare(t *testing.T) {
	for _, v := range []string{"0", "0.25", "1"} {
		clearConfigEnv(t)
		t.Setenv("ROUTER_CHEAP_SHARE", v)
		c, err := loadConfig()
		if err != nil || !c.CheapShareOn {
			t.Errorf("%s: on=%v err=%v", v, c.CheapShareOn, err)
		}
	}
	for _, v := range []string{"-0.1", "1.5", "half", "NaN"} {
		clearConfigEnv(t)
		t.Setenv("ROUTER_CHEAP_SHARE", v)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "ROUTER_CHEAP_SHARE") {
			t.Errorf("%s: want ROUTER_CHEAP_SHARE error, got %v", v, err)
		}
	}
}

func TestLoadConfigBadRetrySettings(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("RETRY_MAX_ATTEMPTS", "0")
	t.Setenv("RETRY_BASE_BACKOFF_MS", "500")
	t.Setenv("RETRY_MAX_BACKOFF_MS", "100")
	t.Setenv("BREAKER_FAILURE_THRESHOLD", "0")
	t.Setenv("FALLBACK_ENABLED", "maybe")
	_, err := loadConfig()
	for _, k := range []string{"RETRY_MAX_ATTEMPTS", "RETRY_MAX_BACKOFF_MS", "BREAKER_FAILURE_THRESHOLD", "FALLBACK_ENABLED"} {
		if err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("error does not mention %s: %v", k, err)
		}
	}
}

func TestLoadConfigReportsEveryBadValue(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("PROVIDER_TIMEOUT_MS", "3o000")
	t.Setenv("PROVIDER_URL", "localhost:9000")
	t.Setenv("CACHE_ENABLED", "yes please")
	t.Setenv("PORT", "99999")
	_, err := loadConfig()
	if err == nil {
		t.Fatal("want an error for bad config")
	}
	for _, k := range []string{"PROVIDER_TIMEOUT_MS", "PROVIDER_URL", "CACHE_ENABLED", "PORT"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("error does not mention %s: %v", k, err)
		}
	}
}

func TestLoadConfigRequestTimeoutBelowProviderTimeout(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("PROVIDER_TIMEOUT_MS", "5000")
	t.Setenv("REQUEST_TIMEOUT_MS", "1000")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "REQUEST_TIMEOUT_MS") {
		t.Errorf("want REQUEST_TIMEOUT_MS error, got %v", err)
	}
}
