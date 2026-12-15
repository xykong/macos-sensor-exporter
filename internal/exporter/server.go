package exporter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// ServerConfig configures the hardened Prometheus HTTP server.
type ServerConfig struct {
	ListenAddress  string
	Port           int
	MetricsPath    string
	MetricsMode    MetricsMode
	IncludeGoStats bool
	Build          BuildInfo
	Logger         *slog.Logger
}

// Serve starts the hardened HTTP server and shuts down gracefully on SIGINT/SIGTERM.
func Serve(ctx context.Context, engine *Engine, cfg ServerConfig) error {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	reg := prometheus.NewRegistry()
	if cfg.IncludeGoStats {
		reg.MustRegister(
			collectors.NewGoCollector(),
			collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		)
	}
	reg.MustRegister(NewPrometheusCollector(engine, cfg.MetricsMode, cfg.Build))

	mux := http.NewServeMux()
	mux.Handle(cfg.MetricsPath, promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorHandling: promhttp.ContinueOnError,
		Timeout:       15 * time.Second,
	}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w,
			"<html><head><title>macos-sensor-exporter</title></head><body><h1>macos-sensor-exporter %s</h1><p><a href=\"%s\">Metrics</a> | <a href=\"/healthz\">Health</a></p></body></html>\n",
			cfg.Build.Version, cfg.MetricsPath,
		)
	})

	addr := cfg.ListenAddress
	if addr == "" {
		addr = fmt.Sprintf(":%d", cfg.Port)
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting macos-sensor-exporter",
			"version", cfg.Build.Version,
			"commit", cfg.Build.Commit,
			"addr", addr,
			"metrics_path", cfg.MetricsPath,
			"metrics_mode", string(cfg.MetricsMode),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		engine.Close()
		return err
	case <-sigCtx.Done():
		logger.Info("shutting down macos-sensor-exporter gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		engine.Close()
		return err
	}
}
