// Package skills mirrors internal/agents' Table pattern for the
// importable/authorable capabilities a skill grants an agent (Amadeus#13):
// type=prompt is a SKILL.md/plugin-format instruction bundle, type=mcp is a
// tool server. The dashboard-backend's skills table is the source of truth
// (apps/dashboard/backend/src/skills/skills.service.ts); this package is the
// gateway's own synced copy, used at invocation time to resolve an agent's
// assigned skills into real --plugin-dir/--mcp-config CLI args (later step).
package skills

import (
	"errors"
	"fmt"
	"sync"
)

// Skill is one imported/authored capability. Field names/JSON tags match
// the dashboard-backend's SkillView (skills.service.ts toView()) - the
// gateway decodes that shape directly off the wire, no translation layer.
type Skill struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description" json:"description"`
	Type        string   `yaml:"type" json:"type"`     // "prompt" | "mcp"
	Source      string   `yaml:"source" json:"source"` // "github" | "authored"
	Active      *bool    `yaml:"active,omitempty" json:"active,omitempty"`
	RepoURL     string   `yaml:"repo_url,omitempty" json:"repo_url,omitempty"`
	Ref         string   `yaml:"ref,omitempty" json:"ref,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Content     string   `yaml:"content,omitempty" json:"content,omitempty"` // type=prompt: SKILL.md text
	// Connection holds REAL values (not $SECRET: placeholders) - the
	// dashboard-backend resolves secrets before pushing (skillPushBody /
	// resolveConnection, Amadeus#13 adım 3), the gateway needs working
	// material to materialize a functioning --mcp-config/profile TOML.
	Connection map[string]any `yaml:"connection,omitempty" json:"connection,omitempty"`
	// MCPPolicy is type=mcp only (OA-02 faz 3) - nil means every tool is
	// unknown effect/prompt approval, see MCPPolicy's doc comment.
	MCPPolicy *MCPPolicy `yaml:"mcp_policy,omitempty" json:"mcp_policy,omitempty"`
	// Botless (type=mcp) gives the connection to the person's own chats with no
	// bot chosen, beside the bots it is assigned to.
	Botless bool `yaml:"botless,omitempty" json:"botless,omitempty"`
}

// ErrDuplicateID is returned by Add when a skill with the given id already
// exists.
var ErrDuplicateID = errors.New("skills: id already exists")

// ErrNotFound is returned by Update/Remove when no skill has the given id.
var ErrNotFound = errors.New("skills: id not found")

// Table is the full set of synced skills. Safe for concurrent read/write -
// mirrors internal/agents.Table's mutex pattern (the dashboard pushes
// create/update/delete live, without a gateway restart).
type Table struct {
	mu    sync.RWMutex
	byID  map[string]Skill
	order []string
}

// New builds an empty, mutable Table.
func New() *Table {
	return &Table{byID: make(map[string]Skill)}
}

func validate(s Skill) error {
	if s.ID == "" {
		return errors.New("id is required")
	}
	if s.Name == "" {
		return fmt.Errorf("%s: name is required", s.ID)
	}
	if s.Type != "prompt" && s.Type != "mcp" {
		return fmt.Errorf("%s: type must be \"prompt\" or \"mcp\", got %q", s.ID, s.Type)
	}
	return nil
}

// Resolve returns the skill with the given id, if configured.
func (t *Table) Resolve(id string) (Skill, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	s, ok := t.byID[id]
	return s, ok
}

// List returns all configured skills in insertion order. Returns a copy.
func (t *Table) List() []Skill {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]Skill, 0, len(t.order))
	for _, id := range t.order {
		out = append(out, t.byID[id])
	}
	return out
}

// BotlessConnections are the ids of the active connections a chat with no bot
// may use. One whose transport or environment cannot be read is left out: it
// would otherwise end every such chat's turn, not one bot's.
func (t *Table) BotlessConnections() []string {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	var ids []string
	for _, id := range t.order {
		s := t.byID[id]
		transport, _ := s.Connection["transport"].(string)
		switch s.Connection["env"].(type) {
		case nil, map[string]any, map[string]string:
		default:
			continue
		}
		if s.Botless && s.Type == "mcp" && (s.Active == nil || *s.Active) && (transport == "stdio" || transport == "http") {
			ids = append(ids, id)
		}
	}
	return ids
}

// Len returns the number of configured skills.
func (t *Table) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.order)
}

// Add registers a new skill. Returns ErrDuplicateID if id already exists.
func (t *Table) Add(s Skill) error {
	if err := validate(s); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.byID[s.ID]; dup {
		return ErrDuplicateID
	}
	t.byID[s.ID] = s
	t.order = append(t.order, s.ID)
	return nil
}

// Update replaces the skill at id with s. s.ID is forced to id. Returns
// ErrNotFound if id isn't configured.
func (t *Table) Update(id string, s Skill) error {
	s.ID = id
	if err := validate(s); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.byID[id]; !ok {
		return ErrNotFound
	}
	t.byID[id] = s
	return nil
}

// Remove deletes the skill at id. Returns ErrNotFound if id isn't
// configured.
func (t *Table) Remove(id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.byID[id]; !ok {
		return ErrNotFound
	}
	delete(t.byID, id)
	for i, oid := range t.order {
		if oid == id {
			t.order = append(t.order[:i], t.order[i+1:]...)
			break
		}
	}
	return nil
}

// ReplaceAll swaps the whole table for items in one locked step - the
// centre-pull path (Amadeus#27 6a-2): an environment that refetched the
// roster must not expose a half-applied mix of old and new rows to a
// concurrent Resolve/List, nor keep entries the centre has since removed.
// Every item is validated and ids must be unique BEFORE anything changes,
// so an invalid roster leaves the current one untouched. Order is items'
// order, the same contract Load/Add give List.
func (t *Table) ReplaceAll(items []Skill) error {
	byID := make(map[string]Skill, len(items))
	order := make([]string, 0, len(items))
	for _, it := range items {
		if err := validate(it); err != nil {
			return err
		}
		if _, dup := byID[it.ID]; dup {
			return fmt.Errorf("%w: %q", ErrDuplicateID, it.ID)
		}
		byID[it.ID] = it
		order = append(order, it.ID)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byID = byID
	t.order = order
	return nil
}

// RuntimeConnection copies an MCP connection without Amadeus-only keys.
// Those keys must not land in Claude's mcp-config.json.
func RuntimeConnection(conn map[string]any) map[string]any {
	if conn == nil {
		return nil
	}
	out := make(map[string]any, len(conn))
	for k, v := range conn {
		switch k {
		case "observe_tool", "deliver_tool":
			continue
		default:
			out[k] = v
		}
	}
	return out
}

// ClaudeConnection is conn as Claude Code's --mcp-config wants it. It knows an
// address-based server only by "type" and "headers": one written in Amadeus's
// own keys ("transport", "bearer_token_env") it leaves out without a word.
func ClaudeConnection(conn map[string]any) map[string]any {
	if transport, _ := conn["transport"].(string); transport != "http" {
		return RuntimeConnection(conn)
	}
	out := map[string]any{"type": "http", "url": conn["url"]}
	if token, _ := conn["bearer_token_env"].(string); token != "" {
		out["headers"] = map[string]any{"Authorization": "Bearer " + token}
	}
	return out
}
