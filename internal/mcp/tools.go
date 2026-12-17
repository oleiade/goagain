// Package mcp provides MCP server tools for Flesh and Blood card data.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/oleiade/goagain/internal/data"
	"github.com/oleiade/goagain/internal/domain"
	"github.com/oleiade/goagain/internal/observability"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Server wraps the MCP server with card data access.
type Server struct {
	mcpServer *server.MCPServer
	store     *data.Store
	logger    *slog.Logger
	metrics   *observability.Metrics
}

// instructions tells clients what the server is for and which tool answers
// which question. Clients show it to the model alongside the tool list.
const instructions = `Flesh and Blood TCG card data and the official Comprehensive Rules. Use these tools instead of memory for card stats, card text, legality and rules.
- Cards: search_cards, search_card_text and get_card. A card name is often shared by red, yellow and blue pitch versions; get_card lists them under other_versions.
- Formats: get_format_legality for one card, get_banned_list for a whole format.
- Rules: search_rules, then get_rule for a rule number. get_keyword explains a keyword.
- Sets: list_sets, search_sets and get_set.
- Odds: draw_probability computes exact draw probabilities.`

// cacheTTL is how long clients may reuse tools/list and server/discover
// results before asking again.
const cacheTTL = time.Hour

// NewServer creates a new MCP server with all tools registered.
func NewServer(store *data.Store, logger *slog.Logger, metrics *observability.Metrics) *Server {
	s := &Server{
		store:   store,
		logger:  logger,
		metrics: metrics,
	}

	opts := []server.ServerOption{
		// The tool list is fixed at build time and never changes at runtime.
		server.WithToolCapabilities(false),
		server.WithInstructions(instructions),
		// Card and rules data are embedded and change only with a release, and
		// no result depends on who asks, so shared caches may hold them.
		server.WithCacheHints(cacheTTL.Milliseconds(), mcp.CacheScopePublic),
	}
	if metrics != nil {
		hooks := &server.Hooks{}
		hooks.AddOnRegisterSession(func(_ context.Context, _ server.ClientSession) {
			metrics.RecordSessionStart()
		})
		hooks.AddOnUnregisterSession(func(_ context.Context, _ server.ClientSession) {
			metrics.RecordSessionEnd()
		})
		opts = append(opts, server.WithHooks(hooks))
	}

	mcpServer := server.NewMCPServer(
		"fab-cards",
		observability.Version,
		opts...,
	)

	// Register tools
	s.registerSearchCards(mcpServer)
	s.registerGetCard(mcpServer)
	s.registerListSets(mcpServer)
	s.registerSearchSets(mcpServer)
	s.registerGetSet(mcpServer)
	s.registerSearchCardText(mcpServer)
	s.registerGetFormatLegality(mcpServer)
	s.registerGetBannedList(mcpServer)
	s.registerDrawProbability(mcpServer)
	s.registerListKeywords(mcpServer)
	s.registerGetKeyword(mcpServer)
	s.registerSearchRules(mcpServer)
	s.registerGetRule(mcpServer)

	s.mcpServer = mcpServer
	return s
}

// MCPServer returns the underlying MCP server for running.
func (s *Server) MCPServer() *server.MCPServer {
	return s.mcpServer
}

// readOnly annotates a tool that only reads embedded data. Without
// annotations, clients must assume a tool may write or destroy something.
var readOnly = []mcp.ToolOption{
	mcp.WithReadOnlyHintAnnotation(true),
	mcp.WithDestructiveHintAnnotation(false),
	mcp.WithIdempotentHintAnnotation(true),
	mcp.WithOpenWorldHintAnnotation(false),
}

// addReadOnlyTool registers an instrumented tool. Every tool of this server
// reads the embedded card and rules data and changes nothing, so every tool
// is annotated read-only.
func (s *Server) addReadOnlyTool(mcpServer *server.MCPServer, tool mcp.Tool, handler server.ToolHandlerFunc) {
	for _, opt := range readOnly {
		opt(&tool)
	}
	mcpServer.AddTool(tool, s.instrumentTool(tool.Name, handler))
}

// tracer is the OTel tracer for MCP tool invocations.
var tracer = otel.Tracer("github.com/oleiade/goagain/mcp")

// resultCountCtxKey is the context key for the per-invocation result-count recorder.
type resultCountCtxKey struct{}

// resultRecorder lets a handler publish the number of results it returned so
// instrumentTool can record it on metrics, traces, and logs.
type resultRecorder struct{ count int }

// recordResultCount records n as the result count for the current tool invocation.
// No-op if called outside an instrumented context.
func recordResultCount(ctx context.Context, n int) {
	if rec, ok := ctx.Value(resultCountCtxKey{}).(*resultRecorder); ok && rec != nil {
		rec.count = n
	}
}

// instrumentTool wraps a tool handler with tracing, metrics, and logging.
func (s *Server) instrumentTool(toolName string, handler func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error)) func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// Start a span for this tool invocation
		ctx, span := tracer.Start(ctx, "mcp.tool."+toolName,
			trace.WithSpanKind(trace.SpanKindInternal),
			trace.WithAttributes(
				attribute.String("mcp.tool.name", toolName),
			),
		)
		defer span.End()

		// Attach a recorder so handlers can report their real result count.
		recorder := &resultRecorder{}
		ctx = context.WithValue(ctx, resultCountCtxKey{}, recorder)

		start := time.Now()

		if s.metrics != nil {
			s.metrics.ToolInFlightInc(toolName)
			defer s.metrics.ToolInFlightDec(toolName)
		}

		result, err := handler(ctx, request)

		duration := time.Since(start)

		// Prefer the handler-recorded count; fall back to 1 for any single-item success
		// (e.g. get_card, get_keyword) that didn't bother calling recordResultCount.
		resultCount := recorder.count
		if resultCount == 0 && err == nil && result != nil && !result.IsError {
			resultCount = 1
		}

		span.SetAttributes(
			attribute.Int("mcp.tool.result_count", resultCount),
			attribute.Float64("mcp.tool.duration_ms", float64(duration.Microseconds())/1000.0),
		)

		// Handle errors in span
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		} else if result != nil && result.IsError {
			span.SetStatus(codes.Error, "tool returned error")
		} else {
			span.SetStatus(codes.Ok, "")
		}

		// Record metrics
		if s.metrics != nil {
			s.metrics.RecordToolInvocation(toolName, duration, resultCount, err)
		}

		// Log the invocation
		if s.logger != nil {
			observability.LogToolInvocation(ctx, s.logger, toolName, duration, resultCount, err)
		}

		return result, err
	}
}

func (s *Server) registerSearchCards(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("search_cards",
		mcp.WithDescription("Search for Flesh and Blood cards by name, type, class, keywords, or other attributes"),
		mcp.WithString("name", mcp.Description("Filter by card name (partial match)")),
		mcp.WithString("type", mcp.Description("Filter by card type (e.g., 'Action', 'Attack', 'Equipment')")),
		mcp.WithString("class", mcp.Description("Filter by class (e.g., 'Warrior', 'Ninja', 'Wizard', 'Pirate'). Matches hybrid cards of either class.")),
		mcp.WithString("talent", mcp.Description("Filter by talent (e.g., 'Draconic', 'Ice', 'Light', 'Shadow', 'Royal')")),
		mcp.WithString("set", mcp.Description("Filter by set code (e.g., 'WTR', 'ARC', 'MON')")),
		mcp.WithString("pitch", mcp.Description("Filter by pitch value ('1', '2', or '3')")),
		mcp.WithString("cost", mcp.Description("Filter by exact cost value")),
		mcp.WithString("power", mcp.Description("Filter by exact power value")),
		mcp.WithString("defense", mcp.Description("Filter by exact defense value")),
		mcp.WithString("rarity", mcp.Description("Filter by rarity code: C (Common), R (Rare), S (Super Rare), M (Majestic), L (Legendary), F (Fabled), T (Token), B (Basic), V (Marvel), P (Promo)")),
		mcp.WithString("keyword", mcp.Description("Filter by keyword (e.g., 'Go again', 'Dominate')")),
		mcp.WithString("legal_in", mcp.Description("Only return cards legal in this format (blitz, cc, commoner, ll, silver_age, upf)")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of results (default 20, max 50)")),
		mcp.WithNumber("offset", mcp.Description("Number of results to skip, for pagination")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := request.Params.Arguments

		legalIn := strings.ToLower(getStringArg(args, "legal_in"))
		if legalIn != "" && !domain.IsKnownFormat(domain.Format(legalIn)) {
			return mcp.NewToolResultError(fmt.Sprintf("unknown format %q, must be one of: blitz, cc, commoner, ll, silver_age, upf", legalIn)), nil
		}

		filter := data.CardFilter{
			Name:    getStringArg(args, "name"),
			Type:    getStringArg(args, "type"),
			Class:   getStringArg(args, "class"),
			Talent:  getStringArg(args, "talent"),
			SetID:   getStringArg(args, "set"),
			Pitch:   getStringArg(args, "pitch"),
			Cost:    getStringArg(args, "cost"),
			Power:   getStringArg(args, "power"),
			Defense: getStringArg(args, "defense"),
			Rarity:  getStringArg(args, "rarity"),
			Keyword: getStringArg(args, "keyword"),
			LegalIn: domain.Format(legalIn),
			Limit:   limitArg(args, 20, 50),
			Offset:  max(getIntArg(args, "offset", 0), 0),
		}

		cards, total := s.store.SearchCards(filter)

		// Format results for display
		var results []map[string]any
		for _, card := range cards {
			results = append(results, formatCardSummary(card))
		}

		recordResultCount(ctx, len(results))
		return mcp.NewToolResultText(formatJSON(map[string]any{
			"count":   len(results),
			"total":   total,
			"offset":  filter.Offset,
			"results": results,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerGetCard(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("get_card",
		mcp.WithDescription("Get full details of a specific Flesh and Blood card by unique ID or name. Cards that share a name, usually the red, yellow and blue pitches, are listed under other_versions; fetch one by its unique_id for its full details."),
		mcp.WithString("id", mcp.Required(), mcp.Description("The unique_id or exact name of the card")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := getStringArg(request.Params.Arguments, "id")
		if id == "" {
			return mcp.NewToolResultError("id is required"), nil
		}

		card := s.store.ResolveCard(id)
		if card == nil {
			return mcp.NewToolResultError(fmt.Sprintf("card not found: %s", id)), nil
		}

		result := formatCardFull(card)
		if sameName := s.store.GetCardsByName(card.Name); len(sameName) > 1 {
			others := make([]map[string]any, 0, len(sameName)-1)
			for _, other := range sameName {
				if other != card {
					others = append(others, formatCardSummary(other))
				}
			}
			result["other_versions"] = others
		}

		return mcp.NewToolResultText(formatJSON(result)), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerListSets(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("list_sets",
		mcp.WithDescription("List all Flesh and Blood card sets"),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var results []map[string]any
		for _, set := range s.store.Sets {
			results = append(results, map[string]any{
				"id":   set.ID,
				"name": set.Name,
			})
		}

		recordResultCount(ctx, len(results))
		return mcp.NewToolResultText(formatJSON(map[string]any{
			"count": len(results),
			"sets":  results,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerSearchSets(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("search_sets",
		mcp.WithDescription("Search for Flesh and Blood card sets by name or code"),
		mcp.WithString("name", mcp.Description("Filter by set name (partial match, case-insensitive)")),
		mcp.WithString("id", mcp.Description("Filter by set code (partial match, case-insensitive)")),
		mcp.WithString("q", mcp.Description("Search both name and code")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := request.Params.Arguments

		filter := data.SetFilter{
			Name:  getStringArg(args, "name"),
			ID:    getStringArg(args, "id"),
			Query: getStringArg(args, "q"),
		}

		sets := s.store.SearchSets(filter)

		var results []map[string]any
		for _, set := range sets {
			results = append(results, map[string]any{
				"id":   set.ID,
				"name": set.Name,
			})
		}

		recordResultCount(ctx, len(results))
		return mcp.NewToolResultText(formatJSON(map[string]any{
			"count": len(results),
			"sets":  results,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

// A card summary is about 200 characters, and the largest sets hold over 400
// cards, so get_set returns a set's cards a page at a time.
const (
	getSetDefaultLimit = 50
	getSetMaxLimit     = 100
)

func (s *Server) registerGetSet(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("get_set",
		mcp.WithDescription("Get details of a specific set. With include_cards, also lists its cards a page at a time: card_count is the number of cards in the set, and offset pages through them."),
		mcp.WithString("id", mcp.Required(), mcp.Description("The set code (e.g., 'WTR', 'ARC')")),
		mcp.WithBoolean("include_cards", mcp.Description("Whether to include the list of cards in this set (default false)")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of cards to include (default 50, max 100)")),
		mcp.WithNumber("offset", mcp.Description("Number of cards to skip, for paging through a set")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := getStringArg(request.Params.Arguments, "id")
		if id == "" {
			return mcp.NewToolResultError("id is required"), nil
		}

		set := s.store.GetSetByID(id)
		if set == nil {
			return mcp.NewToolResultError(fmt.Sprintf("set not found: %s", id)), nil
		}

		result := map[string]any{
			"id":        set.ID,
			"name":      set.Name,
			"printings": set.Printings,
		}

		if args := request.Params.Arguments; getBoolArg(args, "include_cards") {
			cards := s.store.GetCardsInSet(id)
			offset := min(max(getIntArg(args, "offset", 0), 0), len(cards))
			page := cards[offset:min(offset+limitArg(args, getSetDefaultLimit, getSetMaxLimit), len(cards))]

			cardSummaries := make([]map[string]any, 0, len(page))
			for _, card := range page {
				cardSummaries = append(cardSummaries, formatCardSummary(card))
			}
			result["cards"] = cardSummaries
			result["card_count"] = len(cards)
			result["offset"] = offset
			recordResultCount(ctx, len(cardSummaries))
		}

		return mcp.NewToolResultText(formatJSON(result)), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerSearchCardText(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("search_card_text",
		mcp.WithDescription("Search for cards by text in their abilities or effects"),
		mcp.WithString("query", mcp.Required(), mcp.Description("Text to search for in card abilities/effects")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of results (default 20, max 50)")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		query := getStringArg(request.Params.Arguments, "query")
		if query == "" {
			return mcp.NewToolResultError("query is required"), nil
		}

		filter := data.CardFilter{
			TextQuery: query,
			Limit:     limitArg(request.Params.Arguments, 20, 50),
		}

		cards, _ := s.store.SearchCards(filter)

		var results []map[string]any
		for _, card := range cards {
			results = append(results, formatCardSummary(card))
		}

		recordResultCount(ctx, len(results))
		return mcp.NewToolResultText(formatJSON(map[string]any{
			"query":   query,
			"count":   len(results),
			"results": results,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerGetFormatLegality(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("get_format_legality",
		mcp.WithDescription("Check a card's legality status across all formats"),
		mcp.WithString("id", mcp.Required(), mcp.Description("The unique_id or name of the card")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := getStringArg(request.Params.Arguments, "id")
		if id == "" {
			return mcp.NewToolResultError("id is required"), nil
		}

		card := s.store.ResolveCard(id)
		if card == nil {
			return mcp.NewToolResultError(fmt.Sprintf("card not found: %s", id)), nil
		}

		formats := []domain.Format{
			domain.FormatBlitz,
			domain.FormatCC,
			domain.FormatCommoner,
			domain.FormatLL,
			domain.FormatSilverAge,
			domain.FormatUPF,
		}

		legalities := make(map[string]any)
		for _, format := range formats {
			leg := card.GetLegality(format)
			legalities[string(format)] = map[string]any{
				"legal":         leg.Legal,
				"living_legend": leg.LivingLegend,
				"banned":        leg.Banned,
				"suspended":     leg.Suspended,
				"restricted":    leg.Restricted,
			}
		}

		return mcp.NewToolResultText(formatJSON(map[string]any{
			"card_id":    card.UniqueID,
			"card_name":  card.Name,
			"legalities": legalities,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerListKeywords(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("list_keywords",
		mcp.WithDescription("List all game keywords with their explanations"),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var results []map[string]any
		for _, kw := range s.store.Keywords {
			results = append(results, map[string]any{
				"name":        kw.Name,
				"description": kw.DescriptionPlain,
			})
		}

		recordResultCount(ctx, len(results))
		return mcp.NewToolResultText(formatJSON(map[string]any{
			"count":    len(results),
			"keywords": results,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerGetKeyword(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("get_keyword",
		mcp.WithDescription("Get the description of a specific keyword"),
		mcp.WithString("name", mcp.Required(), mcp.Description("The keyword name (e.g., 'Go again', 'Dominate')")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		name := getStringArg(request.Params.Arguments, "name")
		if name == "" {
			return mcp.NewToolResultError("name is required"), nil
		}

		kw := s.store.GetKeywordByName(name)
		if kw == nil {
			return mcp.NewToolResultError(fmt.Sprintf("keyword not found: %s", name)), nil
		}

		return mcp.NewToolResultText(formatJSON(map[string]any{
			"name":        kw.Name,
			"description": kw.DescriptionPlain,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

// Helper functions

func getStringArg(args any, key string) string {
	m, ok := args.(map[string]any)
	if !ok {
		return ""
	}
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func getIntArg(args any, key string, defaultVal int) int {
	m, ok := args.(map[string]any)
	if !ok {
		return defaultVal
	}
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return defaultVal
}

// limitArg reads the "limit" argument. A missing, zero or negative limit means
// defaultVal, since the store treats a limit of 0 as "no limit", and the
// result is capped at maxVal.
func limitArg(args any, defaultVal, maxVal int) int {
	n := getIntArg(args, "limit", defaultVal)
	if n <= 0 {
		return defaultVal
	}
	return min(n, maxVal)
}

func getBoolArg(args any, key string) bool {
	m, ok := args.(map[string]any)
	if !ok {
		return false
	}
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

func formatJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func formatCardSummary(card *domain.Card) map[string]any {
	result := map[string]any{
		"unique_id": card.UniqueID,
		"name":      card.Name,
		"type_text": card.TypeText,
	}

	if card.Pitch != "" {
		result["pitch"] = card.Pitch
	}
	if card.Cost != "" {
		result["cost"] = card.Cost
	}
	if card.Power != "" {
		result["power"] = card.Power
	}
	if card.Defense != "" {
		result["defense"] = card.Defense
	}

	return result
}

func formatCardFull(card *domain.Card) map[string]any {
	result := map[string]any{
		"unique_id":       card.UniqueID,
		"name":            card.Name,
		"type_text":       card.TypeText,
		"types":           card.Types,
		"functional_text": card.FunctionalTextPlain,
	}

	if card.Color != "" {
		result["color"] = card.Color
	}
	if card.Pitch != "" {
		result["pitch"] = card.Pitch
	}
	if card.Cost != "" {
		result["cost"] = card.Cost
	}
	if card.Power != "" {
		result["power"] = card.Power
	}
	if card.Defense != "" {
		result["defense"] = card.Defense
	}
	if card.Health != "" {
		result["health"] = card.Health
	}
	if card.Intelligence != "" {
		result["intelligence"] = card.Intelligence
	}
	if len(card.CardKeywords) > 0 {
		result["keywords"] = card.CardKeywords
	}
	if len(card.Traits) > 0 {
		result["traits"] = card.Traits
	}

	// Include first printing's image URL if available
	if len(card.Printings) > 0 && card.Printings[0].ImageURL != nil {
		result["image_url"] = *card.Printings[0].ImageURL
	}

	// Include set info
	var sets []string
	seen := make(map[string]bool)
	for _, p := range card.Printings {
		if !seen[p.SetID] {
			sets = append(sets, p.SetID)
			seen[p.SetID] = true
		}
	}
	if len(sets) > 0 {
		result["sets"] = strings.Join(sets, ", ")
	}

	return result
}
