package queue

import (
	"context"
	"errors"

	"github.com/singhsaravjit/llm-gateway/internal/api"
)

// Fallback is the shared queue with a local backup: requests go to Primary
// (Redis), and if Primary is unavailable (Redis down or not answering) they
// wait in Local (in-process) instead of going straight to the provider. That
// keeps "a provider 429 never reaches the client while the queue is on" true
// during Redis trouble; only the queue bound and pacing become per node.
type Fallback struct {
	Primary Queue
	Local   Queue
	Obs     Observer
}

func (f *Fallback) Submit(ctx context.Context, model string, req *api.ChatRequest) (*api.ChatResponse, error) {
	resp, err := f.Primary.Submit(ctx, model, req)
	if !errors.Is(err, ErrUnavailable) {
		return resp, err
	}
	if f.Obs != nil {
		f.Obs.Inc("queue_fallback_total", 1)
	}
	return f.Local.Submit(ctx, model, req)
}

// Depth is the shared depth (all nodes) plus this node's local backlog.
func (f *Fallback) Depth(ctx context.Context) (int64, error) {
	l, _ := f.Local.Depth(ctx)
	p, err := f.Primary.Depth(ctx)
	return p + l, err
}

func (f *Fallback) Close() error {
	return errors.Join(f.Primary.Close(), f.Local.Close())
}
