package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/oleiade/goagain/internal/data"
)

const (
	searchRulesDefaultLimit = 10
	searchRulesMaxLimit     = 25

	// getRuleMaxChars caps a get_rule response. A rule whose full text runs
	// longer, like a whole chapter or the glossary, comes back as an outline
	// of its direct sub-rules instead. Clients cope badly with huge results:
	// Claude Code moves any result over 50,000 characters out of the context.
	getRuleMaxChars = 25_000
)

func (s *Server) registerSearchRules(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("search_rules",
		mcp.WithDescription("Search the official Flesh and Blood Comprehensive Rules. Returns matching numbered rules. Use this to answer any rules question instead of relying on memory."),
		mcp.WithString("query", mcp.Required(), mcp.Description("Search terms to match against rule text and rule numbers")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of results (default 10, max 25)")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		query := strings.TrimSpace(getStringArg(request.Params.Arguments, "query"))
		if query == "" {
			return mcp.NewToolResultError("query is required"), nil
		}
		terms := strings.Fields(strings.ToLower(query))

		limit := limitArg(request.Params.Arguments, searchRulesDefaultLimit, searchRulesMaxLimit)

		type scoredRule struct {
			rule  data.Rule
			score int
		}

		var matches []scoredRule
		for _, rule := range s.store.Rules {
			haystack := strings.ToLower(rule.ID + " " + rule.Text)
			score := 0
			matchedAll := true
			for _, term := range terms {
				count := strings.Count(haystack, term)
				if count == 0 {
					matchedAll = false
					break
				}
				score += count
			}
			if matchedAll {
				matches = append(matches, scoredRule{rule: rule, score: score})
			}
		}

		sort.SliceStable(matches, func(i, j int) bool {
			return matches[i].score > matches[j].score
		})

		if len(matches) > limit {
			matches = matches[:limit]
		}

		recordResultCount(ctx, len(matches))

		if len(matches) == 0 {
			return mcp.NewToolResultText(formatJSON(map[string]any{
				"count":   0,
				"results": []map[string]any{},
				"hint":    "try fewer or different terms; get_rule fetches a rule by number",
			})), nil
		}

		var results []map[string]any
		for _, m := range matches {
			results = append(results, map[string]any{
				"id":   m.rule.ID,
				"text": m.rule.Text,
			})
		}

		return mcp.NewToolResultText(formatJSON(map[string]any{
			"count":   len(results),
			"results": results,
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

func (s *Server) registerGetRule(mcpServer *server.MCPServer) {
	tool := mcp.NewTool("get_rule",
		mcp.WithDescription("Get a specific rule from the Comprehensive Rules by its number, including all of its sub-rules (e.g. 1.2 also returns 1.2.1, 1.2.2, ...). A rule too long to return whole, like a chapter or the glossary, returns an outline of its direct sub-rules by heading instead; call get_rule again on one of them."),
		mcp.WithString("id", mcp.Required(), mcp.Description("The rule number to look up, e.g. \"1.2\" or \"8.3.5\", or a glossary entry like \"Glossary.Go again\". Case-insensitive.")),
	)

	handler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id := strings.TrimSpace(getStringArg(request.Params.Arguments, "id"))
		if id == "" {
			return mcp.NewToolResultError("id is required"), nil
		}
		id = strings.TrimSuffix(id, ".")

		// Match the id case-insensitively, since models often write
		// "glossary" or "Glossary.go again". No two ids differ only in case,
		// which TestGetRule_IDIsCaseInsensitive checks.
		for _, rule := range s.store.Rules {
			if strings.EqualFold(rule.ID, id) {
				id = rule.ID
				break
			}
		}

		// A rule's descendants are ids extended with ".N" segments, plus lettered
		// sub-rules like "1.0.2a" directly under "1.0.2".
		isUnder := func(ruleID string) bool {
			if !strings.HasPrefix(ruleID, id) {
				return false
			}
			rest := ruleID[len(id):]
			return rest == "" || rest[0] == '.' || (len(rest) == 1 && rest[0] >= 'a' && rest[0] <= 'z')
		}

		var results []map[string]any
		for _, rule := range s.store.Rules {
			if isUnder(rule.ID) {
				results = append(results, map[string]any{
					"id":   rule.ID,
					"text": rule.Text,
				})
			}
		}

		if len(results) == 0 {
			return mcp.NewToolResultError(fmt.Sprintf("no rule found with id %q", id)), nil
		}

		full := formatJSON(map[string]any{
			"count":   len(results),
			"results": results,
		})
		if len(full) <= getRuleMaxChars {
			recordResultCount(ctx, len(results))
			return mcp.NewToolResultText(full), nil
		}

		// Too long: return the rule itself and the heading of each direct
		// sub-rule, so the caller can pick the part it needs.
		// ponytail: the outline is not capped itself; the glossary's is about
		// 23,000 characters. TestGetRule_EveryResponseFitsTheBudget fails if a
		// rules sync pushes one over, and paging the outline is the fix then.
		outline := []map[string]any{results[0]}
		for _, r := range results[1:] {
			ruleID := r["id"].(string)
			if parentRuleID(ruleID) == id {
				heading, _, _ := strings.Cut(r["text"].(string), "\n")
				outline = append(outline, map[string]any{"id": ruleID, "text": heading})
			}
		}

		recordResultCount(ctx, len(outline))
		return mcp.NewToolResultText(formatJSON(map[string]any{
			"count":   len(outline),
			"results": outline,
			"hint": fmt.Sprintf("rule %s spans %d entries, too long to return whole; results list its direct sub-rules by heading. Call get_rule with one of their ids for the full text.",
				id, len(results)),
		})), nil
	}

	s.addReadOnlyTool(mcpServer, tool, handler)
}

// parentRuleID returns the id of the rule a rule sits directly under:
// "1.0.2a" is under "1.0.2", "1.0.2" under "1.0", and "Glossary.Go again"
// under "Glossary". A chapter has no parent and returns "".
func parentRuleID(id string) string {
	if n := len(id); n >= 2 && id[n-1] >= 'a' && id[n-1] <= 'z' && id[n-2] >= '0' && id[n-2] <= '9' {
		return id[:n-1]
	}
	if i := strings.LastIndex(id, "."); i >= 0 {
		return id[:i]
	}
	return ""
}
