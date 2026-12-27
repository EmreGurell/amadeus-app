package tools

import "strings"

// Native tool names, as the model and the MCP bridge see them (H1.2).
//
// They follow Claude Code's PascalCase convention so a model trained on that
// tool vocabulary recognizes ours without a translation step. This file is
// the single source: every non-test reference to a tool name goes through one
// of these constants, so a rename is a one-line change here.
const (
	ToolBash = "Bash"
	ToolRead = "Read"
	// H2.9a. A new name: there is no legacy spelling to map.
	ToolReadMediaFile = "ReadMediaFile"
	ToolWrite         = "Write"
	ToolEdit          = "Edit"
	ToolGlob          = "Glob"
	ToolGrep          = "Grep"
	ToolWebFetch      = "WebFetch"
	ToolInviteAgent   = "InviteAgent"
	ToolSendMessage   = "SendMessage"
	ToolLeaveRoom     = "LeaveRoom"
	ToolCloseRoom     = "CloseRoom"
	ToolRoomStatus    = "RoomStatus"
	// H6.1a a sub-agent's structured result: WaitAgent is the inviting side
	// (waits for it), ReturnResult the invited side (hands it over, only when
	// the invite carried a result_schema). New names.
	ToolWaitAgent    = "WaitAgent"
	ToolReturnResult = "ReturnResult"
	// H6.1b+c the inviting side's lifecycle tools. New names; "ListAgents" is
	// also a Claude Code built-in, which the bridge keeps denied by its bare
	// name (mcpserver): Amadeus's tool is mcp__amadeus__ListAgents there.
	ToolListAgents     = "ListAgents"
	ToolInterruptAgent = "InterruptAgent"
	ToolCloseAgent     = "CloseAgent"
	ToolResumeAgent    = "ResumeAgent"
	ToolMemory         = "Memory"
	ToolRecall         = "Recall"
	ToolMemorySearch   = "MemorySearch"
	ToolMemoryRead     = "MemoryRead"
	// H4.4c writes the person's notes (notes.go), the main chat only. New name.
	ToolMemoryWrite          = "MemoryWrite"
	ToolProjectSourcesSearch = "ProjectSourcesSearch"
	ToolProjectSourcesRead   = "ProjectSourcesRead"
	ToolTodoWrite            = "TodoWrite"
	ToolCodeGraph            = "CodeGraph"
	ToolAppSessionCurrent    = "AppSessionCurrent"
	ToolAppChatsList         = "AppChatsList"
	ToolAppProjectsList      = "AppProjectsList"
	ToolAppChatMoveToProject = "AppChatMoveToProject"
	// H2.4 background jobs. New names: there is no legacy spelling to map.
	ToolMonitor  = "Monitor"
	ToolTaskStop = "TaskStop"
	// H2.9c progressive skill loading, native sessions only. A new name.
	ToolSkill = "Skill"
	// H2.9b asking the person a question, interactive sessions only. Claude
	// Code's own name; its built-in is disabled on the bridge.
	ToolAskUserQuestion = "AskUserQuestion"
	// H3.6g presenting a plan for approval, native plan-mode turns only.
	// Claude Code's own name (approval.ToolExitPlanMode): the plan card and
	// the decision endpoint already know it.
	ToolExitPlanMode = "ExitPlanMode"
	// H5.1f the model entering plan mode itself, registered beside
	// ExitPlanMode. Claude Code's own name; its built-in stays denied on the
	// bridge (mcpserver's disallowed list).
	ToolEnterPlanMode = "EnterPlanMode"
	// H7.1a a chat's long-running goal (goal.go), native main chat only:
	// the model proposes one (the person approves it on a card), reads it,
	// reports on it and asks for more budget. New names.
	ToolCreateGoal    = "CreateGoal"
	ToolGetGoal       = "GetGoal"
	ToolUpdateGoal    = "UpdateGoal"
	ToolSetGoalBudget = "SetGoalBudget"
	// H7.2a the user's scheduled automations, read-only (cron.go), main chat
	// only. Claude Code's own CronList stays denied on the bridge
	// (mcpserver's disallowed list); ours is mcp__amadeus__CronList.
	ToolCronList = "CronList"
	// H7.2b the two that write: CronCreate sets up a scheduled automation
	// after the person's card, CronDelete removes one the chat itself set up.
	// Claude Code's own CronCreate and CronDelete stay denied on the bridge.
	ToolCronCreate = "CronCreate"
	ToolCronDelete = "CronDelete"
	// H7.2c: wake this same chat later with a note to itself, after the
	// person's card (the first of a chain). Claude Code's own ScheduleWakeup
	// stays denied on the bridge; ours is mcp__amadeus__ScheduleWakeup.
	ToolScheduleWakeup = "ScheduleWakeup"
	// H8.2-4: the model suggests an installable plugin; the person's card
	// decides and the install itself is the app's. Main chat only, behind
	// -plugin-request (off by default). Claude Code has no tool of this name.
	ToolRequestPluginInstall = "RequestPluginInstall"
	// H8.2-5b: reads the plugin lists the person registered, so the model can
	// suggest an entry instead of guessing an address. Read-only; registered
	// exactly where RequestPluginInstall is.
	ToolListAvailablePluginsToInstall = "ListAvailablePluginsToInstall"
	// H2.9f the task list (task.go), Claude Code's own names: registered
	// instead of TodoWrite in the native main chat when the gateway runs with
	// -task-tools. Not TaskStop's family: that one stops background jobs.
	// Claude Code's own TaskCreate/TaskGet/TaskList/TaskUpdate stay denied on
	// the bridge (mcpserver's disallowed list).
	ToolTaskCreate = "TaskCreate"
	ToolTaskGet    = "TaskGet"
	ToolTaskList   = "TaskList"
	ToolTaskUpdate = "TaskUpdate"
	// H2.9d deferred external MCP tools (toolsearch.go), native main chat
	// only, and only when its external tools are deferred: ToolSearch finds
	// them and hands their schemas over, CallTool calls one. Claude Code's own
	// ToolSearch stays denied on the bridge (mcpserver's disallowed list); the
	// bridge has neither tool.
	ToolToolSearch = "ToolSearch"
	ToolCallTool   = "CallTool"
	// H7.3a a short notice to the person that does not end the turn
	// (notify.go), the gateway's main chat only (native and bridge). Kimi
	// Code's name for the same tool; Claude Code's own PushNotification stays
	// denied on the bridge (mcpserver's disallowed list).
	ToolNotifyUser = "NotifyUser"
	// H8.6 what a review found, as a list drawn under the answer
	// (report_findings.go), the gateway's main chat only (native and bridge).
	// Claude Code's own tool of this name stays denied on the bridge.
	ToolReportFindings = "ReportFindings"
	// H7.3c-1 hands the person finished files in the chat (send_file.go),
	// where NotifyUser is.
	ToolSendFileToUser = "SendFileToUser"
	// H7.3d-1 shows the person a one-file HTML page in the chat (artifact.go),
	// where NotifyUser is. Nothing is published outside their devices; Claude
	// Code's own Artifact, which publishes to the web, is off on the bridge
	// (mcpserver: the empty --tools list, and the deny-list behind it).
	ToolArtifact = "Artifact"
	// H6.3a a project search done by a throwaway sub-agent (explore.go), the
	// main chat only and only when the gateway runs with -explore. A new name.
	// Claude Code's Explore is a sub-agent type behind its own Agent tool, which
	// the bridge's empty --tools list already removes.
	ToolExplore = "Explore"
	// H7.4a a short program that calls the read tools itself (workflow.go),
	// the main chat only and only when the gateway runs with -workflow. Claude
	// Code's own Workflow stays denied on the bridge (mcpserver's disallowed
	// list); ours is mcp__amadeus__Workflow.
	ToolWorkflow = "Workflow"
	// H8.4a asks a language server (gopls, typescript-language-server) for a
	// definition, the uses of a name or a file's type errors (lsp.go), the main
	// chat only and only when the gateway runs with -lsp. Claude Code's own LSP
	// stays off on the bridge (mcpserver); ours is mcp__amadeus__LSP.
	ToolLSP = "LSP"
	// H9.1a opens web pages in a caged headless Chromium and reads them
	// (browser.go), the main chat only and only when the gateway runs with
	// -browser. A new name; it looks and does nothing else.
	ToolBrowser = "Browser"
	// H9.1b presses, fills and sends on that page (browser_act.go), beside it.
	ToolBrowserAct = "BrowserAct"
	// H9.1g looks at one window of an app of the person's Mac, and presses and
	// writes in it (computer.go), the main chat of a bot the person chose and only
	// when the gateway runs with -computer. New names; Claude Code's own computer
	// use never reaches the bridge.
	ToolComputer    = "Computer"
	ToolComputerAct = "ComputerAct"
)

// BridgeToolPrefix is how Claude Code addresses a tool served by the Amadeus
// MCP bridge (mcp__<server>__<tool>; the server is registered as "amadeus").
const BridgeToolPrefix = "mcp__amadeus__"

// legacyToolNames maps every pre-H1.2 snake_case name to its current name.
//
// Data on disk (persistent approvals, pending sessions, session logs,
// receipts, skill policies, pre-approval lists) still carries these names and
// is never rewritten; readers canonicalize through CanonicalToolName instead.
// Entries must never be removed: an old approval would silently stop matching.
var legacyToolNames = map[string]string{
	"bash":                     ToolBash,
	"read_file":                ToolRead,
	"write_file":               ToolWrite,
	"edit_file":                ToolEdit,
	"glob":                     ToolGlob,
	"grep":                     ToolGrep,
	"web_fetch":                ToolWebFetch,
	"invite_agent":             ToolInviteAgent,
	"post_to_room":             ToolSendMessage,
	"leave_room":               ToolLeaveRoom,
	"close_room":               ToolCloseRoom,
	"room_status":              ToolRoomStatus,
	"memory":                   ToolMemory,
	"recall":                   ToolRecall,
	"vault_search":             ToolMemorySearch,
	"vault_read":               ToolMemoryRead,
	"project_sources_search":   ToolProjectSourcesSearch,
	"project_sources_read":     ToolProjectSourcesRead,
	"todo_write":               ToolTodoWrite,
	"query_code_graph":         ToolCodeGraph,
	"app_session_current":      ToolAppSessionCurrent,
	"app_chats_list":           ToolAppChatsList,
	"app_projects_list":        ToolAppProjectsList,
	"app_chat_move_to_project": ToolAppChatMoveToProject,
}

// currentToLegacy is legacyToolNames inverted; the mapping is one-to-one.
var currentToLegacy = func() map[string]string {
	out := make(map[string]string, len(legacyToolNames))
	for legacy, current := range legacyToolNames {
		out[current] = legacy
	}
	return out
}()

// CanonicalToolName returns the current name for name. A legacy name becomes
// its current name, an mcp__amadeus__-prefixed legacy name keeps the prefix
// with the tool part renamed, and anything else - a current name, an external
// MCP alias, an unknown string - comes back unchanged.
func CanonicalToolName(name string) string {
	if current, ok := legacyToolNames[name]; ok {
		return current
	}
	if rest, ok := strings.CutPrefix(name, BridgeToolPrefix); ok {
		if current, ok := legacyToolNames[rest]; ok {
			return BridgeToolPrefix + current
		}
	}
	return name
}

// LegacyToolName returns the pre-H1.2 name of a current tool name, or ""
// when name has none (it is already legacy, external or unknown). Used where
// stored data is looked up by exact key and both spellings must match.
func LegacyToolName(name string) string {
	return currentToLegacy[name]
}

// SameTool reports whether a and b name the same tool once both are
// canonicalized, so a legacy name on disk matches the current one.
func SameTool(a, b string) bool {
	return CanonicalToolName(a) == CanonicalToolName(b)
}

// CanonicalSignature canonicalizes the tool part of an approval signature
// ("bash:go test" -> "Bash:go test", "write_file:dir/*" -> "Write:dir/*").
// Signatures whose prefix is not a tool name (fsroot:..., external MCP
// policy keys) come back unchanged.
func CanonicalSignature(signature string) string {
	tool, rest, ok := strings.Cut(signature, ":")
	if !ok {
		return signature
	}
	if current := CanonicalToolName(tool); current != tool {
		return current + ":" + rest
	}
	return signature
}

// LegacySignature returns signature with its tool part spelled the pre-H1.2
// way, or "" when the tool part has no legacy spelling.
func LegacySignature(signature string) string {
	tool, rest, ok := strings.Cut(signature, ":")
	if !ok {
		return ""
	}
	if legacy := LegacyToolName(CanonicalToolName(tool)); legacy != "" {
		return legacy + ":" + rest
	}
	return ""
}

// IsBashSignature reports whether signature is a shell-command grant, in
// either spelling ("Bash:go test" or the legacy "bash:go test").
func IsBashSignature(signature string) bool {
	return strings.HasPrefix(CanonicalSignature(signature), ToolBash+":")
}

// BashSignature renders a shell-command approval signature.
func BashSignature(command string) string { return ToolBash + ":" + command }
