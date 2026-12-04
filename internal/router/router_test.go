package router

import (
	"fmt"
	"strings"
	"testing"

	"github.com/singhsaravjit/llm-gateway/internal/api"
)

func TestLengthRouter(t *testing.T) {
	r := LengthRouter{MaxCheapChars: 10}
	short := &api.ChatRequest{Messages: []api.Message{{Content: "hi"}}}
	long := &api.ChatRequest{Messages: []api.Message{{Content: strings.Repeat("x", 50)}}}
	if got := r.Route(short); got != Cheap {
		t.Errorf("short: got %s", got)
	}
	if got := r.Route(long); got != Strong {
		t.Errorf("long: got %s", got)
	}
	if got := r.Route(&api.ChatRequest{Model: Strong, Messages: short.Messages}); got != Strong {
		t.Errorf("explicit: got %s", got)
	}
	if got := r.Route(&api.ChatRequest{Model: "auto", Messages: long.Messages}); got != Strong {
		t.Errorf("auto: got %s", got)
	}
}

func prompt(i int) *api.ChatRequest {
	return &api.ChatRequest{Messages: []api.Message{{Role: "user", Content: fmt.Sprintf("question number %d", i)}}}
}

func cheapCount(r Router, n int) int {
	c := 0
	for i := 0; i < n; i++ {
		if r.Route(prompt(i)) == Cheap {
			c++
		}
	}
	return c
}

func TestShareRouterExtremes(t *testing.T) {
	if c := cheapCount(ShareRouter{CheapShare: 0}, 1000); c != 0 {
		t.Errorf("share 0: %d cheap, want 0", c)
	}
	if c := cheapCount(ShareRouter{CheapShare: 1}, 1000); c != 1000 {
		t.Errorf("share 1: %d cheap, want 1000", c)
	}
}

func TestShareRouterFractions(t *testing.T) {
	const n = 10000
	for _, share := range []float64{0.25, 0.5, 0.75} {
		got := float64(cheapCount(ShareRouter{CheapShare: share}, n)) / n
		if got < share-0.03 || got > share+0.03 {
			t.Errorf("share %.2f: got %.3f cheap", share, got)
		}
	}
}

func TestShareRouterSamePromptSameModel(t *testing.T) {
	r := ShareRouter{CheapShare: 0.5}
	for i := 0; i < 100; i++ {
		first := r.Route(prompt(i))
		for j := 0; j < 5; j++ {
			if got := r.Route(prompt(i)); got != first {
				t.Fatalf("prompt %d: got %s then %s", i, first, got)
			}
		}
	}
}

func TestShareRouterExplicitWins(t *testing.T) {
	for _, share := range []float64{0, 1} {
		r := ShareRouter{CheapShare: share}
		for _, m := range []string{Cheap, Strong, "gpt-4o-mini"} {
			req := prompt(1)
			req.Model = m
			if got := r.Route(req); got != m {
				t.Errorf("share %v, model %s: got %s", share, m, got)
			}
		}
	}
}

func TestNew(t *testing.T) {
	if _, ok := New(500, 0.5, true).(ShareRouter); !ok {
		t.Error("share on: want ShareRouter")
	}
	if r, ok := New(500, 0, false).(LengthRouter); !ok || r.MaxCheapChars != 500 {
		t.Error("share off: want LengthRouter")
	}
}
