package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/oleiade/goagain/internal/data"
	fabmcp "github.com/oleiade/goagain/internal/mcp"
)

// TestMcpPathNormalizer covers the allowlist behavior: the two paths actually
// registered on the mux in runHTTP (/health and the streamable-http endpoint
// at /mcp) pass through unchanged; everything else -- unknown paths and
// invalid UTF-8 alike -- collapses to "/other". Before the fix both branches
// of mcpPathNormalizer returned the path unchanged, a no-op that let arbitrary
// path values reach the shared metrics middleware.
func TestMcpPathNormalizer(t *testing.T) {
	normalize := mcpPathNormalizer()

	cases := []struct {
		name string
		path string
		want string
	}{
		{"mcp endpoint", "/mcp", "/mcp"},
		{"health", "/health", "/health"},
		{"unknown mcp submessage", "/mcp/message", "/other"},
		{"unknown scanner path", "/wp-admin/setup.php", "/other"},
		{"root", "/", "/other"},
		{"invalid utf8", "/mcp/\xff\xfe", "/other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalize(tc.path); got != tc.want {
				t.Errorf("mcpPathNormalizer()(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

// TestMcpPathNormalizer_AlwaysBounded is the same property check as the API
// normalizer's: for hostile input, the output must always be valid UTF-8 and
// always a member of the finite expected set.
func TestMcpPathNormalizer_AlwaysBounded(t *testing.T) {
	normalize := mcpPathNormalizer()

	expected := map[string]bool{"/other": true}
	for route := range mcpRoutes {
		expected[route] = true
	}

	hostile := []string{
		"",
		"/",
		"/mcp/\xff\xfe",
		string([]byte{0x00, 0x01, 0xff, 0xfe, 0xfd}),
		"/" + strings.Repeat("a", 100_000),
		"/mcp/" + strings.Repeat("\U0001F4A5", 1000),
		"/../../etc/passwd",
		"/mcp/\xed\xa0\x80", // CESU-8 encoded surrogate half, invalid UTF-8
	}

	for _, in := range hostile {
		got := normalize(in)
		if !utf8.ValidString(got) {
			t.Errorf("mcpPathNormalizer()(%q) = %q, not valid UTF-8", in, got)
		}
		if !expected[got] {
			t.Errorf("mcpPathNormalizer()(%q) = %q, not a member of the finite expected set", in, got)
		}
	}
}

// rpc posts one JSON-RPC request to the MCP endpoint and decodes the reply.
func rpc(t *testing.T, url string, headers map[string]string, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("status %d, invalid JSON-RPC reply: %v\n%s", resp.StatusCode, err, raw)
	}
	if reply["error"] != nil {
		t.Fatalf("JSON-RPC error: %v", reply["error"])
	}
	return resp, reply["result"].(map[string]any)
}

// TestMCPHandler_ServesBothProtocolEras drives the HTTP handler the way real
// clients do: a legacy client gets no session to hold, and a 2026-07-28 client
// discovers the server with no handshake and gets cache hints and instructions.
func TestMCPHandler_ServesBothProtocolEras(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	srv := httptest.NewServer(newMCPHandler(fabmcp.NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)))
	defer srv.Close()
	url := srv.URL + "/mcp"

	t.Run("legacy client holds no session", func(t *testing.T) {
		resp, result := rpc(t, url, nil, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
		if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
			t.Errorf("initialize returned session %q, want none", id)
		}
		if result["instructions"] == "" || result["instructions"] == nil {
			t.Error("initialize result has no instructions")
		}

		_, result = rpc(t, url, nil, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
		if tools, _ := result["tools"].([]any); len(tools) == 0 {
			t.Error("tools/list without a session returned no tools")
		}

		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("GET returned %d, want 405 instead of an idle notification stream", resp.StatusCode)
		}
	})

	t.Run("modern client discovers without a handshake", func(t *testing.T) {
		headers := map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "server/discover"}
		_, result := rpc(t, url, headers, `{"jsonrpc":"2.0","id":3,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`)
		if result["cacheScope"] != "public" {
			t.Errorf("cacheScope = %v, want public", result["cacheScope"])
		}
		if ttl, _ := result["ttlMs"].(float64); ttl <= 0 {
			t.Errorf("ttlMs = %v, want a positive freshness hint", result["ttlMs"])
		}
		if result["instructions"] == "" || result["instructions"] == nil {
			t.Error("server/discover result has no instructions")
		}
		caps, _ := result["capabilities"].(map[string]any)
		if tools, _ := caps["tools"].(map[string]any); tools["listChanged"] == true {
			t.Error("tools.listChanged is true for a tool list that never changes")
		}
	})
}
