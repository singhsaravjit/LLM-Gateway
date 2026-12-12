// Command gateway is the LLM request gateway (owner of the HTTP core: Preshit).
//
// config.go reads the settings, wiring.go builds the components from them
// (in-memory by default, each owner's Redis version with REDIS_ADDR or
// *_BACKEND=redis), server.go has the handler and middleware.go wraps it.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := loadConfig()
	if err != nil {
		log.Error("invalid config", "err", err)
		os.Exit(1)
	}
	s, err := newServer(cfg, log)
	if err != nil {
		var se setupError
		if errors.As(err, &se) {
			log.Error(se.stage, "err", se.err)
		} else {
			log.Error("startup failed", "err", err)
		}
		os.Exit(1)
	}
	if s.queue != nil {
		go s.reportQueueDepth()
	}

	addr := ":" + cfg.Port
	log.Info("gateway listening", "addr", addr)
	srv := &http.Server{Addr: addr, Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second}

	// ECS sends SIGTERM when a task is replaced; Ctrl+C sends an interrupt locally.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case err := <-errCh:
		log.Error("server stopped", "err", err)
		os.Exit(1)
	case <-ctx.Done():
	}

	// Stop accepting new connections and wait for in-flight requests to finish.
	log.Info("shutting down", "drain_timeout", cfg.ShutdownTimeout.String())
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	err = srv.Shutdown(sctx)
	cancel()
	if err != nil {
		log.Error("shutdown timed out, some requests were cut off", "err", err)
		os.Exit(1)
	}
	log.Info("gateway stopped")
}
