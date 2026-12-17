package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// TestLoadOTelConfig_Defaults verifies the zero-env baseline. We don't compare
// the whole struct because durations/version may shift; we just pin the values
// that matter for the review's TLS finding.
func TestLoadOTelConfig_Defaults(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_SERVICE_VERSION", "")
	t.Setenv("OTEL_ENVIRONMENT", "")

	cfg := LoadOTelConfig("default-svc")
	if cfg.ServiceName != "default-svc" {
		t.Errorf("ServiceName = %q, want default-svc", cfg.ServiceName)
	}
	if cfg.OTLPEndpoint != "" {
		t.Errorf("OTLPEndpoint should default to empty (stdout exporters), got %q", cfg.OTLPEndpoint)
	}
	if cfg.OTLPInsecure {
		t.Errorf("OTLPInsecure must default to false so TLS is the default for remote endpoints")
	}
	if cfg.Environment != "development" {
		t.Errorf("Environment = %q, want development", cfg.Environment)
	}
}

func TestLoadOTelConfig_Overrides(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "override-svc")
	t.Setenv("OTEL_SERVICE_VERSION", "9.9.9")
	t.Setenv("OTEL_ENVIRONMENT", "production")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector.example.com:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "")

	cfg := LoadOTelConfig("ignored")
	if cfg.ServiceName != "override-svc" {
		t.Errorf("ServiceName = %q, want override-svc", cfg.ServiceName)
	}
	if cfg.ServiceVersion != "9.9.9" {
		t.Errorf("ServiceVersion = %q, want 9.9.9", cfg.ServiceVersion)
	}
	if cfg.Environment != "production" {
		t.Errorf("Environment = %q, want production", cfg.Environment)
	}
	if cfg.OTLPEndpoint != "https://collector.example.com:4318" {
		t.Errorf("OTLPEndpoint = %q", cfg.OTLPEndpoint)
	}
	if cfg.OTLPInsecure {
		t.Errorf("OTLPInsecure should remain false without explicit opt-in")
	}
}

// TestLoadOTelConfig_InsecureFlag tightens the Medium #11 fix. The set of
// accepted truthy values must include lower/upper/mixed case so operators
// can use whichever convention they like, but unknown strings must NOT
// flip the bit (fail safe → TLS on).
func TestLoadOTelConfig_InsecureFlag(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"true", true},
		{"TRUE", true},
		{"True", true},
		{"1", true},
		{"yes", true},
		{"YES", true},
		{"false", false},
		{"0", false},
		{"no", false},
		{"bogus", false},
		{"", false},
	}
	for _, tc := range cases {
		t.Run(tc.val, func(t *testing.T) {
			t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", tc.val)
			cfg := LoadOTelConfig("svc")
			if cfg.OTLPInsecure != tc.want {
				t.Errorf("OTEL_EXPORTER_OTLP_INSECURE=%q → OTLPInsecure=%v, want %v", tc.val, cfg.OTLPInsecure, tc.want)
			}
		})
	}
}

// Spans carry attacker-controlled strings (url.path from otelhttp, MCP tool
// names). Protobuf strings must be valid UTF-8, and before OTel v1.48.0 one bad
// byte failed marshalling for the whole batch, dropping every span in it. We
// used to wrap the exporter to scrub them; the OTLP transform now does it
// itself. This pins that upstream behavior so an upgrade that regresses it
// fails here instead of silently dropping traces in production.
func TestOTLPTraceExporter_AcceptsInvalidUTF8(t *testing.T) {
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	exp, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpoint(strings.TrimPrefix(srv.URL, "http://")),
		otlptracehttp.WithInsecure(),
	)
	if err != nil {
		t.Fatalf("otlptracehttp.New: %v", err)
	}
	defer func() { _ = exp.Shutdown(context.Background()) }()

	rec := tracetest.NewSpanRecorder()
	tp := trace.NewTracerProvider(trace.WithSpanProcessor(rec))
	_, span := tp.Tracer("test").Start(context.Background(), "mcp.tool.search\xff")
	span.SetAttributes(
		attribute.String("url.path", "/v1/cards/\xff\xfe"),
		attribute.StringSlice("tags", []string{"ok", "bad\xfe"}),
	)
	span.AddEvent("event\xff", oteltrace.WithAttributes(attribute.String("k\xff", "v\xfe")))
	span.End()

	if err := exp.ExportSpans(context.Background(), rec.Ended()); err != nil {
		t.Fatalf("export of a span carrying invalid UTF-8 failed: %v", err)
	}
	if received.Load() != 1 {
		t.Fatalf("collector received %d requests, want 1", received.Load())
	}
}

// The endpoint takes either form the README documents. A base URL gets each
// signal's path appended, and its scheme decides TLS, overriding INSECURE.
func TestOTLPExporters_EndpointForms(t *testing.T) {
	tests := []struct {
		endpoint string // HOSTPORT is replaced by the fake collector's address
		insecure string
		want     []string
	}{
		{"HOSTPORT", "true", []string{"/v1/logs", "/v1/metrics", "/v1/traces"}},
		{"http://HOSTPORT", "false", []string{"/v1/logs", "/v1/metrics", "/v1/traces"}},
		{"http://HOSTPORT/otlp", "false", []string{"/otlp/v1/logs", "/otlp/v1/metrics", "/otlp/v1/traces"}},
		{"http://HOSTPORT/otlp/", "", []string{"/otlp/v1/logs", "/otlp/v1/metrics", "/otlp/v1/traces"}},
	}
	for _, tt := range tests {
		t.Run(tt.endpoint, func(t *testing.T) {
			var mu sync.Mutex
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				mu.Lock()
				got = append(got, r.URL.Path)
				mu.Unlock()
			}))
			defer srv.Close()

			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", strings.ReplaceAll(tt.endpoint, "HOSTPORT", srv.Listener.Addr().String()))
			t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", tt.insecure)
			cfg := LoadOTelConfig("test")
			ctx := context.Background()
			res := resource.Empty()

			tp, err := newTracerProvider(ctx, cfg, res)
			if err != nil {
				t.Fatal(err)
			}
			mp, err := newMeterProvider(ctx, cfg, res)
			if err != nil {
				t.Fatal(err)
			}
			lp, err := newLoggerProvider(ctx, cfg, res)
			if err != nil {
				t.Fatal(err)
			}

			_, span := tp.Tracer("test").Start(ctx, "span")
			span.End()
			counter, err := mp.Meter("test").Int64Counter("requests")
			if err != nil {
				t.Fatal(err)
			}
			counter.Add(ctx, 1)
			var rec otellog.Record
			rec.SetEventName("hello")
			lp.Logger("test").Emit(ctx, rec)

			for name, flush := range map[string]func(context.Context) error{
				"traces": tp.ForceFlush, "metrics": mp.ForceFlush, "logs": lp.ForceFlush,
			} {
				if err := flush(ctx); err != nil {
					t.Errorf("flush %s: %v", name, err)
				}
			}
			_ = tp.Shutdown(ctx)
			_ = mp.Shutdown(ctx)
			_ = lp.Shutdown(ctx)

			mu.Lock()
			defer mu.Unlock()
			slices.Sort(got)
			got = slices.Compact(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("collector paths = %v, want %v", got, tt.want)
			}
		})
	}
}

// A host:port endpoint, including one url.Parse reads as an opaque URL with
// a "host.docker.internal" scheme, must keep going through WithEndpoint.
func TestSignalURL(t *testing.T) {
	tests := []struct {
		endpoint, want string
		ok             bool
	}{
		{"localhost:4318", "", false},
		{"127.0.0.1:4318", "", false},
		{"host.docker.internal:4318", "", false},
		{"https://otlp.example.com/otlp", "https://otlp.example.com/otlp/v1/traces", true},
		{"http://collector:4318", "http://collector:4318/v1/traces", true},
	}
	for _, tt := range tests {
		got, ok := signalURL(tt.endpoint, "v1/traces")
		if got != tt.want || ok != tt.ok {
			t.Errorf("signalURL(%q) = %q, %v; want %q, %v", tt.endpoint, got, ok, tt.want, tt.ok)
		}
	}
}
