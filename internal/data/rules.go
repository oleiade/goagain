package data

import (
	"bufio"
	"embed"
	"fmt"
	"regexp"
	"strings"
)

//go:embed rules/comprehensive-rules.txt
var embeddedRules embed.FS

const minParsedRules = 300

// Rule is a single numbered entry from the Comprehensive Rules: a chapter
// ("1"), section ("1.0"), rule ("1.0.1"), sub-rule ("1.0.1a"), the glossary
// heading ("Glossary"), or a glossary entry ("Glossary.Go again").
type Rule struct {
	ID   string
	Text string
}

// glossaryID is the unnumbered heading that starts the glossary, the last
// section of the document. Entries get IDs under it so get_rule can fetch
// one term or, with the bare heading, the whole glossary.
const glossaryID = "Glossary"

// ruleIDLine matches a line that starts a new Rule: chapters ("1"),
// sections ("1.0"), rules and sub-rules ("1.0.1", "1.0.1a").
var ruleIDLine = regexp.MustCompile(`^(\d+(?:\.\d+)*[a-z]?)[ \t]+(.*)$`)

// isGlossaryTerm reports whether a glossary line names a term rather than
// defining one. The glossary is a term line followed by one or more
// definition lines, and only punctuation tells them apart: a definition is
// a sentence ("... cards.", "...[8.5.3]", "...([8.5.3])") or a qualified
// sense ("ability: ..."), while a term like "Go again" or "(1H)" is neither.
//
// ponytail: punctuation heuristic tuned on CR 2.15.1; TestLoadRules_RealFile
// fails if a future export breaks it (a term with no definition).
func isGlossaryTerm(line string) bool {
	if strings.Contains(line, ": ") {
		return false
	}
	for _, suffix := range []string{".", "]", ".)", "])"} {
		if strings.HasSuffix(line, suffix) {
			return false
		}
	}
	return true
}

// parseRules splits the Comprehensive Rules plain text into Rule entries in
// document order. A line matching ruleIDLine starts a new Rule; any line
// that doesn't append to the current rule's Text. Text before the first
// numbered line (the preface) is dropped. From the glossary heading on,
// every term line starts a new "Glossary.<term>" Rule instead, so the
// glossary is searchable and never piles onto the last numbered rule.
func parseRules(text string) []Rule {
	var rules []Rule
	current := -1
	inGlossary := false

	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == glossaryID {
			inGlossary = true
			rules = append(rules, Rule{ID: glossaryID, Text: glossaryID})
			current = len(rules) - 1
			continue
		}
		if inGlossary {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if isGlossaryTerm(line) {
				rules = append(rules, Rule{ID: glossaryID + "." + line, Text: line})
				current = len(rules) - 1
				continue
			}
			rules[current].Text += "\n" + line
			continue
		}
		if m := ruleIDLine.FindStringSubmatch(line); m != nil {
			rules = append(rules, Rule{ID: m[1], Text: m[2]})
			current = len(rules) - 1
			continue
		}
		if current < 0 || strings.TrimSpace(line) == "" {
			continue
		}
		rules[current].Text += "\n" + line
	}

	return rules
}

func (s *Store) loadRules() error {
	data, err := embeddedRules.ReadFile("rules/comprehensive-rules.txt")
	if err != nil {
		return fmt.Errorf("reading comprehensive-rules.txt: %w", err)
	}

	rules := parseRules(string(data))
	if len(rules) < minParsedRules {
		return fmt.Errorf("parsed only %d rules from comprehensive-rules.txt, expected at least %d", len(rules), minParsedRules)
	}

	s.Rules = rules
	s.RulesByID = make(map[string]*Rule, len(rules))
	for i := range s.Rules {
		s.RulesByID[s.Rules[i].ID] = &s.Rules[i]
	}

	return nil
}
