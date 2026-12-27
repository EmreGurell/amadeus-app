//go:build !windows

package harness

// H8.1b: PostToolUse in the native loop: one call at a time, in a batch, after
// an approval, and not for a call that was refused.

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

func nativeHooks(t *testing.T, body string) *hooks.Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), hooks.FileName)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return hooks.New(path, nil)
}

func TestPostHookOnNativeCalls(t *testing.T) {
	// Each hook run says which call it saw.
	set := nativeHooks(t, `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","name":"after",
		"command":"sed 's/.*\"tool_input\":{[^}]*\"id\":\"\\([a-z]\\)\".*/saw-\\1/' >&2; exit 2"}]}]}}`)
	for name, parallel := range map[string]bool{"sequential": false, "parallel": true} {
		t.Run(name, func(t *testing.T) {
			pr := newProbe(nil)
			reg := tools.NewRegistry()
			if parallel {
				reg.Register(&parallelProbe{name: "Read", p: pr})
			} else {
				reg.Register(&seqProbe{name: "Read", p: pr})
			}
			reg.SetPostHook(set, "s1", "", nil)
			calls := []ToolCall{pcall("a", "Read", ""), pcall("b", "Read", ""), pcall("c", "Read", "")}
			prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
			l := newLoop(t, prov, reg, WithGate(approval.NewGate(approval.DenyAll)))
			res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			msgs := toolMessages(res.Messages)
			if len(msgs) != 3 {
				t.Fatalf("results = %+v", msgs)
			}
			for i, id := range []string{"a", "b", "c"} {
				if msgs[i].IsError || !strings.Contains(msgs[i].Content, "saw-"+id) || strings.Count(msgs[i].Content, "saw-") != 1 {
					t.Fatalf("%s: %q", id, msgs[i].Content)
				}
			}
		})
	}
}

func TestPostHookAfterApprovalOnly(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	set := nativeHooks(t, `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","name":"after",
		"command":"touch `+mark+`; echo from-post >&2; exit 2"}]}]}}`)
	for _, c := range []struct {
		decision approval.Decision
		runs     bool
	}{{approval.DecisionDeny, false}, {approval.DecisionOnce, true}} {
		reg := tools.NewRegistry()
		reg.Register(&seqProbe{name: "Bash", p: newProbe(nil)})
		reg.SetPostHook(set, "s1", "", nil)
		l := newLoop(t, &scriptedProvider{}, reg, WithGate(approval.NewGate(approval.DenyAll)))
		res, err := l.Resume(context.Background(), ResumeRequest{
			RunRequest: RunRequest{SessionID: "s1"}, Call: pcall("a", "Bash", ""), Decision: c.decision,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		msgs := toolMessages(res.Messages)
		_, statErr := os.Stat(mark)
		if len(msgs) != 1 || (statErr == nil) != c.runs || strings.Contains(msgs[0].Content, "from-post") != c.runs {
			t.Fatalf("%s: %+v mark=%v", c.decision, msgs, statErr)
		}
	}
}
