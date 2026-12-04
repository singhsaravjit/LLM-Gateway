package provider

import "github.com/singhsaravjit/llm-gateway/internal/api"

// Price is USD per 1M tokens, the way providers publish it.
type Price struct {
	InPerM  float64
	OutPerM float64
}

// RealPricing is the price table for PROVIDER=real, keyed by the gateway's
// name (cheap / strong) and by the provider's model name. Unknown models cost 0.
type RealPricing map[string]Price

func NewRealPricing(cheapModel, strongModel string, cheap, strong Price) RealPricing {
	return RealPricing{"cheap": cheap, cheapModel: cheap, "strong": strong, strongModel: strong}
}

func (p RealPricing) Cost(model string, u api.Usage) float64 {
	pr, ok := p[model]
	if !ok {
		return 0
	}
	return (float64(u.PromptTokens)*pr.InPerM + float64(u.CompletionTokens)*pr.OutPerM) / 1e6
}
