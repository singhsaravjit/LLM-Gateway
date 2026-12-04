// Package router — owner: Preshit.
//
// Picks a model for each request. A request can force a model with its
// "model" field; otherwise "" / "auto" is routed by prompt length
// (LengthRouter) or by a fixed cheap share for Experiment 6 (ShareRouter).
package router

import (
	"crypto/sha256"
	"encoding/binary"
	"math"

	"github.com/singhsaravjit/llm-gateway/internal/api"
)

const (
	Cheap  = "cheap"
	Strong = "strong"
)

type Router interface {
	Route(req *api.ChatRequest) string
}

// New returns a ShareRouter when shareOn is set, else a LengthRouter.
func New(maxCheapChars int, cheapShare float64, shareOn bool) Router {
	if shareOn {
		return ShareRouter{CheapShare: cheapShare}
	}
	return LengthRouter{MaxCheapChars: maxCheapChars}
}

// explicit returns the model the request asked for, if it asked for one.
func explicit(req *api.ChatRequest) (string, bool) {
	switch req.Model {
	case "", "auto":
		return "", false
	}
	return req.Model, true // cheap, strong or a concrete model
}

// LengthRouter sends short prompts to the cheap model and long ones to the strong model.
type LengthRouter struct {
	MaxCheapChars int
}

func (r LengthRouter) Route(req *api.ChatRequest) string {
	if m, ok := explicit(req); ok {
		return m
	}
	n := 0
	for _, m := range req.Messages {
		n += len(m.Content)
	}
	if n <= r.MaxCheapChars {
		return Cheap
	}
	return Strong
}

// ShareRouter sends about CheapShare (0..1) of requests to cheap. The choice
// comes from a hash of the messages, so the same prompt always gets the same
// model and its cache entry stays valid.
type ShareRouter struct {
	CheapShare float64
}

func (r ShareRouter) Route(req *api.ChatRequest) string {
	if m, ok := explicit(req); ok {
		return m
	}
	if bucket(req.Messages) < r.CheapShare {
		return Cheap
	}
	return Strong
}

// bucket maps the messages to a number in [0, 1).
func bucket(msgs []api.Message) float64 {
	h := sha256.New()
	for _, m := range msgs {
		h.Write([]byte(m.Role))
		h.Write([]byte{0})
		h.Write([]byte(m.Content))
		h.Write([]byte{0})
	}
	// top 53 bits so the division is exact in a float64
	return float64(binary.BigEndian.Uint64(h.Sum(nil))>>11) / math.Exp2(53)
}
