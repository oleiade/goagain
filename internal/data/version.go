package data

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
)

//go:embed version.json
var embeddedVersion []byte

// Version identifies the embedded content, independently of the API schema and
// of the goagain release. scripts/sync-data.sh maintains Version and UpdatedAt;
// RulesVersion is edited by hand after scripts/sync-rules.sh, because only the
// PDF cover page carries it.
type Version struct {
	// Version is a short hash of internal/data/english/*.json.
	Version string `json:"version"`
	// UpdatedAt is the date (YYYY-MM-DD) the card data last changed.
	UpdatedAt string `json:"updated_at"`
	// RulesVersion is the Comprehensive Rules document version.
	RulesVersion string `json:"rules_version"`
}

func (s *Store) loadVersion() error {
	if err := json.Unmarshal(embeddedVersion, &s.Version); err != nil {
		return fmt.Errorf("parsing version.json: %w", err)
	}
	if s.Version.Version == "" || s.Version.UpdatedAt == "" || s.Version.RulesVersion == "" {
		return errors.New("version.json has an empty field")
	}
	return nil
}
