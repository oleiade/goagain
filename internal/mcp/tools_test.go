package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/oleiade/goagain/internal/data"
	"github.com/oleiade/goagain/internal/domain"
	"github.com/oleiade/goagain/internal/observability"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// --- Helper-function tests ---

func TestGetStringArg(t *testing.T) {
	cases := []struct {
		name string
		args any
		key  string
		want string
	}{
		{"present string", map[string]any{"k": "v"}, "k", "v"},
		{"missing key", map[string]any{"x": "v"}, "k", ""},
		{"wrong type (number)", map[string]any{"k": 42}, "k", ""},
		{"nil args", nil, "k", ""},
		{"non-map args", "scalar", "k", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := getStringArg(tc.args, tc.key); got != tc.want {
				t.Errorf("getStringArg(%v, %q) = %q, want %q", tc.args, tc.key, got, tc.want)
			}
		})
	}
}

func TestGetIntArg(t *testing.T) {
	cases := []struct {
		name       string
		args       any
		key        string
		defaultVal int
		want       int
	}{
		// JSON unmarshals numeric values as float64; this is the most important case.
		{"float64 from JSON", map[string]any{"limit": float64(20)}, "limit", 5, 20},
		{"native int", map[string]any{"limit": 30}, "limit", 5, 30},
		{"missing key uses default", map[string]any{}, "limit", 5, 5},
		{"wrong type uses default", map[string]any{"limit": "20"}, "limit", 5, 5},
		{"nil args uses default", nil, "limit", 7, 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := getIntArg(tc.args, tc.key, tc.defaultVal); got != tc.want {
				t.Errorf("getIntArg = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLimitArg(t *testing.T) {
	cases := []struct {
		name string
		args any
		want int
	}{
		{"missing uses default", map[string]any{}, 20},
		{"in range", map[string]any{"limit": float64(7)}, 7},
		{"zero uses default", map[string]any{"limit": float64(0)}, 20},
		{"negative uses default", map[string]any{"limit": float64(-1)}, 20},
		{"over max is capped", map[string]any{"limit": float64(500)}, 50},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := limitArg(tc.args, 20, 50); got != tc.want {
				t.Errorf("limitArg = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestGetBoolArg(t *testing.T) {
	cases := []struct {
		name string
		args any
		key  string
		want bool
	}{
		{"true", map[string]any{"k": true}, "k", true},
		{"false", map[string]any{"k": false}, "k", false},
		{"missing", map[string]any{}, "k", false},
		{"wrong type", map[string]any{"k": "true"}, "k", false},
		{"nil", nil, "k", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := getBoolArg(tc.args, tc.key); got != tc.want {
				t.Errorf("getBoolArg = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFormatJSON(t *testing.T) {
	out := formatJSON(map[string]any{"a": 1, "b": "two"})
	var round map[string]any
	if err := json.Unmarshal([]byte(out), &round); err != nil {
		t.Fatalf("formatJSON produced invalid JSON: %v\n%s", err, out)
	}
	if round["b"] != "two" {
		t.Errorf("roundtrip mismatch: %v", round)
	}
}

func TestFormatCardSummary_OmitsEmpty(t *testing.T) {
	card := &domain.Card{UniqueID: "id1", Name: "Test", TypeText: "Action"}
	out := formatCardSummary(card)

	// Required fields present
	for _, k := range []string{"unique_id", "name", "type_text"} {
		if _, ok := out[k]; !ok {
			t.Errorf("missing required key %q", k)
		}
	}
	// Empty-string optional fields are dropped
	for _, k := range []string{"pitch", "cost", "power", "defense"} {
		if _, ok := out[k]; ok {
			t.Errorf("unexpected key %q for zero-value card", k)
		}
	}

	// Populated optional fields show up
	card.Pitch, card.Cost = "1", "2"
	out = formatCardSummary(card)
	if out["pitch"] != "1" || out["cost"] != "2" {
		t.Errorf("expected pitch=1 cost=2; got %v", out)
	}
}

// --- recordResultCount integration tests ---

// TestRecordResultCount_NoRecorderIsNoOp documents that recordResultCount
// silently does nothing outside an instrumentTool wrapper. Handlers must
// be safe to call from tests / direct invocation.
func TestRecordResultCount_NoRecorderIsNoOp(t *testing.T) {
	// Should not panic; nothing observable to assert.
	recordResultCount(context.Background(), 42)
}

func TestRecordResultCount_WritesToRecorder(t *testing.T) {
	rec := &resultRecorder{}
	ctx := context.WithValue(context.Background(), resultCountCtxKey{}, rec)
	recordResultCount(ctx, 17)
	if rec.count != 17 {
		t.Errorf("recorder count = %d, want 17", rec.count)
	}
}

// capturingHandler stores slog.Records for later inspection. It's safe for
// concurrent use because the OTel slog bridge sometimes flushes async.
type capturingHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *capturingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *capturingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}
func (h *capturingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *capturingHandler) WithGroup(string) slog.Handler      { return h }

// attrInt returns the int64 value of an attribute by key, or -1 if absent.
func attrInt(r slog.Record, key string) int64 {
	got := int64(-1)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			got = a.Value.Int64()
			return false
		}
		return true
	})
	return got
}

func TestInstrumentTool_PropagatesRecordedResultCount(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	cap := &capturingHandler{}
	logger := slog.New(cap)

	s := NewServer(store, logger, nil)

	handler := func(ctx context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		recordResultCount(ctx, 42)
		return mcpgo.NewToolResultText("ok"), nil
	}

	wrapped := s.instrumentTool("test_tool", handler)
	if _, err := wrapped(context.Background(), mcpgo.CallToolRequest{}); err != nil {
		t.Fatalf("wrapped handler returned error: %v", err)
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	if len(cap.records) == 0 {
		t.Fatalf("expected at least one log record from instrumentTool")
	}
	found := false
	for _, r := range cap.records {
		if attrInt(r, "result_count") == 42 {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("no log record with result_count=42; saw %d records", len(cap.records))
	}
}

func TestInstrumentTool_FallsBackToOneForSingleResult(t *testing.T) {
	// Single-result handlers (get_card, get_keyword, ...) don't call
	// recordResultCount. The wrapper should infer 1 from a non-error result.
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	cap := &capturingHandler{}
	s := NewServer(store, slog.New(cap), nil)

	handler := func(_ context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		return mcpgo.NewToolResultText("ok"), nil // no recordResultCount
	}
	if _, err := s.instrumentTool("test_tool", handler)(context.Background(), mcpgo.CallToolRequest{}); err != nil {
		t.Fatalf("wrapped handler returned error: %v", err)
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	found := false
	for _, r := range cap.records {
		if attrInt(r, "result_count") == 1 {
			found = true
		}
	}
	if !found {
		t.Errorf("expected result_count=1 fallback; saw %d records", len(cap.records))
	}
}

func TestInstrumentTool_RecordsZeroOnError(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	cap := &capturingHandler{}
	s := NewServer(store, slog.New(cap), nil)

	handler := func(_ context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		return nil, errors.New("boom")
	}
	if _, err := s.instrumentTool("test_tool", handler)(context.Background(), mcpgo.CallToolRequest{}); err == nil {
		t.Fatalf("expected error from handler, got nil")
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	found := false
	for _, r := range cap.records {
		if attrInt(r, "result_count") == 0 && r.Level == slog.LevelError {
			found = true
		}
	}
	if !found {
		t.Errorf("expected error log with result_count=0; saw %d records", len(cap.records))
	}
}

// --- search_cards tool tests ---

func callSearchCards(t *testing.T, s *Server, args map[string]any) *mcpgo.CallToolResult {
	t.Helper()
	tool := s.MCPServer().GetTool("search_cards")
	if tool == nil {
		t.Fatalf("search_cards tool not registered")
	}
	req := mcpgo.CallToolRequest{}
	req.Params.Arguments = args
	result, err := tool.Handler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func TestSearchCards_LegalInFiltersToLegalCards(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	result := callSearchCards(t, s, map[string]any{"legal_in": "cc", "limit": float64(50)})
	if result.IsError {
		t.Fatalf("unexpected error result: %v", result)
	}

	text := result.Content[0].(mcpgo.TextContent).Text
	var payload struct {
		Results []struct {
			UniqueID string `json:"unique_id"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, text)
	}
	if len(payload.Results) == 0 {
		t.Fatalf("expected at least one result for legal_in=cc")
	}
	for _, r := range payload.Results {
		card := store.GetCardByID(r.UniqueID)
		if card == nil {
			t.Fatalf("returned card %s not found in store", r.UniqueID)
		}
		if !card.GetLegality(domain.FormatCC).Legal {
			t.Errorf("card %s is not legal in cc but was returned", r.UniqueID)
		}
	}
}

func TestSearchCards_InvalidLegalInIsError(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	result := callSearchCards(t, s, map[string]any{"legal_in": "modern"})
	if !result.IsError {
		t.Errorf("expected IsError for invalid legal_in, got success")
	}
}

func TestSearchCards_ResponseIncludesTotal(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	result := callSearchCards(t, s, map[string]any{"limit": float64(5)})
	if result.IsError {
		t.Fatalf("unexpected error result: %v", result)
	}

	text := result.Content[0].(mcpgo.TextContent).Text
	var payload struct {
		Count int `json:"count"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, text)
	}
	if payload.Total < payload.Count {
		t.Errorf("total (%d) is less than count (%d)", payload.Total, payload.Count)
	}
}

// --- Session lifecycle metrics ---

// fakeSession is a minimal mcpserver.ClientSession implementation, just
// enough to drive RegisterSession/UnregisterSession in a test without
// standing up a real stdio or HTTP transport.
type fakeSession struct {
	id string
}

func (f *fakeSession) SessionID() string { return f.id }
func (f *fakeSession) NotificationChannel() chan<- mcpgo.JSONRPCNotification {
	return make(chan mcpgo.JSONRPCNotification, 1)
}
func (f *fakeSession) Initialize()       {}
func (f *fakeSession) Initialized() bool { return true }

// sumMetric returns the summed int64 data-point values for the named Sum
// metric across a collected snapshot, or 0 if the metric wasn't recorded.
func sumMetric(rm metricdata.ResourceMetrics, name string) int64 {
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, met := range sm.Metrics {
			if met.Name != name {
				continue
			}
			sum, ok := met.Data.(metricdata.Sum[int64])
			if !ok {
				continue
			}
			for _, dp := range sum.DataPoints {
				total += dp.Value
			}
		}
	}
	return total
}

// TestNewServer_RecordsSessionLifecycle verifies the mcp-go OnRegisterSession
// / OnUnregisterSession hooks wired in NewServer actually drive
// mcp.sessions.total and mcp.sessions.active, so those instruments stop
// being permanently empty in Prometheus.
func TestNewServer_RecordsSessionLifecycle(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	defer otel.SetMeterProvider(prev)

	metrics := observability.NewMetrics("test-mcp-sessions")

	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	cap := &capturingHandler{}
	s := NewServer(store, slog.New(cap), metrics)

	session := &fakeSession{id: "sess-1"}
	ctx := context.Background()

	if err := s.MCPServer().RegisterSession(ctx, session); err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := sumMetric(rm, "mcp.sessions.total"); got != 1 {
		t.Errorf("mcp.sessions.total after register = %d, want 1", got)
	}
	if got := sumMetric(rm, "mcp.sessions.active"); got != 1 {
		t.Errorf("mcp.sessions.active after register = %d, want 1", got)
	}

	s.MCPServer().UnregisterSession(ctx, session.SessionID())

	rm = metricdata.ResourceMetrics{}
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := sumMetric(rm, "mcp.sessions.total"); got != 1 {
		t.Errorf("mcp.sessions.total after unregister = %d, want 1 (unchanged)", got)
	}
	if got := sumMetric(rm, "mcp.sessions.active"); got != 0 {
		t.Errorf("mcp.sessions.active after unregister = %d, want 0", got)
	}
}

// TestNewServer_NilMetricsSkipsHooks verifies NewServer doesn't panic or
// register hooks when metrics is nil (the stdio-mode / metrics-disabled
// path), mirroring the nil-metrics guard used everywhere else in this
// package.
func TestNewServer_NilMetricsSkipsHooks(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	cap := &capturingHandler{}
	s := NewServer(store, slog.New(cap), nil)

	session := &fakeSession{id: "sess-nil"}
	ctx := context.Background()

	if err := s.MCPServer().RegisterSession(ctx, session); err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}
	s.MCPServer().UnregisterSession(ctx, session.SessionID())
	// No metrics wired: nothing to assert beyond "did not panic".
}

var _ mcpserver.ClientSession = (*fakeSession)(nil)

// TestSearchTools_NonPositiveLimitIsBounded guards against limit 0 or -1
// reaching the store, which treats them as "no limit" and returned the whole
// card pool in one response.
func TestSearchTools_NonPositiveLimitIsBounded(t *testing.T) {
	s := newRulesTestServer(t)

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"search_cards", map[string]any{"limit": float64(0)}},
		{"search_cards", map[string]any{"limit": float64(-1)}},
		{"search_card_text", map[string]any{"query": "a", "limit": float64(-1)}},
	} {
		result := callTool(t, s, tc.tool, tc.args)
		if result.IsError {
			t.Fatalf("%s %v: unexpected error result", tc.tool, tc.args)
		}
		var payload struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal([]byte(result.Content[0].(mcpgo.TextContent).Text), &payload); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if payload.Count != 20 {
			t.Errorf("%s %v returned %d results, want the default 20", tc.tool, tc.args, payload.Count)
		}
	}
}

func TestGetCard_ListsOtherVersionsOfTheSameName(t *testing.T) {
	s := newRulesTestServer(t)

	var shared, unique string
	for _, cards := range s.store.CardsByName {
		switch {
		case len(cards) == 3 && shared == "":
			shared = cards[0].Name
		case len(cards) == 1 && unique == "":
			unique = cards[0].Name
		}
	}
	if shared == "" || unique == "" {
		t.Fatal("expected the data set to hold a three-pitch name and a unique name")
	}

	decode := func(name string) (id string, others []string) {
		result := callTool(t, s, "get_card", map[string]any{"id": name})
		if result.IsError {
			t.Fatalf("get_card %q: unexpected error result", name)
		}
		var payload struct {
			UniqueID      string `json:"unique_id"`
			OtherVersions []struct {
				UniqueID string `json:"unique_id"`
			} `json:"other_versions"`
		}
		if err := json.Unmarshal([]byte(result.Content[0].(mcpgo.TextContent).Text), &payload); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		for _, o := range payload.OtherVersions {
			others = append(others, o.UniqueID)
		}
		return payload.UniqueID, others
	}

	id, others := decode(shared)
	if len(others) != 2 {
		t.Errorf("get_card %q listed %d other versions, want 2", shared, len(others))
	}
	for _, o := range others {
		if o == id {
			t.Errorf("get_card %q listed the returned card %s as another version", shared, id)
		}
	}

	if _, others := decode(unique); others != nil {
		t.Errorf("get_card %q listed other versions %v for a unique name", unique, others)
	}
}

func TestNewServer_EveryToolIsReadOnly(t *testing.T) {
	s := newRulesTestServer(t)

	tools := s.MCPServer().ListTools()
	if len(tools) == 0 {
		t.Fatal("no tools registered")
	}
	for name, tool := range tools {
		a := tool.Tool.Annotations
		if a.ReadOnlyHint == nil || !*a.ReadOnlyHint {
			t.Errorf("%s: readOnlyHint is not true", name)
		}
		if a.DestructiveHint == nil || *a.DestructiveHint {
			t.Errorf("%s: destructiveHint is not false", name)
		}
	}
}

func TestSearchCards_TalentFilterReachesTheStore(t *testing.T) {
	s := newRulesTestServer(t)

	result := callTool(t, s, "search_cards", map[string]any{"talent": "Draconic"})
	if result.IsError {
		t.Fatal("unexpected error result")
	}
	var payload struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(mcpgo.TextContent).Text), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	_, want := s.store.SearchCards(data.CardFilter{Talent: "Draconic"})
	if want == 0 || payload.Total != want {
		t.Errorf("search_cards talent=Draconic total = %d, want %d", payload.Total, want)
	}
}

type getSetPayload struct {
	CardCount int `json:"card_count"`
	Offset    int `json:"offset"`
	Cards     []struct {
		UniqueID string `json:"unique_id"`
	} `json:"cards"`
}

func decodeGetSet(t *testing.T, s *Server, args map[string]any) (getSetPayload, string) {
	t.Helper()
	result := callTool(t, s, "get_set", args)
	if result.IsError {
		t.Fatalf("get_set %v returned an error: %v", args, result.Content)
	}
	text := result.Content[0].(mcpgo.TextContent).Text
	var payload getSetPayload
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, text)
	}
	return payload, text
}

func TestGetSet_PagesThroughEveryCardOnce(t *testing.T) {
	s := newRulesTestServer(t)
	want := len(s.store.GetCardsInSet("LGS"))
	if want <= getSetMaxLimit {
		t.Fatalf("expected LGS to need more than one page, it has %d cards", want)
	}

	seen := make(map[string]bool)
	for offset := 0; offset < want; offset += getSetMaxLimit {
		page, _ := decodeGetSet(t, s, map[string]any{
			"id": "LGS", "include_cards": true, "limit": float64(getSetMaxLimit), "offset": float64(offset),
		})
		if page.CardCount != want || page.Offset != offset {
			t.Errorf("page at %d: card_count=%d offset=%d, want %d and %d", offset, page.CardCount, page.Offset, want, offset)
		}
		for _, c := range page.Cards {
			if seen[c.UniqueID] {
				t.Errorf("card %s returned on two pages", c.UniqueID)
			}
			seen[c.UniqueID] = true
		}
	}
	if len(seen) != want {
		t.Errorf("paging returned %d distinct cards, want %d", len(seen), want)
	}
}

func TestGetSet_DefaultPageAndPastTheEnd(t *testing.T) {
	s := newRulesTestServer(t)

	first, _ := decodeGetSet(t, s, map[string]any{"id": "WTR", "include_cards": true})
	if len(first.Cards) != getSetDefaultLimit || first.Offset != 0 {
		t.Errorf("default page: got %d cards at offset %d, want %d at 0", len(first.Cards), first.Offset, getSetDefaultLimit)
	}

	_, text := decodeGetSet(t, s, map[string]any{"id": "WTR", "include_cards": true, "offset": float64(100_000)})
	if !strings.Contains(text, `"cards": []`) {
		t.Errorf("an offset past the end should return an empty cards array, got:\n%s", text)
	}
}

func TestGetSet_EveryPageFitsTheBudget(t *testing.T) {
	// The same 25,000 character budget get_rule keeps to.
	const budget = 25_000
	s := newRulesTestServer(t)
	for _, set := range s.store.Sets {
		_, text := decodeGetSet(t, s, map[string]any{"id": set.ID, "include_cards": true, "limit": float64(getSetMaxLimit)})
		if len(text) > budget {
			t.Errorf("get_set %s returned %d characters at the max page size, over %d", set.ID, len(text), budget)
		}
	}
}
