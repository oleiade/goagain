package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oleiade/goagain/internal/api"
	"github.com/oleiade/goagain/internal/data"
)

func newTestHandler(t *testing.T) *api.Handler {
	t.Helper()
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatalf("data.NewStore: %v", err)
	}
	return api.NewHandler(store, "http://api.test", "http://mcp.test")
}

// TestListCards_LegalInValidation covers the Low #17 fix. Unknown formats used to
// silently return an empty result set because GetLegality treats them as illegal;
// they now produce 400 with a hint listing the valid values.
func TestListCards_LegalInValidation(t *testing.T) {
	h := newTestHandler(t)

	cases := []struct {
		name       string
		legal      string
		wantStatus int
	}{
		{"valid blitz", "blitz", http.StatusOK},
		{"valid cc", "cc", http.StatusOK},
		{"empty omits filter", "", http.StatusOK},
		{"unknown rejected", "bogus", http.StatusBadRequest},
		{"case-sensitive: BLITZ rejected", "BLITZ", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := "/v1/cards?limit=1"
			if tc.legal != "" {
				url += "&legal_in=" + tc.legal
			}
			r := httptest.NewRequest(http.MethodGet, url, nil)
			w := httptest.NewRecorder()
			h.ListCards(w, r)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantStatus == http.StatusBadRequest {
				var resp map[string]string
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("unparseable error body: %v (%s)", err, w.Body.String())
				}
				if !strings.Contains(resp["error"], "legal_in") {
					t.Errorf("error body should mention legal_in; got %q", resp["error"])
				}
			}
		})
	}
}

// TestRobotsTxt_AIRules guards the shape scanners and RFC 9309 parsers rely on:
// every AI crawler needs its own group, and the file must contain real newlines.
// Production once served the whole file as a single line with a literal "\n",
// which silently voids every directive in it.
func TestRobotsTxt_AIRules(t *testing.T) {
	h := newTestHandler(t)

	w := httptest.NewRecorder()
	h.RobotsTxt(w, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()

	if strings.Contains(body, `\n`) {
		t.Errorf("body contains a literal backslash-n, directives will not parse:\n%s", body)
	}
	if !strings.Contains(body, "User-agent: *\nAllow: /\n") {
		t.Error("missing wildcard group")
	}
	for _, ua := range api.AICrawlers {
		if !strings.Contains(body, "User-agent: "+ua+"\nAllow: /\n") {
			t.Errorf("missing group for %q", ua)
		}
	}
	if !strings.Contains(body, "Sitemap: http://api.test/sitemap.xml\n") {
		t.Error("sitemap missing or not using the configured base URL")
	}
	if !strings.Contains(body, "Content-Signal: ai-train=yes, search=yes, ai-input=yes\n") {
		t.Error("Content-Signal does not match the allow-everything policy")
	}
}

// TestAuthMd covers the two things that make /auth.md useful: the H1 the
// agent-readiness scanners key on, and base-URL substitution so a non-production
// deployment does not document goagain.dev's endpoints as its own.
func TestAuthMd(t *testing.T) {
	h := newTestHandler(t)

	w := httptest.NewRecorder()
	h.AuthMd(w, httptest.NewRequest(http.MethodGet, "/auth.md", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Errorf("Content-Type = %q, want text/markdown", ct)
	}

	body := w.Body.String()
	if !strings.HasPrefix(body, "# auth.md\n") {
		t.Errorf("must open with an H1 containing \"auth.md\"; got %.40q", body)
	}
	if strings.Contains(body, "https://api.goagain.dev") || strings.Contains(body, "https://mcp.goagain.dev") {
		t.Error("hardcoded production URLs survived substitution")
	}
	for _, want := range []string{"http://api.test", "http://mcp.test"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing substituted base URL %q", want)
		}
	}
}

// TestCardLookupConsistency covers the split where /v1/cards/{id} accepted a card
// name but /v1/cards/{id}/legality accepted only a unique_id, so an agent that
// resolved a card by name got a 404 asking for that same card's legality.
func TestCardLookupConsistency(t *testing.T) {
	h := newTestHandler(t)

	// Resolve a real card by name first, so the test does not hardcode an id.
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/v1/cards?limit=1", nil)
	h.ListCards(w, r)
	var list struct {
		Data []struct {
			UniqueID string `json:"unique_id"`
			Name     string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Data) == 0 {
		t.Fatalf("could not seed a card: %v (%s)", err, w.Body.String())
	}
	card := list.Data[0]

	for _, ref := range []struct{ kind, value string }{
		{"unique_id", card.UniqueID},
		{"name", card.Name},
	} {
		t.Run(ref.kind, func(t *testing.T) {
			for _, ep := range []struct {
				name    string
				path    string
				handler func(http.ResponseWriter, *http.Request)
			}{
				{"card", "/v1/cards/{id}", h.GetCard},
				{"legality", "/v1/cards/{id}/legality", h.GetCardLegality},
			} {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.SetPathValue("id", ref.value)
				ep.handler(w, r)
				if w.Code != http.StatusOK {
					t.Errorf("%s by %s: status = %d, want 200 (ref %q)", ep.name, ref.kind, w.Code, ref.value)
				}
			}
		})
	}
}

// TestLandingPage_WebMCP guards the browser tool registration. Agents and the
// readiness scanners only see tools registered during page load, so the script
// has to be inline in the landing page rather than lazily attached.
func TestLandingPage_WebMCP(t *testing.T) {
	h := newTestHandler(t)

	w := httptest.NewRecorder()
	h.Index(w, httptest.NewRequest(http.MethodGet, "/", nil))
	body := w.Body.String()

	// Both surfaces: the W3C draft uses document.modelContext.registerTool, while
	// Chrome's preview shipped navigator.modelContext.provideContext.
	for _, want := range []string{
		"document.modelContext",
		"navigator.modelContext",
		"registerTool",
		"provideContext",
		"search_cards",
		"get_card",
		"get_card_legality",
		"get_keyword",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("landing page missing WebMCP token %q", want)
		}
	}
	if strings.Contains(body, "https://api.goagain.dev") {
		t.Error("tool fetches should target the configured base URL, not the hardcoded production host")
	}
}

// TestListCards_ClassAndTalentFilters checks the class and talent query
// parameters reach the store: a talent filter narrows the results, and a class
// that the old hard-coded class list lacked (Pirate) matches cards.
func TestListCards_ClassAndTalentFilters(t *testing.T) {
	h := newTestHandler(t)

	total := func(query string) int {
		t.Helper()
		w := httptest.NewRecorder()
		h.ListCards(w, httptest.NewRequest(http.MethodGet, "/v1/cards?limit=1"+query, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", query, w.Code, w.Body.String())
		}
		var resp struct {
			Total int `json:"total"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: unparseable body: %v", query, err)
		}
		return resp.Total
	}

	all := total("")
	if n := total("&talent=draconic"); n == 0 || n >= all {
		t.Errorf("talent=draconic matched %d of %d cards, want some but not all", n, all)
	}
	if n := total("&class=Pirate"); n == 0 {
		t.Error("class=Pirate matched no cards")
	}
}
