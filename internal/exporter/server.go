package exporter

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// literalMetricsPathRe enforces a strict literal path alphabet (rejecting Go 1.22 ServeMux
// wildcards `{name}`, percent-escapes `/%68ealthz`, whitespace, queries, and control bytes).
var literalMetricsPathRe = regexp.MustCompile(`^/[A-Za-z0-9._~/-]+$`)

// ServerConfig configures the hardened Prometheus HTTP server.
type ServerConfig struct {
	ListenAddress  string
	Port           int
	MetricsPath    string
	MetricsMode    MetricsMode
	IncludeGoStats bool
	CloseTimeout   time.Duration
	Build          BuildInfo
	Logger         *slog.Logger
}

// ValidateMetricsPath verifies that metricsPath is a safe, literal, non-reserved HTTP path
// before constructing the HTTP handler (preventing ServeMux syntax panics or route shadowing).
func ValidateMetricsPath(metricsPath string) error {
	if metricsPath == "" {
		return fmt.Errorf("metrics path must not be empty")
	}
	if !literalMetricsPathRe.MatchString(metricsPath) {
		return fmt.Errorf("metrics path %q must be a literal absolute path using only [A-Za-z0-9._~/-]", metricsPath)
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

// NewHTTPHandler constructs the Prometheus registry and hardened exact-path HTTP handler
// without binding a socket. Uses exact URL.Path matching rather than Go 1.22 ServeMux
// pattern syntax, and HTTPErrorOnError so total hardware acquisition failures return HTTP 500.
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

	promHandler := promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorLog:            slog.NewLogLogger(logger.Handler(), slog.LevelError),
		ErrorHandling:       promhttp.HTTPErrorOnError,
		MaxRequestsInFlight: 8,
		Timeout:             12 * time.Second,
	})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case cfg.MetricsPath:
			promHandler.ServeHTTP(w, r)
		case "/healthz":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if engine.IsStalled() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("STALLED\n"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK\n"))
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w,
				"<html><head><title>macos-sensor-exporter</title></head><body><h1>macos-sensor-exporter %s</h1><p><a href=\"%s\">Metrics</a> | <a href=\"/healthz\">Health</a></p></body></html>\n",
				html.EscapeString(cfg.Build.Version), html.EscapeString(cfg.MetricsPath),
			)
		default:
			http.NotFound(w, r)
		}
	})

	return handler, reg, nil
}

// Serve starts the hardened HTTP server and shuts down cleanly within bounded time on
// SIGINT/SIGTERM or on permanent native stall (returning ErrNativeStall so LaunchAgent KeepAlive restarts).
func Serve(ctx context.Context, engine *Engine, cfg ServerConfig) error {
	addr := cfg.ListenAddress
	if addr == "" {
		addr = fmt.Sprintf(":%d", cfg.Port)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serveWithListener(ctx, ln, engine, cfg)
}

func serveWithListener(ctx context.Context, ln net.Listener, engine *Engine, cfg ServerConfig) error {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	handler, _, err := NewHTTPHandler(engine, cfg)
	if err != nil {
		_ = ln.Close()
		return err
	}

	closeTimeout := cfg.CloseTimeout
	if closeTimeout <= 0 {
		closeTimeout = 2 * time.Second
	}

	srv := &http.Server{
		Addr:              ln.Addr().String(),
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
			"addr", ln.Addr().String(),
			"metrics_path", cfg.MetricsPath,
			"metrics_mode", string(cfg.MetricsMode),
		)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		_ = engine.CloseWithTimeout(closeTimeout)
		return err
	case <-engine.FatalStall():
		logger.Error("exporter permanently stalled; closing listener and exiting non-zero for supervisor restart")
		engine.BeginShutdown()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		// CloseWithTimeout waits on inFlightWG so Closer.Close() never races a wedged native handle.
		_ = engine.CloseWithTimeout(closeTimeout)
		return ErrNativeStall
	case <-sigCtx.Done():
		logger.Info("shutting down macos-sensor-exporter gracefully")
		// Immediately gate new scrapes and cancel Go-level loops so handlers unblock cleanly.
		engine.BeginShutdown()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		srvErr := srv.Shutdown(shutdownCtx)
		closeErr := engine.CloseWithTimeout(closeTimeout)
		if srvErr != nil {
			return srvErr
		}
		return closeErr
	}
}
