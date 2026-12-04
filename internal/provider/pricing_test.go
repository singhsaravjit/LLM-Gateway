package provider

import (
	"math"
	"testing"

	"github.com/singhsaravjit/llm-gateway/internal/api"
)

func TestRealPricingCost(t *testing.T) {
	p := NewRealPricing("small-model", "big-model", Price{InPerM: 0.15, OutPerM: 0.60}, Price{InPerM: 2.50, OutPerM: 10})
	u := api.Usage{PromptTokens: 1000, CompletionTokens: 500, TotalTokens: 1500}
	cases := []struct {
		model string
		want  float64
	}{
		{"cheap", 0.00045},       // 1000*0.15/1M + 500*0.60/1M
		{"small-model", 0.00045}, // same price under the provider's name
		{"strong", 0.0075},       // 1000*2.50/1M + 500*10/1M
		{"big-model", 0.0075},
		{"unknown-model", 0},
	}
	for _, c := range cases {
		if got := p.Cost(c.model, u); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s: got %v, want %v", c.model, got, c.want)
		}
	}
	// one million input tokens costs exactly the input price
	if got := p.Cost("strong", api.Usage{PromptTokens: 1_000_000}); math.Abs(got-2.5) > 1e-9 {
		t.Errorf("1M input tokens: got %v, want 2.5", got)
	}
}

// The real table must not change the mock prices.
func TestMockPricingUnchanged(t *testing.T) {
	u := api.Usage{PromptTokens: 1000, CompletionTokens: 1000}
	if got := Cost("cheap", u); math.Abs(got-0.00075) > 1e-12 {
		t.Errorf("mock cheap: got %v", got)
	}
	if got := Cost("strong", u); math.Abs(got-0.0125) > 1e-12 {
		t.Errorf("mock strong: got %v", got)
	}
}
