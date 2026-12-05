package main

import (
	"testing"
	"time"
)

func TestErrRatePerModel(t *testing.T) {
	c := cfg{errorRate: 0.1, strongErr: 0.5, cheapErr: 0, downAt: -1, upAt: -1}
	for model, want := range map[string]float64{"strong": 0.5, "cheap": 0, "gpt-4o": 0.1} {
		if got := c.errRate(model, time.Second); got != want {
			t.Errorf("%s: got %v, want %v", model, got, want)
		}
	}
}

func TestErrRateStrongWindow(t *testing.T) {
	s := time.Second
	c := cfg{strongErr: 0.1, downAt: 10 * s, upAt: 25 * s}
	cases := []struct {
		model string
		at    time.Duration
		want  float64
	}{
		{"strong", 9 * s, 0.1},
		{"strong", 10 * s, 1},
		{"strong", 24 * s, 1},
		{"strong", 25 * s, 0.1},
		{"cheap", 15 * s, 0}, // only strong goes down
	}
	for _, tc := range cases {
		if got := c.errRate(tc.model, tc.at); got != tc.want {
			t.Errorf("%s at %v: got %v, want %v", tc.model, tc.at, got, tc.want)
		}
	}
	// no STRONG_UP_AT: down until the end
	c.upAt = -1
	if got := c.errRate("strong", time.Hour); got != 1 {
		t.Errorf("no up time: got %v, want 1", got)
	}
}
