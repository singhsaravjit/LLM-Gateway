package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/singhsaravjit/llm-gateway/internal/api"
)

// Real calls an OpenAI-compatible chat completions API (OpenAI, Groq, ...).
// It maps the gateway's cheap/strong names to the provider's model names.
type Real struct {
	URL    string            // full chat completions URL
	APIKey string            // sent as a Bearer token, never put in errors
	Models map[string]string // "cheap" -> e.g. "gpt-4o-mini"
	Client *http.Client
}

// NewReal takes the API base URL in the OpenAI SDK style, e.g.
// https://api.openai.com/v1, and appends /chat/completions.
func NewReal(baseURL, apiKey, cheapModel, strongModel string, timeout time.Duration) *Real {
	return &Real{
		URL:    strings.TrimRight(baseURL, "/") + "/chat/completions",
		APIKey: apiKey,
		Models: map[string]string{"cheap": cheapModel, "strong": strongModel},
		Client: &http.Client{Timeout: timeout},
	}
}

// only the fields real APIs accept (no_cache is ours and would get a 400)
type realRequest struct {
	Model     string        `json:"model"`
	Messages  []api.Message `json:"messages"`
	MaxTokens int           `json:"max_tokens,omitempty"`
}

func (p *Real) Complete(ctx context.Context, model string, req *api.ChatRequest) (*api.ChatResponse, error) {
	name, tier := p.Models[model]
	if !tier {
		name = model // explicit concrete model, sent as is
	}
	body, err := json.Marshal(realRequest{Model: name, Messages: req.Messages, MaxTokens: req.MaxTokens})
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+p.APIKey)
	resp, err := p.Client.Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, &StatusError{Code: resp.StatusCode, Body: p.redact(string(b))}
	}
	var cr api.ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		return nil, err
	}
	if tier {
		cr.Model = model // keep cheap/strong, like Resilient does
	}
	return &cr, nil
}

// redact removes the key in case the provider echoes it back in an error.
func (p *Real) redact(s string) string {
	if p.APIKey == "" {
		return s
	}
	return strings.ReplaceAll(s, p.APIKey, "[redacted]")
}
