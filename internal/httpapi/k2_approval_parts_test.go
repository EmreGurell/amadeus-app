package httpapi

// K2: the approval_request event of a chain carries each part's state
// (parts) and, when "always" is not offered, why
// (always_unavailable_reason); its summary line says the same in words. A
// single command's event is exactly what it was.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

func k2Asked(t *testing.T, command string, granted ...string) approval.Request {
	t.Helper()
	list, err := approval.LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range granted {
		if err := list.Grant("", s, s); err != nil {
			t.Fatal(err)
		}
	}
	var got []approval.Request
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		got = append(got, req)
		return approval.DecisionDeny, nil
	}), approval.WithApprovalMode(agents.ApprovalModeAsk), approval.WithWorkdir(t.TempDir()), approval.WithAllowlist(list))
	input, _ := json.Marshal(map[string]string{"command": command})
	gate.Evaluate(context.Background(), "s", "ap-1", tools.Call{Name: "Bash", Input: input})
	if len(got) != 1 {
		t.Fatalf("%s: %d cards", command, len(got))
	}
	return got[0]
}

func eventJSON(t *testing.T, req approval.Request) map[string]any {
	t.Helper()
	raw, err := json.Marshal(approvalEvent(req))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestK2ApprovalEventCarriesParts(t *testing.T) {
	ev := eventJSON(t, k2Asked(t, "ls && rm -rf x", "Bash:ls"))
	parts, _ := ev["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("parts = %v", ev["parts"])
	}
	first, second := parts[0].(map[string]any), parts[1].(map[string]any)
	if first["command"] != "ls" || first["status"] != "allowed" || first["reason"] != nil {
		t.Fatalf("part 1 = %v", first)
	}
	if second["command"] != "rm -rf x" || second["status"] != "once_only" || !strings.Contains(second["reason"].(string), "silme") {
		t.Fatalf("part 2 = %v", second)
	}
	if ev["once_only"] != true || !strings.Contains(ev["always_unavailable_reason"].(string), "rm -rf x") {
		t.Fatalf("event = %v", ev)
	}
	summary := ev["summary"].(string)
	if !strings.HasPrefix(summary, "ls && rm -rf x") || !strings.Contains(summary, "ls: izinli · rm -rf x: yalnız bu sefer (silme komutu kalıcı izin almaz)") {
		t.Fatalf("summary = %q", summary)
	}

	ev = eventJSON(t, k2Asked(t, "ls && npm test", "Bash:ls"))
	if ev["once_only"] != false || ev["always_unavailable_reason"] != nil {
		t.Fatalf("ls && npm test: %v", ev)
	}
	if parts := ev["parts"].([]any); parts[1].(map[string]any)["status"] != "needs_approval" {
		t.Fatalf("ls && npm test parts: %v", parts)
	}
}

func TestK2SingleCommandEventUnchanged(t *testing.T) {
	for _, command := range []string{"npm test", "rm -rf x"} {
		ev := eventJSON(t, k2Asked(t, command))
		if _, ok := ev["parts"]; ok {
			t.Fatalf("%s: parts present: %v", command, ev)
		}
		if _, ok := ev["always_unavailable_reason"]; ok {
			t.Fatalf("%s: always_unavailable_reason present: %v", command, ev)
		}
		if ev["summary"] != command {
			t.Fatalf("%s: summary = %v", command, ev["summary"])
		}
	}
}
