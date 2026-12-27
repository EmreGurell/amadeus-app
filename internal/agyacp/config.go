// Package agyacp talks to the Antigravity CLI through its own supported
// interface, `agy acp`: an Agent Client Protocol server over stdio (JSON-RPC,
// one message per line). It is shared by the turn executor (cliexec) and the
// model catalog, so it knows nothing about either.
//
// Google's terms allow running the unmodified agy behind another interface and
// forbid using its login tokens anywhere else: nothing here reads a token, the
// CLI does its own sign-in.
package agyacp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
)

// Brand is the provider catalog's id for Antigravity.
const Brand = "antigravity"

const appDataDir = "antigravity-cli"

// Args is the argv of an isolated server whose state lives in dir. The
// person's own customizations (skills, hooks, MCP servers, rules) stay out:
// a turn runs on Amadeus's tools and identity.
func Args(dir string) []string {
	return []string{"acp", "--gemini-dir", dir, "--include-default-customizations=false", "--disable-telemetry"}
}

// Prepare writes the permission rules every server started on dir runs under.
// agy evaluates deny before ask before allow, whatever the session's mode:
//
//   - its own shell, file writing, web and browser tools are denied, so
//     Amadeus's MCP tools (behind the approval gate and the protected paths)
//     are the only way to do any of it;
//   - reading is not denied outright: agy may keep a large MCP tool's schema in
//     a file of its own and read it before the call. Only that directory is
//     allowed; a session's folder is an empty one, and any other read asks,
//     which the client refuses (Conn).
//
// Other keys agy wrote to the file are kept.
func Prepare(dir string) error {
	base := filepath.Join(dir, appDataDir)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return fmt.Errorf("agyacp: settings directory: %w", err)
	}
	path := filepath.Join(base, "settings.json")
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("agyacp: read settings: %w", err)
	}
	settings := map[string]any{}
	if len(bytes.TrimSpace(current)) > 0 && json.Unmarshal(current, &settings) != nil {
		settings = map[string]any{}
	}
	if settings == nil { // the file held "null"
		settings = map[string]any{}
	}
	wanted := map[string]any{
		"permissions": map[string]any{
			"allow": []any{"mcp(" + ServerName + "/*)", "read_file(" + filepath.Join(base, "mcp") + ")"},
			"ask":   []any{},
			"deny":  []any{"command(*)", "write_file(*)", "read_url(*)", "execute_url(*)", "download_url(*)"},
		},
		"toolPermission": "request-review",
		"agentMode":      "",
	}
	changed := false
	for key, value := range wanted {
		if !reflect.DeepEqual(settings[key], value) {
			settings[key], changed = value, true
		}
	}
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	// Turns of one account may start together: each replaces the whole file.
	tmp, err := os.CreateTemp(base, ".settings-*.json")
	if err != nil {
		return fmt.Errorf("agyacp: write settings: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(data, '\n'))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("agyacp: write settings: %w", err)
	}
	return nil
}

// ServerName is the MCP server name the rules above allow: the bridge's.
const ServerName = "amadeus"

// SessionParams are session/new's and session/resume's shared parameters. The
// bridge's tools are asked for up front: by default agy lists only their names
// and lets the model fetch a schema from a file first.
func SessionParams(cwd, systemPrompt string, servers []MCPServer) map[string]any {
	if servers == nil {
		servers = []MCPServer{}
	}
	meta := map[string]any{"antigravity": map[string]any{"forceAllToolsEager": true, "eagerMcpServers": []string{ServerName}}}
	if systemPrompt != "" {
		meta["systemPrompt"] = map[string]any{"append": systemPrompt}
	}
	return map[string]any{"cwd": cwd, "mcpServers": servers, "_meta": meta}
}

// MCPServer is an HTTP MCP server of a session.
type MCPServer struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	URL     string   `json:"url"`
	Headers []Header `json:"headers"`
}

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
