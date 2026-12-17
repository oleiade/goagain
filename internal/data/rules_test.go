package data

import (
	"strings"
	"testing"
)

const fixtureRules = `1 Game Concepts
1.0 General
1.0.1 The rules in this document apply to any game of Flesh and Blood.
1.0.1a If an effect directly contradicts a rule, the effect wins.
This is a continuation line of 1.0.1a.
1.0.2 A restriction takes precedence over a requirement.
Glossary
(1H)
A subtype of a weapon object that is equipped to a weapon zone.[8.2.1]
Go again
An ability keyword that gives an action point.
Second line of the glossary entry.
Cost
concept: The requirement of payment from a player.[1.14]
property: The number of resources required to play the card.[2.2]
Deal
An effect keyword that means to reduce the life total. ([8.5.3])
`

func TestParseRules_Fixture(t *testing.T) {
	rules := parseRules(fixtureRules)

	wantIDs := []string{
		"1", "1.0", "1.0.1", "1.0.1a", "1.0.2",
		"Glossary", "Glossary.(1H)", "Glossary.Go again", "Glossary.Cost", "Glossary.Deal",
	}
	if len(rules) != len(wantIDs) {
		t.Fatalf("got %d rules, want %d: %+v", len(rules), len(wantIDs), rules)
	}
	for i, id := range wantIDs {
		if rules[i].ID != id {
			t.Errorf("rules[%d].ID = %q, want %q", i, rules[i].ID, id)
		}
	}
}

func TestParseRules_TextJoining(t *testing.T) {
	rules := parseRules(fixtureRules)

	byID := make(map[string]Rule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
	}

	if got, want := byID["1"].Text, "Game Concepts"; got != want {
		t.Errorf("rule 1 Text = %q, want %q", got, want)
	}
	if got, want := byID["1.0.1"].Text, "The rules in this document apply to any game of Flesh and Blood."; got != want {
		t.Errorf("rule 1.0.1 Text = %q, want %q", got, want)
	}

	wantSubText := "If an effect directly contradicts a rule, the effect wins.\nThis is a continuation line of 1.0.1a."
	if got := byID["1.0.1a"].Text; got != wantSubText {
		t.Errorf("rule 1.0.1a Text = %q, want %q", got, wantSubText)
	}

	wantGlossaryText := "Go again\nAn ability keyword that gives an action point.\nSecond line of the glossary entry."
	if got := byID["Glossary.Go again"].Text; got != wantGlossaryText {
		t.Errorf("glossary entry Go again Text = %q, want %q", got, wantGlossaryText)
	}

	if got, want := byID["1.0.2"].Text, "A restriction takes precedence over a requirement."; got != want {
		t.Errorf("rule 1.0.2 absorbed glossary text: got %q, want %q", got, want)
	}
}

func TestParseRules_DocumentOrder(t *testing.T) {
	rules := parseRules(fixtureRules)
	for i := 1; i < len(rules); i++ {
		if rules[i].ID == rules[i-1].ID {
			t.Errorf("duplicate adjacent ID %q at index %d", rules[i].ID, i)
		}
	}
}

func TestLoadRules_RealFile(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	if len(store.Rules) < minParsedRules {
		t.Fatalf("parsed %d rules, want at least %d", len(store.Rules), minParsedRules)
	}
	if len(store.RulesByID) == 0 {
		t.Fatalf("RulesByID index is empty")
	}

	rule, ok := store.RulesByID["8.3.5"]
	if !ok {
		t.Fatalf("expected rule 8.3.5 (Go again) to exist")
	}
	if !strings.Contains(rule.Text, "Gain 1 action point") {
		t.Errorf("rule 8.3.5 Text = %q, want it to mention %q", rule.Text, "Gain 1 action point")
	}

	// The glossary follows the last numbered rule and must not be glued onto it.
	last := store.Rules[0]
	for _, r := range store.Rules {
		if r.ID == glossaryID {
			break
		}
		last = r
	}
	if strings.Contains(last.Text, "\n") {
		t.Errorf("last numbered rule %s spans several lines, glossary likely absorbed: %q", last.ID, last.Text)
	}

	goAgain, ok := store.RulesByID["Glossary.Go again"]
	if !ok {
		t.Fatalf("expected glossary entry Go again to exist")
	}
	if !strings.Contains(goAgain.Text, "[8.3.5]") {
		t.Errorf("glossary Go again Text = %q, want it to cite 8.3.5", goAgain.Text)
	}

	// Every glossary term has a definition. A term with none means the
	// isGlossaryTerm heuristic misread a definition line in a new CR export.
	entries := 0
	for _, r := range store.Rules {
		if !strings.HasPrefix(r.ID, glossaryID+".") {
			continue
		}
		entries++
		if !strings.Contains(r.Text, "\n") {
			t.Errorf("glossary entry %q has no definition", r.ID)
		}
	}
	if entries < 100 {
		t.Errorf("parsed %d glossary entries, want at least 100", entries)
	}
}
