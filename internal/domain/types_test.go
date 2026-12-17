package domain

import "testing"

func TestCard_HasClassAndHasTalent(t *testing.T) {
	iceWizard := &Card{Types: []string{"Ice", "Wizard", "Action"}}
	hybrid := &Card{Types: []string{"Guardian", "Warrior", "Action"}}

	cases := []struct {
		name string
		got  bool
		want bool
	}{
		{"talent before class still has the class", iceWizard.HasClass("Wizard"), true},
		{"class match ignores case", iceWizard.HasClass("wizard"), true},
		{"a talent is not a class", iceWizard.HasClass("Ice"), false},
		{"a card type is not a class", iceWizard.HasClass("Action"), false},
		{"talent match ignores case", iceWizard.HasTalent("ice"), true},
		{"a class is not a talent", iceWizard.HasTalent("Wizard"), false},
		{"hybrid has its first class", hybrid.HasClass("Guardian"), true},
		{"hybrid has its second class", hybrid.HasClass("Warrior"), true},
		{"rule 2.11.6a classes missing before", (&Card{Types: []string{"Pirate"}}).HasClass("Pirate"), true},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}
