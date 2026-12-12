package main

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/singhsaravjit/llm-gateway/internal/api"
)

type reqIDKey struct{}

// withRequestID keeps the client's X-Request-ID or makes a new one, echoes it
// in the response and puts it in the request context for the handler.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(api.HeaderRequestID)
		if id == "" {
			id = newID()
		}
		w.Header().Set(api.HeaderRequestID, id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reqIDKey{}, id)))
	})
}

// requestID returns the ID set by withRequestID. Tests call handleChat
// directly, so without the middleware it does the same thing itself.
func requestID(w http.ResponseWriter, r *http.Request) string {
	if id, ok := r.Context().Value(reqIDKey{}).(string); ok {
		return id
	}
	id := r.Header.Get(api.HeaderRequestID)
	if id == "" {
		id = newID()
	}
	w.Header().Set(api.HeaderRequestID, id)
	return id
}

// recoverPanic turns a panic in a handler into a 500 with the usual error
// JSON, so one bad request doesn't take the process down.
func (s *server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { // net/http's own way to abort a response
				panic(v)
			}
			s.metrics.Inc(`requests_total{result="internal_error"}`, 1)
			s.log.Error("panic recovered", "request_id", w.Header().Get(api.HeaderRequestID),
				"path", r.URL.Path, "err", fmt.Sprint(v), "stack", string(debug.Stack()))
			// writeErr and finish both set Content-Type before writing, so if it
			// is set the response has (most likely) started and we can't send a 500.
			// Not wrapping w keeps http.MaxBytesReader working as before.
			if w.Header().Get("Content-Type") == "" {
				writeErr(w, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}
