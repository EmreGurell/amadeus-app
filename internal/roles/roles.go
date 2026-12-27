// Package roles maps an orchestration role (ceo, coder, qa, ...) to the
// brand + extra CLI args it should run with. It sits above accounts.Pool:
// a role resolves to a brand, then router's existing brand-based candidate
// selection and failover run unchanged.
package roles

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Role is one orchestration role's routing target.
type Role struct {
	ID        string   `yaml:"id"`
	Brand     string   `yaml:"brand"`                // e.g. "claude", "codex" - matches accounts.Account.Brand
	ExtraArgs []string `yaml:"extra_args,omitempty"` // appended to the CLI invocation, e.g. ["--model", "opus"]
}

// Table is the full set of configured roles, loaded from roles.yaml.
type Table struct {
	Roles []Role `yaml:"roles"`
}

// Load reads and validates a role table from path.
func Load(path string) (*Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("roles: read %s: %w", path, err)
	}

	var t Table
	if err := yaml.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("roles: parse %s: %w", path, err)
	}

	seen := make(map[string]bool, len(t.Roles))
	for i, r := range t.Roles {
		if r.ID == "" {
			return nil, fmt.Errorf("roles: entry %d: id is required", i)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("roles: duplicate id %q", r.ID)
		}
		seen[r.ID] = true

		if r.Brand == "" {
			return nil, fmt.Errorf("roles: %s: brand is required", r.ID)
		}
	}

	return &t, nil
}

// Resolve returns the role with the given id, if configured.
func (t *Table) Resolve(id string) (Role, bool) {
	for _, r := range t.Roles {
		if r.ID == id {
			return r, true
		}
	}
	return Role{}, false
}
