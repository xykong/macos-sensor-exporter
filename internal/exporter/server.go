package exporter

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"os/signal"
	"path"
	"strings"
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

// ValidateMetricsPath verifies that metricsPath is a safe, literal, non-reserved HTTP path
// before registering handlers on http.ServeMux (preventing route panics or ambiguity).
func ValidateMetricsPath(metricsPath string) error {
	if metricsPath == "" {
		return fmt.Errorf("metrics path must not be empty")
	}
	if !strings.HasPrefix(metricsPath, "/") {
		return fmt.Errorf("metrics path %q must start with '/'", metricsPath)
	}
	if strings.ContainsAny(metricsPath, " \t\r\n?#") {
		return fmt.Errorf("metrics path %q must not contain whitespace, query, or fragment characters", metricsPath)
	}
	if strings.Contains(metricsPath, "//") {
		return fmt.Errorf("metrics path %q must not contain duplicate slashes", metricsPath)
	}
	cleaned := path.Clean(metricsPath)
	if cleaned != metricsPath {
		return fmt.Errorf("metrics path %q must be a normalized literal path (e.g. %q)", metricsPath, cleaned)
	}
	if metricsPath == "/" || metricsPath == "/healthz" {
		return fmt.Errorf("metrics path %q conflicts with a reserved route ('/' or '/healthz')", metricsPath)
	}
	return nil
}

// NewHTTPHandler constructs the Prometheus registry and hardened HTTP handler without binding a socket.
func NewHTTPHandler(engine *Engine, cfg ServerConfig) (http.Handler, *prometheus.Registry, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if err := ValidateMetricsPath(cfg.MetricsPath); err != nil {
		return nil, nil, err
	}

	reg := prometheus.NewRegistry()
	if cfg.IncludeGoStats {
		if err := reg.Register(collectors.NewGoCollector()); err != nil {
			return nil, nil, err
		}
		if err := reg.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})); err != nil {
			return nil, nil, err
		}
	}
	if err := RegisterCollectors(reg, engine, cfg.MetricsMode, cfg.Build); err != nil {
		return nil, nil, err
	}

	mux := http.NewServeMux()
	mux.Handle(cfg.MetricsPath, promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorLog:            slog.NewLogLogger(logger.Handler(), slog.LevelError),
		ErrorHandling:       promhttp.ContinueOnError,
		MaxRequestsInFlight: 8,
		Timeout:             12 * time.Second,
	}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w,
			"<html><head><title>macos-sensor-exporter</title></head><body><h1>macos-sensor-exporter %s</h1><p><a href=\"%s\">Metrics</a> | <a href=\"/healthz\">Health</a></p></body></html>\n",
			html.EscapeString(cfg.Build.Version), html.EscapeString(cfg.MetricsPath),
		)
	})

	return mux, reg, nil
}

// Serve starts the hardened HTTP server and shuts down cleanly within bounded time on SIGINT/SIGTERM.
func Serve(ctx context.Context, engine *Engine, cfg ServerConfig) error {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	handler, _, err := NewHTTPHandler(engine, cfg)
	if err != nil {
		return err
	}

	addr := cfg.ListenAddress
	if addr == "" {
		addr = fmt.Sprintf(":%d", cfg.Port)
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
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
		// Immediately gate new scrapes and cancel Go-level loops so handlers unblock cleanly.
		engine.BeginShutdown()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		srvErr := srv.Shutdown(shutdownCtx)
		closeErr := engine.CloseWithTimeout(2 * time.Second)
		if srvErr != nil {
			return srvErr
		}
		return closeErr
	}
}
