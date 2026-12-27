package tools

import "encoding/json"

// Tier is what a tool call may change (H5.1d): read changes nothing outside
// the session, write changes files or stored state, exec runs a program or
// starts work elsewhere. Plan mode lets only read through; the tier is used
// nowhere else yet (the approval modes, cards and signatures do not read it).
type Tier string

const (
	TierRead  Tier = "read"
	TierWrite Tier = "write"
	TierExec  Tier = "exec"
)

// TieredTool is implemented by a tool that is not read-only and says which of
// write or exec it is. A read-only tool says so with ReadOnlyTool instead (the
// one source of read, also behind the MCP readOnlyHint), so the two cannot
// disagree.
type TieredTool interface {
	Tier() Tier
}

// TierOf is the tier of every call of t, decided from the tool alone: read
// for a read-only tool (IsReadOnly), the declared write or exec of a
// TieredTool, and exec for everything else - a tool that declares nothing, an
// unknown or external tool, a nil one, and a declared tier that is not write
// or exec. A tool whose tier depends on its input (Bash) declares the widest
// tier here; approval.CallTier narrows one call of it.
func TierOf(t Tool) Tier {
	if t == nil {
		return TierExec
	}
	if IsReadOnly(t) {
		return TierRead
	}
	if tt, ok := t.(TieredTool); ok {
		switch tier := tt.Tier(); tier {
		case TierWrite, TierExec:
			return tier
		}
	}
	return TierExec
}

// ShellInput is the part of a shell tool's input that decides what it runs.
type ShellInput struct {
	Command    string
	Workdir    string
	Background bool
}

// ShellTool is implemented by the tool that runs a shell command (Bash), so
// a caller can read the command it is about to run without knowing the tool's
// type or trusting its name.
type ShellTool interface {
	ShellInput(input json.RawMessage) (ShellInput, bool)
}

// ShellCallInput is the shell input of a call of t, ok false when t is not a
// shell tool or the input does not decode.
func ShellCallInput(t Tool, input json.RawMessage) (ShellInput, bool) {
	st, ok := t.(ShellTool)
	if !ok {
		return ShellInput{}, false
	}
	return st.ShellInput(input)
}

// Tier implements TieredTool: Bash runs programs; one call of it may be read
// (approval.CallTier).
func (t *bashTool) Tier() Tier { return TierExec }

// ShellInput implements ShellTool with the fields Execute reads.
func (t *bashTool) ShellInput(input json.RawMessage) (ShellInput, bool) {
	var in struct {
		Command         string `json:"command"`
		Workdir         string `json:"workdir"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return ShellInput{}, false
	}
	return ShellInput{Command: in.Command, Workdir: in.Workdir, Background: in.RunInBackground}, true
}

// Tier implements TieredTool.
func (t *writeFileTool) Tier() Tier { return TierWrite }

// Tier implements TieredTool.
func (t *editFileTool) Tier() Tier { return TierWrite }

// Tier implements TieredTool: its read action is a read, but a call may write
// MEMORY.md / USER.md.
func (t *memoryTool) Tier() Tier { return TierWrite }

// Tier implements TieredTool: the app's own state (the chat's project).
func (t *appChatMoveTool) Tier() Tier { return TierWrite }
