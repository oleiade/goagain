package data

import (
	"strings"
	"testing"

	"github.com/oleiade/goagain/internal/domain"
)

func TestNewStore(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	dataStats, indexStats := store.Stats()

	if dataStats["cards"] == 0 {
		t.Error("Expected cards to be loaded")
	}
	if dataStats["sets"] == 0 {
		t.Error("Expected sets to be loaded")
	}
	if dataStats["keywords"] == 0 {
		t.Error("Expected keywords to be loaded")
	}
	if dataStats["abilities"] == 0 {
		t.Error("Expected abilities to be loaded")
	}
	if dataStats["types"] == 0 {
		t.Error("Expected types to be loaded")
	}

	t.Logf("Loaded data: %d cards, %d sets, %d keywords, %d abilities, %d types",
		dataStats["cards"], dataStats["sets"], dataStats["keywords"], dataStats["abilities"], dataStats["types"])

	if indexStats["cards_by_id"] == 0 {
		t.Error("Expected cards_by_id index to be built")
	}
	if indexStats["cards_by_class"] == 0 {
		t.Error("Expected cards_by_class index to be built")
	}
	t.Logf("Loaded indexes: %d cards_by_id, %d cards_by_name, %d cards_by_set_id, %d sets_by_id, %d keywords_by_name, %d types_by_name, %d cards_by_class, %d cards_by_type, %d cards_by_keyword",
		indexStats["cards_by_id"], indexStats["cards_by_name"], indexStats["cards_by_set_id"], indexStats["sets_by_id"], indexStats["keywords_by_name"], indexStats["types_by_name"], indexStats["cards_by_class"], indexStats["cards_by_type"], indexStats["cards_by_keyword"])
}

func TestGetCardByID(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	// Get a known card ID from the data
	if len(store.Cards) == 0 {
		t.Skip("No cards loaded")
	}

	expectedCard := store.Cards[0]
	card := store.GetCardByID(expectedCard.UniqueID)

	if card == nil {
		t.Fatalf("GetCardByID(%q) returned nil", expectedCard.UniqueID)
	}

	if card.Name != expectedCard.Name {
		t.Errorf("GetCardByID() name = %q, want %q", card.Name, expectedCard.Name)
	}
}

func TestGetCardsByName(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	// Search for a card that should exist
	cards := store.GetCardsByName("Enlightened Strike")
	if len(cards) == 0 {
		t.Error("Expected to find 'Enlightened Strike'")
	}

	// Verify case insensitivity
	cardsLower := store.GetCardsByName("enlightened strike")
	if len(cardsLower) != len(cards) {
		t.Errorf("Case insensitive search failed: got %d, want %d", len(cardsLower), len(cards))
	}
}

func TestSearchCards(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	tests := []struct {
		name      string
		filter    CardFilter
		want      func(cards []*domain.Card, total int) bool
		wantTotal int
	}{
		{
			name:   "filter by name",
			filter: CardFilter{Name: "Strike", Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				return len(cards) > 0 && len(cards) <= 10 && total > 0
			},
		},
		{
			name:   "filter by class",
			filter: CardFilter{Class: "Warrior", Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				for _, c := range cards {
					if !c.HasClass("Warrior") {
						return false
					}
				}
				return len(cards) > 0 && total > 0
			},
		},
		{
			name:   "filter by pitch",
			filter: CardFilter{Pitch: "1", Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				for _, c := range cards {
					if c.Pitch != "1" {
						return false
					}
				}
				return len(cards) > 0 && total > 0
			},
		},
		{
			name:   "filter by cost",
			filter: CardFilter{Cost: "0", Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				for _, c := range cards {
					if c.Cost != "0" {
						return false
					}
				}
				return len(cards) > 0 && total > 0
			},
		},
		{
			name:   "filter by rarity",
			filter: CardFilter{Rarity: "M", Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				for _, c := range cards {
					found := false
					for _, printing := range c.Printings {
						if strings.EqualFold(printing.Rarity, "M") {
							found = true
							break
						}
					}
					if !found {
						return false
					}
				}
				return len(cards) > 0 && total > 0
			},
		},
		{
			name:   "filter by text",
			filter: CardFilter{TextQuery: "go again", Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				return len(cards) > 0 && total > 0
			},
		},
		{
			name:   "filter by format legality",
			filter: CardFilter{LegalIn: domain.FormatBlitz, Limit: 10},
			want: func(cards []*domain.Card, total int) bool {
				for _, c := range cards {
					leg := c.GetLegality(domain.FormatBlitz)
					if !leg.Legal {
						return false
					}
				}
				return len(cards) > 0 && total > 0
			},
		},
		{
			name:   "pagination",
			filter: CardFilter{Limit: 5, Offset: 0},
			want: func(cards []*domain.Card, total int) bool {
				return len(cards) == 5 && total > 5
			},
		},
		{
			name:   "pagination out of bounds",
			filter: CardFilter{Limit: 5, Offset: 100000},
			want: func(cards []*domain.Card, total int) bool {
				return len(cards) == 0 && total > 0
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cards, total := store.SearchCards(tt.filter)
			if !tt.want(cards, total) {
				t.Errorf("SearchCards(%+v) did not meet expectations, got %d cards and total %d", tt.filter, len(cards), total)
			}
		})
	}
}

func TestGetSetByID(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	// WTR is the first set
	set := store.GetSetByID("WTR")
	if set == nil {
		t.Fatal("Expected to find set WTR")
	}

	if set.Name != "Welcome to Rathe" {
		t.Errorf("GetSetByID(WTR) name = %q, want 'Welcome to Rathe'", set.Name)
	}

	// Test case insensitivity
	setLower := store.GetSetByID("wtr")
	if setLower == nil {
		t.Fatal("Case insensitive lookup failed for 'wtr'")
	}
}

func TestGetKeywordByName(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	kw := store.GetKeywordByName("Go again")
	if kw == nil {
		t.Fatal("Expected to find keyword 'Go again'")
	}

	if kw.DescriptionPlain == "" {
		t.Error("Expected keyword to have a description")
	}

	// Test case insensitivity
	kwLower := store.GetKeywordByName("go again")
	if kwLower == nil {
		t.Fatal("Case insensitive lookup failed for 'go again'")
	}
}

// TestSearchCards_KeywordUnion exercises the partial-keyword path of SearchCards.
// The pre-fix implementation only picked one matching keyword's bucket (chosen by
// random map iteration order) and silently dropped cards under any other matching
// keyword; results were both nondeterministic and incomplete. This test asserts
// dedupe by UniqueID and that every returned card actually carries a keyword that
// contains the needle.
func TestSearchCards_KeywordUnion(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	needle := "go"
	filter := CardFilter{Keyword: needle, Limit: 5000}
	cards, total := store.SearchCards(filter)
	if total == 0 {
		t.Fatalf("expected at least one card matching keyword %q", needle)
	}

	seen := make(map[string]struct{}, len(cards))
	for _, c := range cards {
		if _, dup := seen[c.UniqueID]; dup {
			t.Errorf("duplicate card in results: %s (%s)", c.UniqueID, c.Name)
		}
		seen[c.UniqueID] = struct{}{}

		match := false
		for _, kw := range c.CardKeywords {
			if strings.Contains(strings.ToLower(kw), needle) {
				match = true
				break
			}
		}
		if !match {
			t.Errorf("card %s (%s) has no keyword containing %q: keywords=%v", c.UniqueID, c.Name, needle, c.CardKeywords)
		}
	}

	// Determinism across calls (no implicit dependence on map iteration order).
	_, total2 := store.SearchCards(filter)
	if total != total2 {
		t.Errorf("non-deterministic totals across calls: %d then %d", total, total2)
	}
}

func TestSearchCards_OffsetPagination(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	page1, total1 := store.SearchCards(CardFilter{Limit: 5, Offset: 0})
	page2, total2 := store.SearchCards(CardFilter{Limit: 5, Offset: 5})

	if total1 != total2 {
		t.Fatalf("total mismatch across pages: %d then %d", total1, total2)
	}
	if len(page1) != 5 || len(page2) != 5 {
		t.Fatalf("expected 5 cards per page, got %d and %d", len(page1), len(page2))
	}

	seen := make(map[string]struct{}, len(page1))
	for _, c := range page1 {
		seen[c.UniqueID] = struct{}{}
	}
	for _, c := range page2 {
		if _, dup := seen[c.UniqueID]; dup {
			t.Errorf("card %s (%s) appears in both offset 0 and offset 5 pages", c.UniqueID, c.Name)
		}
	}
}

func TestCardLegality(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	// Find a card that's legal in blitz
	filter := CardFilter{LegalIn: domain.FormatBlitz, Limit: 1}
	cards, _ := store.SearchCards(filter)

	if len(cards) == 0 {
		t.Skip("No blitz-legal cards found")
	}

	card := cards[0]
	legality := card.GetLegality(domain.FormatBlitz)

	if !legality.Legal {
		t.Errorf("Card %q should be legal in Blitz", card.Name)
	}
}

// TestSearchCards_CombinedFiltersNarrow guards against an index-seeded search
// skipping the other filters: every filter must hold for every result.
func TestSearchCards_CombinedFiltersNarrow(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	inSet := func(c *domain.Card, set string) bool {
		for _, p := range c.Printings {
			if p.SetID == set {
				return true
			}
		}
		return false
	}

	cases := []struct {
		name   string
		filter CardFilter
		match  func(*domain.Card) bool
	}{
		{"class and type", CardFilter{Class: "Ninja", Type: "Equipment"}, func(c *domain.Card) bool {
			return c.HasClass("Ninja") && c.HasType("Equipment")
		}},
		{"class and set", CardFilter{Class: "Ninja", SetID: "WTR"}, func(c *domain.Card) bool {
			return c.HasClass("Ninja") && inSet(c, "WTR")
		}},
		{"type and set", CardFilter{Type: "Equipment", SetID: "WTR"}, func(c *domain.Card) bool {
			return c.HasType("Equipment") && inSet(c, "WTR")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.filter.Limit = 10000
			cards, total := store.SearchCards(tc.filter)
			if total == 0 {
				t.Fatalf("expected matches for %+v", tc.filter)
			}
			for _, c := range cards {
				if !tc.match(c) {
					t.Errorf("card %s (%s) does not satisfy every filter", c.UniqueID, c.Name)
				}
			}
		})
	}
}

func TestSearchCards_IgnoresCase(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	pairs := [][2]CardFilter{
		{{Class: "Ninja"}, {Class: "nInJa"}},
		{{Type: "Equipment"}, {Type: "equipment"}},
		{{SetID: "WTR"}, {SetID: "wtr"}},
	}
	for _, p := range pairs {
		_, want := store.SearchCards(p[0])
		_, got := store.SearchCards(p[1])
		if want == 0 || got != want {
			t.Errorf("%+v matched %d cards, %+v matched %d; want equal and non-zero", p[0], want, p[1], got)
		}
	}
}

func TestSearchCards_SetResultsAreUnique(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	for setID := range store.SetsByID {
		cards, _ := store.SearchCards(CardFilter{SetID: setID, Limit: 10000})
		seen := make(map[string]bool, len(cards))
		for _, c := range cards {
			if seen[c.UniqueID] {
				t.Errorf("set %s: card %s (%s) returned twice", setID, c.UniqueID, c.Name)
			}
			seen[c.UniqueID] = true
		}
	}
}

// TestSearchCards_KeywordOrderIsStable guards pagination: if the order of a
// keyword search changed between calls, pages could skip or repeat cards.
func TestSearchCards_KeywordOrderIsStable(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	ids := func() string {
		cards, _ := store.SearchCards(CardFilter{Keyword: "ward", Limit: 20})
		var b strings.Builder
		for _, c := range cards {
			b.WriteString(c.UniqueID + ",")
		}
		return b.String()
	}
	first := ids()
	if first == "" {
		t.Fatal("expected cards with a keyword containing \"ward\"")
	}
	for range 20 {
		if got := ids(); got != first {
			t.Fatalf("keyword search order changed between calls:\n%s\n%s", first, got)
		}
	}
}

// TestSearchCards_ClassMatchesEveryCardOfThatClass guards against matching
// only a card's first class-like type: "Ice Wizard" cards are Wizard cards,
// and a hybrid card belongs to both of its classes.
func TestSearchCards_ClassMatchesEveryCardOfThatClass(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	checked := 0
	for key, cards := range store.CardsByType {
		// Index keys are lowercase; recover the spelling the data uses.
		typeName := ""
		for _, t := range cards[0].Types {
			if strings.EqualFold(t, key) {
				typeName = t
			}
		}
		if !domain.IsClass(typeName) {
			continue
		}
		checked++
		_, total := store.SearchCards(CardFilter{Class: typeName})
		if total != len(cards) {
			t.Errorf("class=%s matched %d cards, want the %d cards of that type", typeName, total, len(cards))
		}
	}
	if checked < 17 {
		t.Errorf("checked %d classes, want every class of rule 2.11.6a", checked)
	}
}

func TestSearchCards_TalentMatchesEveryCardWithThatTalent(t *testing.T) {
	store, err := NewStore(nil)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	for _, talent := range []string{"Draconic", "Ice", "Light", "Chaos", "Revered", "Reviled"} {
		want := len(store.CardsByType[strings.ToLower(talent)])
		_, total := store.SearchCards(CardFilter{Talent: talent})
		if want == 0 || total != want {
			t.Errorf("talent=%s matched %d cards, want the %d cards of that type", talent, total, want)
		}
		if _, n := store.SearchCards(CardFilter{Class: talent}); n != 0 {
			t.Errorf("class=%s matched %d cards; %s is a talent, not a class", talent, n, talent)
		}
	}
}
