//go:build !windows

package harness

// H8.1a: a hook's block in the native loop, one call at a time and in a batch.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
)

func TestHookBlocksNativeCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), hooks.FileName)
	if err := os.WriteFile(path, []byte(`{"hooks":{"PreToolUse":[{"hooks":[
		{"type":"command","name":"guard","command":"if grep -q '\"id\":\"b\"'; then echo yasak >&2; exit 2; fi"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, parallel := range map[string]bool{"sequential": false, "parallel": true} {
		t.Run(name, func(t *testing.T) {
			pr := newProbe(nil)
			reg := tools.NewRegistry()
			if parallel {
				reg.Register(&parallelProbe{name: "Read", p: pr})
			} else {
				reg.Register(&seqProbe{name: "Read", p: pr})
			}
			calls := []ToolCall{pcall("a", "Read", ""), pcall("b", "Read", ""), pcall("c", "Read", "")}
			prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
			gate := approval.NewGate(approval.DenyAll, approval.WithHooks(hooks.New(path, nil)))
			l := newLoop(t, prov, reg, WithGate(gate))

			res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if indexOf(pr.events(), "start:b") >= 0 {
				t.Fatal("blocked call ran")
			}
			msgs := toolMessages(res.Messages)
			if len(msgs) != 3 || !msgs[1].IsError || !strings.Contains(msgs[1].Content, `Hook "guard" bu çağrıyı engelledi: yasak`) {
				t.Fatalf("results = %+v", msgs)
			}
			if msgs[0].IsError || msgs[2].IsError {
				t.Fatalf("a passing call failed: %+v", msgs)
			}
		})
	}
}
