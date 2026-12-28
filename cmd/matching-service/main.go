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

	"github.com/project-symphony-suite/matching-service/internal/config"
	"github.com/project-symphony-suite/matching-service/internal/httpapi"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error("service stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	store := httpapi.NewMemoryRideStore()
	if cfg.RedisURL != "" {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		redisStore, err := httpapi.NewRedisRideStore(ctx, cfg.RedisURL)
		cancel()
		if err != nil {
			return err
		}
		defer func() {
			if err := redisStore.Close(); err != nil {
				logger.Error("close redis", "error", err)
			}
		}()
		store = redisStore
	}
	handler, err := httpapi.NewHandlerWithRideStore(store)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           requestLogging(logger, handler),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: time.Minute,
	}
	logger.Info("listening", "addr", cfg.HTTPAddr)
	return serve(ctx, server)
}

func serve(ctx context.Context, server *http.Server) error {
	done := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		done <- server.Shutdown(shutdownCtx)
	})
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	if !stop() {
		return errors.Join(err, <-done)
	}
	return err
}

func requestLogging(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		logger.Info("http request", "method", r.Method, "path", r.URL.Path, "duration_ms", time.Since(start).Milliseconds(), "request_id", w.Header().Get("X-Request-ID"))
	})
}
