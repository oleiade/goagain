package data

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"
)

// version.json is committed next to the data it describes, so nothing but these
// checks stops the two from drifting apart.
func TestVersionMatchesEmbeddedData(t *testing.T) {
	s := &Store{}
	if err := s.loadVersion(); err != nil {
		t.Fatal(err)
	}

	entries, err := embeddedData.ReadDir("english") // sorted by filename
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	for _, e := range entries {
		b, err := embeddedData.ReadFile("english/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		h.Write(b)
	}
	if want := hex.EncodeToString(h.Sum(nil))[:12]; s.Version.Version != want {
		t.Errorf("version.json version = %q, card data hashes to %q; run scripts/sync-data.sh", s.Version.Version, want)
	}

	if _, err := time.Parse(time.DateOnly, s.Version.UpdatedAt); err != nil {
		t.Errorf("updated_at: %v", err)
	}

	readme, err := os.ReadFile("rules/README.md")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Document version: " + s.Version.RulesVersion + "\n"; !strings.Contains(string(readme), want) {
		t.Errorf("rules/README.md does not contain %q; update it and version.json together", want)
	}
}
