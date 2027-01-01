// Package workflow runs a model-written JavaScript program (H7.4a) in a
// throwaway child process of the gateway. The child holds nothing but the
// interpreter: every tool call it makes is a message to the parent, which
// decides what runs. Parent and child speak one JSON message per line over the
// child's stdin and stdout.
package workflow

import "encoding/json"

// Command is the gateway's hidden sub-command that runs the child.
const Command = "workflow-run"

// Message kinds.
const (
	msgRun    = "run"    // parent: the script, the tool names, the memory limit
	msgResult = "result" // parent: the answer to a call
	msgCall   = "call"   // child: run a tool
	msgLog    = "log"    // child: one log line
	msgDone   = "done"   // child: the script ended
)

type message struct {
	T        string          `json:"t"`
	ID       int             `json:"id,omitempty"`
	Tool     string          `json:"tool,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
	OK       bool            `json:"ok,omitempty"`
	Text     string          `json:"text,omitempty"`
	Script   string          `json:"script,omitempty"`
	Tools    []string        `json:"tools,omitempty"`
	MemLimit uint64          `json:"mem_limit,omitempty"`
	Status   string          `json:"status,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Note     string          `json:"note,omitempty"`
}

// Outcome statuses.
const (
	StatusOK        = "ok"
	StatusError     = "error"
	StatusTimeout   = "timeout"
	StatusLimit     = "limit"
	StatusCancelled = "cancelled"
)

// ExploreCall is the tool name a call carries when the script called explore()
// (H7.4b); no tool of the script's `tools` object has it.
const ExploreCall = "explore"

// AgentCall is the same for agent() (H7.4c), a helper bot's job.
const AgentCall = "agent"

const (
	// agentParallel is how many agent() calls run at once, in slots of their own.
	agentParallel = 4
	// exploreParallel is how many explore() calls run at once, in slots of their
	// own: one waiting for a search does not hold a tool call's slot.
	exploreParallel = 3
	// exitMemory is the child's exit code when it passed its memory limit.
	exitMemory = 3
	// maxArgsBytes and maxResultBytes bound what the child sends: a call's
	// arguments, and the script's return value.
	maxArgsBytes   = 256 << 10
	maxResultBytes = 256 << 10
	// maxLineBytes bounds one line the parent reads from the child.
	maxLineBytes = 4 << 20

	maxLogLines = 200
	maxLogBytes = 16 << 10
)
