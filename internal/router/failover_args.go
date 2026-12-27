package router

import (
	"encoding/json"
	"fmt"
)

// CLI arguments are a provider-specific contract. A cross-provider retry must
// never reinterpret an unknown option, model name, or permission grant.
func failoverArgs(source, target string, args []string) ([]string, error) {
	if source == target || len(args) == 0 {
		return args, nil
	}
	if source == "claude" && target == "codex" {
		for i := 0; i < len(args); i += 2 {
			if args[i] != "--permission-mode" || i+1 >= len(args) {
				return nil, fmt.Errorf("router: %s → %s geçişinde CLI seçenekleri uyumsuz; hedef markaya özel ajan seçin", source, target)
			}
			if args[i+1] != "default" && args[i+1] != "acceptEdits" {
				return nil, fmt.Errorf("router: %s → %s geçişinde izin modu taşınamıyor", source, target)
			}
		}
		// Claude's approval modes have no exact Codex equivalent. Restrict
		// this fallback to reads instead of silently granting shell writes.
		return []string{"--sandbox", "read-only"}, nil
	}
	return nil, fmt.Errorf("router: %s → %s geçişinde CLI seçenekleri uyumsuz; hedef markaya özel ajan seçin", source, target)
}

// StripClaudeIsolationArgs removes the exact claudeIsolationArgs sequence
// wherever it appears and leaves everything else untouched - including a
// caller's own --setting-sources with a different value, which stays for
// whoever judges the rest. The router itself never needs this (withIsolation
// runs after failoverArgs, so the flags are never in a source arg list);
// it exists for httpapi's fail-closed chat allowlist, which sees the
// per-candidate args and re-applies a stricter version of both flags itself.
func StripClaudeIsolationArgs(args []string) []string {
	n := len(claudeIsolationArgs)
	var out []string
	for i := 0; i < len(args); {
		if i+n <= len(args) && equalArgs(args[i:i+n], claudeIsolationArgs) {
			i += n
			// The isolation's --settings follows; what the caller had put
			// in it (fast mode) is given back as its own --settings.
			if i+1 < len(args) && args[i] == "--settings" {
				var settings map[string]json.RawMessage
				if json.Unmarshal([]byte(args[i+1]), &settings) == nil {
					for key := range claudeIsolationSettings {
						delete(settings, key)
					}
					if len(settings) > 0 {
						encoded, _ := json.Marshal(settings)
						out = append(out, "--settings", string(encoded))
					}
					i += 2
				}
			}
			continue
		}
		out = append(out, args[i])
		i++
	}
	return out
}

func equalArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
