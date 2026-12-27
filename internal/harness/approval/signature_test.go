package approval

import (
	"encoding/json"
	"testing"

	"amadeus/internal/harness/tools"
)

func call(t *testing.T, name string, args map[string]any) tools.Call {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tools.Call{Name: name, Input: input}
}

func TestReadOnlyToolsNeverAsk(t *testing.T) {
	for _, name := range []string{"Read", "grep", "glob", "WebFetch", "TodoWrite", "recall", "ProjectSourcesSearch", "ProjectSourcesRead", "CodeGraph"} {
		req := Classify(call(t, name, map[string]any{"path": "x", "pattern": "y", "query": "z", "url": "https://x"}))
		if req.NeedsApproval() {
			t.Fatalf("%s asks for approval; reading must stay free or the gate is unusable", name)
		}
	}
}

// The Task tools (H2.9f) only change the session's own task list, like
// TodoWrite: no card in any mode, an audit line as auto.
func TestTaskToolsNeverAsk(t *testing.T) {
	for _, name := range []string{tools.ToolTaskCreate, tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate} {
		req := Classify(call(t, name, map[string]any{"subject": "x", "description": "", "taskId": "1", "status": "deleted"}))
		if req.NeedsApproval() || req.Risk != RiskNone {
			t.Fatalf("%s classified %+v; the task list must not ask", name, req)
		}
	}
}

// The Skill tool (H2.9c) only hands the agent one of its own skill bodies:
// it must never put a card in front of the user, in any approval mode.
func TestSkillToolNeverAsks(t *testing.T) {
	req := Classify(call(t, tools.ToolSkill, map[string]any{"skill": "code-review", "args": "x"}))
	if req.NeedsApproval() || req.Risk != RiskNone {
		t.Fatalf("Skill classified %+v; loading a skill must not ask", req)
	}
}

func TestWritingToolsAlwaysAsk(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		risk Risk
	}{
		{"Write", map[string]any{"path": "a/b.go", "content": "x"}, RiskWrite},
		{"Edit", map[string]any{"path": "a/b.go", "old_string": "x", "new_string": "y"}, RiskWrite},
		{"bash", map[string]any{"command": "go test ./..."}, RiskExec},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := Classify(call(t, tc.name, tc.args))
			if !req.NeedsApproval() {
				t.Fatalf("%s does not ask for approval", tc.name)
			}
			if req.Risk != tc.risk {
				t.Fatalf("Risk = %q, want %q", req.Risk, tc.risk)
			}
		})
	}
}

// TestBashSignatureIgnoresArguments is what makes an approval reusable:
// approving `go test` once has to cover every package tested afterwards, or
// the user is asked the same question forever.
func TestBashSignatureIgnoresArguments(t *testing.T) {
	cases := []struct {
		command string
		want    string
	}{
		{"go test ./...", "Bash:go test"},
		{"go test ./internal/harness/... -run TestX -v", "Bash:go test"},
		{"git commit -m 'uzun bir mesaj'", "Bash:git commit"},
		{"npm run build", "Bash:npm run"},
		{"ls -la", "Bash:ls"},
		{"cat notes.md", "Bash:cat"},
		{"echo merhaba", "Bash:echo merhaba"},
		{"CGO_ENABLED=0 go build ./...", "Bash:go build"},
		{"./scripts/deploy.sh", "Bash:./scripts/deploy.sh"},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			req := Classify(call(t, "bash", map[string]any{"command": tc.command}))
			if len(req.Signatures) != 1 || req.Signatures[0] != tc.want {
				t.Fatalf("Signatures = %v, want [%s]", req.Signatures, tc.want)
			}
		})
	}
}

// TestBashMultiSegmentProducesOneSignaturePerCommand: every piece needs its own
// permission, so a previously-approved prefix cannot carry an unapproved
// command along with it.
func TestBashMultiSegmentProducesOneSignaturePerCommand(t *testing.T) {
	req := Classify(call(t, "bash", map[string]any{"command": "go test ./... && git commit -am wip"}))

	want := []string{"Bash:go test", "Bash:git commit"}
	if len(req.Signatures) != len(want) {
		t.Fatalf("Signatures = %v, want %v", req.Signatures, want)
	}
	for i := range want {
		if req.Signatures[i] != want[i] {
			t.Fatalf("Signatures[%d] = %q, want %q", i, req.Signatures[i], want[i])
		}
	}
}

func TestFileSignatureIsDirectoryScoped(t *testing.T) {
	cases := []struct {
		tool, path, want string
	}{
		{"Edit", "internal/router/router.go", "Edit:internal/router/*"},
		{"Edit", "internal/router/stream_route.go", "Edit:internal/router/*"},
		{"Write", "docs/notes.md", "Write:docs/*"},
		{"Write", "README.md", "Write:*"},
		{"Write", "./TASKS.md", "Write:*"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			req := Classify(call(t, tc.tool, map[string]any{"path": tc.path, "content": "x", "old_string": "a", "new_string": "b"}))
			if len(req.Signatures) != 1 || req.Signatures[0] != tc.want {
				t.Fatalf("Signatures = %v, want [%s]", req.Signatures, tc.want)
			}
		})
	}
}

// TestFileSignatureDoesNotCoverSubdirectories: a decision has to be narrow
// enough to mean something. Approving edits in internal/router/ must not
// silently cover internal/router/deep/.
func TestFileSignatureDoesNotCoverSubdirectories(t *testing.T) {
	shallow := Classify(call(t, "Edit", map[string]any{"path": "internal/router/a.go", "old_string": "x", "new_string": "y"}))
	deep := Classify(call(t, "Edit", map[string]any{"path": "internal/router/deep/b.go", "old_string": "x", "new_string": "y"}))

	if shallow.Signatures[0] == deep.Signatures[0] {
		t.Fatalf("both resolved to %q; a subdirectory must need its own approval", shallow.Signatures[0])
	}
}

func TestMemoryReadIsFreeWriteIsNot(t *testing.T) {
	read := Classify(call(t, "memory", map[string]any{"action": "read", "file": "MEMORY"}))
	if read.NeedsApproval() {
		t.Fatal("reading memory asks for approval")
	}

	write := Classify(call(t, "memory", map[string]any{"action": "write", "file": "MEMORY", "content": "x"}))
	if !write.NeedsApproval() {
		t.Fatal("writing memory does not ask for approval")
	}
	// H4.1b: the layer is in the signature; with no scope and no session view
	// (Classify) the write goes to the shared layer.
	if want := "Memory:write:shared:MEMORY"; write.Signatures[0] != want {
		t.Fatalf("Signatures = %v, want [%s]", write.Signatures, want)
	}
}

// TestBlockedCallIsClassifiedBeforeSignatures: a blocked command must never
// produce a signature, because a signature is something that could be stored
// in the allowlist - and nothing on the blocklist may ever become allowable.
func TestBlockedCallIsClassifiedBeforeSignatures(t *testing.T) {
	req := Classify(call(t, "bash", map[string]any{"command": "rm -rf /"}))

	if req.Risk != RiskBlocked {
		t.Fatalf("Risk = %q, want %q", req.Risk, RiskBlocked)
	}
	if len(req.Signatures) != 0 {
		t.Fatalf("Signatures = %v, want none for a blocked call", req.Signatures)
	}
	if req.Reason == "" {
		t.Fatal("a blocked call must carry a reason the user can read")
	}
}

// TestUnknownToolAsks: a tool added later without a rule here should interrupt
// rather than slip through. One extra question is cheap; a silent write is not.
func TestUnknownToolAsks(t *testing.T) {
	req := Classify(call(t, "deploy_to_prod", map[string]any{"env": "production"}))

	if !req.NeedsApproval() {
		t.Fatal("an unrecognized tool did not ask for approval")
	}
	if len(req.Signatures) != 1 || req.Signatures[0] != "deploy_to_prod:*" {
		t.Fatalf("Signatures = %v", req.Signatures)
	}
}

func TestSummaryCarriesWhatTheUserNeedsToSee(t *testing.T) {
	bash := Classify(call(t, "bash", map[string]any{"command": "rm -rf node_modules"}))
	if bash.Summary != "rm -rf node_modules" {
		t.Fatalf("Summary = %q, want the full command", bash.Summary)
	}

	edit := Classify(call(t, "Edit", map[string]any{"path": "internal/router/router.go", "old_string": "a", "new_string": "b"}))
	if edit.Summary != "internal/router/router.go" {
		t.Fatalf("Summary = %q, want the path", edit.Summary)
	}
}
