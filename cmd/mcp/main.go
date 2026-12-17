// Package main provides the MCP server for Flesh and Blood card data.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	mcp "github.com/mark3labs/mcp-go/server"
	"github.com/oleiade/goagain/internal/data"
	fabmcp "github.com/oleiade/goagain/internal/mcp"
	"github.com/oleiade/goagain/internal/middleware"
	"github.com/oleiade/goagain/internal/observability"
	"github.com/oleiade/goagain/internal/server"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	mode := flag.String("mode", "stdio", "Transport mode: stdio or http")
	port := flag.Int("port", 8081, "HTTP port (only used in http mode)")
	flag.Parse()

	if envMode := os.Getenv("MCP_MODE"); envMode != "" {
		*mode = envMode
	}
	if envPort := os.Getenv("MCP_PORT"); envPort != "" {
		if p, atoiErr := strconv.Atoi(envPort); atoiErr == nil {
			*port = p
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	otelConfig := observability.LoadOTelConfig("goagain-mcp")
	otelShutdown, err := observability.SetupOTelSDK(ctx, otelConfig)
	if err != nil {
		return fmt.Errorf("setting up otel: %w", err)
	}
	// Timeout has to comfortably exceed the HTTP graceful-shutdown window
	// (30s) plus a safety margin for the final OTLP batch, otherwise the
	// last spans/metrics/logs are dropped on shutdown.
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		err = errors.Join(err, otelShutdown(shutdownCtx))
	}()

	obsConfig := observability.LoadConfig("goagain-mcp")
	logger := observability.SetupLogger(obsConfig)

	var metrics *observability.Metrics
	if obsConfig.MetricsEnabled {
		metrics = observability.NewMetrics(obsConfig.ServiceName)
	}

	logger.Info("Loading card data...")
	store, err := data.NewStore(metrics)
	if err != nil {
		return fmt.Errorf("loading data: %w", err)
	}

	dataStats, _ := store.Stats()
	observability.LogDataLoaded(logger, dataStats)

	mcpServer := fabmcp.NewServer(store, logger, metrics)

	switch *mode {
	case "stdio":
		return runStdio(mcpServer, logger)
	case "http":
		return runHTTP(ctx, mcpServer, *port, logger, metrics)
	default:
		return fmt.Errorf("unknown mode %q (want stdio or http)", *mode)
	}
}

func runStdio(mcpServer *fabmcp.Server, logger *slog.Logger) error {
	observability.LogStartup(logger, "mcp-stdio", "stdio")
	if err := mcp.ServeStdio(mcpServer.MCPServer()); err != nil {
		return fmt.Errorf("stdio server: %w", err)
	}
	return nil
}

func runHTTP(ctx context.Context, mcpServer *fabmcp.Server, port int, logger *slog.Logger, metrics *observability.Metrics) error {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "ok",
		})
	})

	// MCP endpoint (handles /mcp by default)
	mux.Handle("/", newMCPHandler(mcpServer))

	// Share the same trusted-proxy and rate-limit semantics as the REST API.
	// Without these, MCP HTTP mode would be the softest target on the deployment
	// and would let any reachable client exhaust the search_card_text path.
	trustedProxies := loadTrustedProxies(logger)
	rps := loadRateLimitRPS()
	clientIP := observability.GetClientIPFunc(trustedProxies)

	var handler http.Handler = mux
	handler = middleware.SecurityHeaders()(handler)
	handler = middleware.RateLimit(ctx, middleware.RateLimitConfig{RPS: rps}, metrics, clientIP)(handler)
	if metrics != nil {
		handler = metrics.MetricsMiddleware(mcpPathNormalizer())(handler)
	}
	handler = observability.LoggingMiddleware(logger, clientIP)(handler)
	handler = observability.RequestIDMiddleware(handler)
	handler = middleware.Recover(logger)(handler)
	handler = otelhttp.NewHandler(handler, "goagain-mcp",
		otelhttp.WithMessageEvents(otelhttp.ReadEvents, otelhttp.WriteEvents),
		otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/health" }),
	)

	srv := server.New("mcp-http", port, logger, handler)
	return srv.Run(ctx)
}

// newMCPHandler serves MCP over Streamable HTTP without sessions. No tool
// keeps state between calls, so each request stands alone and any instance
// can answer it. In the default stateful mode every legacy initialize added a
// session that was never pruned: 40,000 of them grew memory by 400 MB.
// Clients on protocol 2026-07-28 or later never open sessions anyway.
//
// GET, which opens a stream for server-initiated notifications, answers 405:
// this server sends none, and an idle stream would only hold a connection.
func newMCPHandler(mcpServer *fabmcp.Server) http.Handler {
	return mcp.NewStreamableHTTPServer(mcpServer.MCPServer(),
		mcp.WithStateLess(true),
		mcp.WithDisableStreaming(true),
	)
}

// loadTrustedProxies mirrors api.LoadConfig's TRUSTED_PROXIES parse so MCP
// can extract client IPs the same way the REST API does, without importing
// internal/api (which would pull the entire REST handler graph and embedded
// OpenAPI spec into the MCP binary). Refuses /0 CIDRs for the same reason
// api.LoadConfig does — a one-line trust-the-world misconfiguration.
func loadTrustedProxies(logger *slog.Logger) []*net.IPNet {
	raw := os.Getenv("TRUSTED_PROXIES")
	if raw == "" {
		return nil
	}
	var out []*net.IPNet
	for cidr := range strings.SplitSeq(raw, ",") {
		cidr = strings.TrimSpace(cidr)
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			sanitized := strings.ReplaceAll(strings.ReplaceAll(cidr, "\n", ""), "\r", "")
			logger.Warn("Invalid CIDR in TRUSTED_PROXIES", slog.String("cidr", sanitized))
			continue
		}
		if ones, _ := ipNet.Mask.Size(); ones == 0 {
			logger.Warn("Refusing /0 CIDR in TRUSTED_PROXIES", slog.String("cidr", ipNet.String()))
			continue
		}
		out = append(out, ipNet)
	}
	return out
}

func loadRateLimitRPS() int {
	if v := os.Getenv("RATE_LIMIT_RPS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 100
}

// mcpRoutes is the allowlist of paths actually registered on the mux in
// runHTTP above: GET /health and the streamable-http MCP endpoint mounted at
// "/", which mcp-go serves under the conventional path /mcp regardless of the
// URL requested (it does not check r.URL.Path against its endpointPath when
// used as a plain http.Handler). Anything else collapses to "/other".
var mcpRoutes = map[string]bool{
	"/mcp":    true,
	"/health": true,
}

// mcpPathNormalizer returns a path normalizer for MCP HTTP endpoints.
func mcpPathNormalizer() func(string) string {
	return func(path string) string {
		if mcpRoutes[path] {
			return path
		}
		return "/other"
	}
}
