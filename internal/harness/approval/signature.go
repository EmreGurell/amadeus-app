package approval

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
	"amadeus/internal/redact"
)

// Risk classifies why a call needs approval, so the prompt can say what kind
// of thing is about to happen rather than just naming the tool.
type Risk string

const (
	// RiskNone - a read-only tool; no approval needed.
	RiskNone     Risk = ""
	RiskPathRead Risk = "fs_read"
	// RiskWrite - the call modifies the filesystem or durable memory.
	RiskWrite Risk = "write"
	// RiskExec - the call runs an arbitrary command.
	RiskExec Risk = "exec"
	// RiskBlocked - the call hits the blocklist and cannot be approved at all.
	RiskBlocked Risk = "blocked"
	// RiskExternal - an external MCP tool call whose policy effect is
	// neither a clean write nor an arbitrary-exec (e.g. effect=read with
	// approval=prompt, or effect=unknown) - see
	// internal/mcpapproval.Classifier. Kept distinct from RiskWrite/RiskExec
	// rather than reusing one of them, since FormatPrompt's wording for
	// those ("Yazma işlemi", "Komut çalıştırılacak") would misdescribe it.
	RiskExternal Risk = "external"
)

// readOnly lists the tools that never ask. Kept as an explicit allowlist
// rather than "everything not in the write list": a tool added later defaults
// to asking, which is the safe direction to be wrong in.
var readOnly = map[string]bool{
	tools.ToolRead:                 true,
	tools.ToolReadMediaFile:        true,
	tools.ToolGrep:                 true,
	tools.ToolGlob:                 true,
	tools.ToolWebFetch:             true,
	tools.ToolTodoWrite:            true,
	tools.ToolRecall:               true,
	tools.ToolProjectSourcesSearch: true,
	tools.ToolProjectSourcesRead:   true,
	tools.ToolCodeGraph:            true,
	tools.ToolRoomStatus:           true,
	// H6.1a: WaitAgent only looks at the caller's own room. ReturnResult writes
	// nothing but the room's own result record, and a card would stall the very
	// turn that is trying to finish; the gateway validates what it is given.
	tools.ToolWaitAgent:    true,
	tools.ToolReturnResult: true,
	// H6.1b+c: ListAgents only looks at the caller's own room. InterruptAgent,
	// CloseAgent and ResumeAgent are deliberately NOT here: like InviteAgent and
	// CloseRoom they change what runs, so they ask (an <Ad>:* card) at the exec
	// tier.
	tools.ToolListAgents: true,
	// H6.3a: Explore only reads the project, through a worker that has no way to
	// write it and can never open a card.
	tools.ToolExplore: true,
	// H7.4a: a script may only call the read tools, each through a gate that
	// never asks.
	tools.ToolWorkflow: true,
	// H8.4a: asks a language server that runs caged with no network; no card.
	tools.ToolLSP: true,
	// H9.1a: opens and reads web pages, as WebFetch does; it cannot click, type
	// or send, holds no login and reaches no private address.
	tools.ToolBrowser: true,
	// H9.1b: not read-only. No card for the call itself: what a press does is
	// known only from the page, so the tool looks first and opens the person's
	// card itself (Gate.ConfirmAs, BrowserRule), in every mode, for all but
	// opening links, searching, showing more and filling fields (a file given to
	// a site or taken from one always asks). Registered only
	// in the main chat.
	tools.ToolBrowserAct: true,
	// H9.1g: the same terms. Looking at an app the person was not asked about, and
	// what a press may do outside its window, open their card (ComputerRule).
	tools.ToolComputer:    true,
	tools.ToolComputerAct: true,
	// H2.9c: loads one of the agent's own skill bodies; reads only.
	tools.ToolSkill: true,
	// H2.9b: asking changes nothing, and the question is its own card; an
	// approval card on top of it would ask permission to ask.
	tools.ToolAskUserQuestion: true,
	// H2.9f: the Task tools change only the session's own task list, as
	// TodoWrite does; a card for ticking a step off would only be noise.
	tools.ToolTaskCreate: true,
	tools.ToolTaskGet:    true,
	tools.ToolTaskList:   true,
	tools.ToolTaskUpdate: true,
	// H2.9d: searching the session's deferred external tools reads only.
	// CallTool is deliberately NOT here: the loop resolves it to its target
	// before the gate, and a path that skipped that asks like an unknown tool.
	tools.ToolToolSearch: true,
	// H7.3a: a short notice to the person. Registered only in the main chat,
	// where it must reach them from an unattended turn too (a goal turn, an
	// automatic resume) - a card there would stop the very turn it is for. Its
	// text is masked and its count bounded by the tool itself.
	tools.ToolNotifyUser: true,
	// H8.6: shows a list in the chat and keeps nothing, as TodoWrite.
	tools.ToolReportFindings: true,
	// H7.3c-1: files handed to the person in the chat. Registered only in the
	// main chat; the tool reads nothing Read would not, asks the gate about
	// each path (Gate.ReadRules) and opens the person's card itself where one
	// is needed (Gate.ConfirmAs), as the goal tools do: only it knows the
	// sizes the card shows and that the call is within its bounds.
	tools.ToolSendFileToUser: true,
	// H7.3d-1: a page shown to the person in the chat, under the same terms.
	// One the model wrote in the call changes nothing on disk; a file's goes
	// through SendFileToUser's checks, and the tool opens the card itself.
	tools.ToolArtifact: true,
	// ExitPlanMode (H3.6g) is deliberately NOT here: it is registered only on
	// a native plan-mode turn, and only that turn's Gate lets it through
	// without a card (WithPlanTool). Everywhere else it is an unknown tool
	// and asks like one.
	// H2.4 background jobs. Monitor only reads. TaskStop is not read-only -
	// it signals processes - but only processes this session's own Bash
	// started, each of which already passed the gate as a Bash call; stopping
	// work the user approved is never more than that approval allowed, and a
	// card for it would only stand between the user and stopping a runaway
	// server. Being here means: no card in any mode, an audit line as auto.
	tools.ToolMonitor:  true,
	tools.ToolTaskStop: true,
	// App-control reads (D11). The write tool is NOT here.
	tools.ToolAppSessionCurrent: true,
	tools.ToolAppChatsList:      true,
	tools.ToolAppProjectsList:   true,
	// H7.2a: the user's automations, read-only; names only, never a prompt.
	tools.ToolCronList: true,
	// H8.2-5b: the saved plugin lists, read-only; no list is fetched or refreshed.
	tools.ToolListAvailablePluginsToInstall: true,
}

// Request describes one call awaiting a decision.
//
// It is serialized onto the wire (the approval_request stream event, the
// pending-session file on disk) as well as shown in a terminal prompt, so
// every field carries a json tag. Classify fills the descriptive fields; the
// Gate fills ID and SessionID at the moment it actually asks.
type Request struct {
	// External keeps MCP write/execute policies from inheriting native file
	// and shell automation. It is runtime metadata, never a wire field.
	External bool `json:"-"`
	// gate binds a live waiter to its originating turn, even if a new turn replaces the registry entry.
	gate *Gate
	// toolCallID is the id of the tool call that asked (on the bridge the
	// CLI's tool_use id), kept off the wire: Broker.WithdrawCall finds the
	// waiter by it when the CLI reports that call finished without us.
	toolCallID string
	// client is the MCP client's own naming of that call, off the wire for the
	// same reason (Broker.WithdrawClientCall). Set by Broker.Ask.
	client ClientCall
	// expiry is the end of this card's wait, nil when it has none (the gate's,
	// AskExpiry); expired, on the request its withdrawal carries, that it came.
	expiry  *AskExpiry
	expired bool
	// envReads are the environment files (resolved) this call reads that ask
	// (K4, row project-env): once the card is approved the gate does not ask
	// about them again in this turn. Off the wire: a card answered after a
	// restart remembers nothing, and the next read asks.
	envReads []string
	// ID identifies this one attempt at asking. It is what a decision is
	// addressed to (POST /v1/harness/approvals/{id}), so it is per-attempt and
	// not derived from the call: the same command asked twice is two
	// decisions.
	ID string `json:"id,omitempty"`
	// SessionID is the harness session that is blocked on this request. The
	// broker uses it to find the live stream to notify, and the pending store
	// uses it to name the file the session is resumed from.
	SessionID string `json:"session_id,omitempty"`
	Tool      string `json:"tool"`
	// Via is the proxy the model called Tool through (H2.9d: CallTool for a
	// deferred external tool, tools.Call.Via); empty for a direct call. Tool,
	// Signatures and every decision are the target's; Via is only said, on the
	// card and in the audit line.
	Via string `json:"via,omitempty"`
	// Signatures are the approval keys this call needs. bash produces one per
	// command segment; every other tool produces exactly one. A session or
	// always decision matches on these, so ALL of them must be permitted for
	// the call to proceed without asking.
	Signatures []string `json:"signatures,omitempty"`
	Risk       Risk     `json:"risk,omitempty"`
	// Reason is set when Risk is RiskBlocked.
	Reason string `json:"reason,omitempty"`
	// Summary is the human-readable line shown in the prompt.
	Summary string `json:"summary,omitempty"`
	// Input is the tool input, so a decision card can show the whole call
	// rather than just its summary line. For show only: what the tool shows of
	// it where it does not show it as written (tools.ShownCallInput, H7.3d-1
	// fix 1). The card's event, the journal and the waiting list carry it;
	// rules, signatures and protected paths read the call itself.
	//
	// Deliberately not serialized: the one place a Request is written to disk
	// is the pending-session file, which already stores the call verbatim
	// under pending_tool_call. Two copies of the same bytes in a file a human
	// reads to decide what an agent may do is worse than none.
	Input json.RawMessage `json:"-"`
	// CallID is the provider's own id for the tool call that raised this
	// request (Claude's tool_use id), so a card can be matched to the call the
	// transcript already shows. Empty where the request does not come from one.
	CallID string `json:"call_id,omitempty"`
	// Command and CommandWorkdir are set only for a Bash call that names a
	// workdir (H2.3a) or runs in the background (H2.4, Command alone). Its
	// Summary then shows the directory or the mark too, so the gate
	// can no longer read the command back out of Summary; these keep it
	// exact, including in a pending-session file a restart resumes from. A
	// Bash call without workdir leaves both empty and its Summary is the
	// command, byte for byte as before (see bashCommand).
	Command        string `json:"command,omitempty"`
	CommandWorkdir string `json:"command_workdir,omitempty"`
	// Rule is the id of the permission rule that decided this call (H5.1c):
	// an ask rule raised this card - which makes it once-only in every mode
	// and leaves Summary prefixed with the rule's reason - or a deny rule
	// refused it. Kept in the pending-session file, so a card answered after
	// a restart is still once-only.
	Rule string `json:"rule,omitempty"`
	// AskSignatures are, for a Bash chain, the signatures its card asks for
	// (K2: every part but the allowed ones), pinned when the card is prepared
	// (Gate.pinParts). A session or always answer grants these alone and
	// reads nothing again, so a permission withdrawn while the card waits is
	// not written back. Kept in the pending-session file for an answer after
	// a restart; absent (a file written before K2's fix) the chain grants all
	// its signatures, as it did then.
	AskSignatures []string `json:"ask_signatures,omitempty"`
	// parts and partsWhy are the chain's card as pinned with AskSignatures
	// (CardParts). Off the wire: the event carries them as its own fields.
	parts    []Part
	partsWhy string
}

// bashCommand is the shell command a Bash request runs. Older requests (and
// every request without a workdir) carry it as Summary.
func bashCommand(req Request) string {
	if req.Command != "" || req.CommandWorkdir != "" {
		return req.Command
	}
	return req.Summary
}

// bashSummary is the approval line for a Bash call: the command itself,
// prefixed with the directory when the call names one, and marked when it
// runs in the background (H2.4). Built from command, workdir and the flag
// only - never from description, which is the model's own label and could
// say "list files" over an `rm -rf`. The directory is quoted so a crafted
// workdir cannot pass off part of itself as the command.
func bashSummary(command, workdir string, background bool) string {
	prefix := ""
	if workdir != "" {
		prefix = "[dizin: " + strconv.Quote(workdir) + "] "
	}
	if background {
		prefix += bashBackgroundMark
	}
	return prefix + command
}

// bashBackgroundMark tells the person deciding that the command will keep
// running after the call returns. Same bracket form as the directory.
const bashBackgroundMark = "[arka planda] "

// Classify turns a tool call into an approval Request.
//
// The signature scheme is the contract between the prompt, the persisted
// allowlist and the pre-approval list a night task can carry. It is written
// out in Amadeus#20 and repeated here because the exact shape is what the user
// sees and stores:
//
//   - Bash: the program each command runs plus a subcommand when there is
//     one, one signature per command. `go test ./...` becomes `Bash:go test`;
//     `git commit -m "x"` becomes `Bash:git commit`. Later arguments never
//     enter the signature, so approving `go test` once covers every package
//     you test afterwards. Since H5.1b the words are the parsed argv: known
//     global options are skipped (`git --no-pager log` is `Bash:git log`),
//     transparent wrappers are opened (`timeout 60 go test` is `Bash:go
//     test`) and a plain `bash -c` script is parsed again (planBash).
//   - file tools: `<tool>:<dir>/*`, e.g. `Edit:internal/router/*`. A
//     decision covers other files in that directory but not its subdirectories
//   - narrow enough to be meaningful, wide enough to be usable.
//   - Memory: `Memory:write:<scope>:<FILE>` for every writing action
//     (`Memory:write:agent:MEMORY`); the action does not enter it (H4.1b).
//     A grant stored before the layers (`Memory:write:MEMORY`) matches the
//     shared layer only (memoryLegacySignature).
//
// Signatures stored before H1.2 use the legacy snake_case tool names
// (`bash:go test`); every lookup canonicalizes them (tools.CanonicalSignature).
//
// The call name is canonicalized first (H1.2): a pending session or resumed
// history may still carry a legacy name such as read_file, and it must be
// classified - and produce signatures - exactly like the current name.
//
// Classify knows no session: a Memory write that names no layer is signed
// for the shared view's fallback (the shared layer), and one naming the agent
// or project layer is not asked about (outside the shared view, H4.1c fix 1).
// A Gate classifies with its session's view (WithMemoryView, ClassifyIn).
func Classify(call tools.Call) Request { return ClassifyIn(call, memory.View{}) }

// ClassifyIn is Classify for a session whose memory view is view: a Memory
// write without a scope is signed for the layer the tool will fall back to
// in that view (memory.View.DefaultWriteScope).
func ClassifyIn(call tools.Call, view memory.View) Request {
	call.Name = tools.CanonicalToolName(call.Name)
	req := Request{Tool: call.Name, Input: tools.ShownCallInput(call.Name, call.Input)}

	if readOnly[call.Name] {
		req.Risk = RiskNone
		return req
	}

	switch call.Name {
	case tools.ToolBash:
		// description is deliberately not read: it never reaches Summary or
		// Signatures (bashSummary).
		var in struct {
			Command         string `json:"command"`
			Workdir         string `json:"workdir"`
			RunInBackground bool   `json:"run_in_background"`
		}
		_ = json.Unmarshal(call.Input, &in)
		req.Summary = bashSummary(in.Command, in.Workdir, in.RunInBackground)
		// Whenever Summary is more than the command, the command is kept
		// exact in its own field (bashCommand reads it for RiskyIn).
		if in.Workdir != "" || in.RunInBackground {
			req.Command, req.CommandWorkdir = in.Command, in.Workdir
		}

		if reason, blocked := Blocked(in.Command); blocked {
			req.Risk = RiskBlocked
			req.Reason = reason
			return req
		}
		req.Risk = RiskExec
		for _, sig := range bashSignatures(in.Command) {
			req.Signatures = append(req.Signatures, tools.BashSignature(sig))
		}
		if len(req.Signatures) == 0 {
			req.Signatures = []string{tools.BashSignature("")}
		}

	case tools.ToolWrite, tools.ToolEdit:
		var in struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(call.Input, &in)
		req.Risk = RiskWrite
		req.Signatures = []string{call.Name + ":" + dirPattern(in.Path)}
		req.Summary = in.Path

	case tools.ToolMemory:
		return classifyMemory(req, call, view)

	case tools.ToolMemoryWrite:
		return classifyNoteWrite(req, call)

	case tools.ToolAppChatMoveToProject:
		// Always asks, once only (see OnceOnly / modeAllowsAt). The summary
		// is built from the parsed integers, never from raw input text.
		req.Risk = RiskWrite
		chatID, projectID, _, ok := tools.ParseAppChatMove(call.Input)
		if !ok {
			req.Signatures = []string{call.Name + ":invalid"}
			req.Summary = "geçersiz sohbet taşıma isteği"
			break
		}
		target := "projeden çıkar"
		sig := fmt.Sprintf("%s:%d:none", call.Name, chatID)
		if projectID != nil {
			target = fmt.Sprintf("%d numaralı projeye taşı", *projectID)
			sig = fmt.Sprintf("%s:%d:%d", call.Name, chatID, *projectID)
		}
		req.Signatures = []string{sig}
		req.Summary = fmt.Sprintf("%d numaralı sohbeti %s", chatID, target)

	default:
		// An unknown tool asks. A tool added later without a rule here should
		// interrupt, not slip through - being wrong in the direction of one
		// extra question is cheap.
		req.Risk = RiskWrite
		req.Signatures = []string{call.Name + ":*"}
		req.Summary = string(call.Input)
	}

	return req
}

// classifyMemory signs a Memory call. Reading is free; every other action
// writes (an unknown one too - the tool refuses it, and asking first is the
// safe direction to be wrong in). Nothing is asked about a call the tool
// refuses whatever is answered (H4.1c): in a read-only view, and - fix 1 -
// for input the tool cannot decode or a target it never writes to (a layer
// outside the view, USER outside the shared layer, a file or scope it does
// not take; tools.MemoryWriteTarget). The model gets the tool's own refusal.
//
// The input is read with the tool's own decoding and the target resolved by
// the tool's own rule, so the layer signed is the layer written: a call the
// gate lets through unasked is one the tool refuses, and a grant for one
// layer never covers a write landing in another
// (TestMemoryGateAndToolAgreeOnEveryWrite).
func classifyMemory(req Request, call tools.Call, view memory.View) Request {
	in, err := tools.DecodeMemoryInput(call.Input)
	if err != nil {
		// Execute refuses it before looking at anything else.
		req.Risk = RiskNone
		return req
	}
	if in.Reads() {
		req.Risk = RiskNone // reading memory is free
		return req
	}
	if view.ReadOnly {
		// The agent's memory.write_policy none (H4.1c): the tool refuses
		// every writing action and the store refuses it again, so nothing
		// can be written whatever is answered here. Asking would put a card
		// in front of the person for a call that cannot happen; the model
		// gets the tool's own plain refusal instead.
		req.Risk = RiskNone
		return req
	}
	sc, file, ok := tools.MemoryWriteTarget(view, in)
	if !ok {
		// Refused by the tool (and by the store) for every action and text:
		// a card would approve a write that cannot happen, and an "always"
		// would store a grant for a layer this session does not have, which
		// starts to matter once the view changes (isolation turned off).
		req.Risk = RiskNone
		return req
	}
	layer := sc.Layer
	req.Risk = RiskWrite
	req.Signatures = []string{memorySignature(string(layer), string(file))}
	action := in.Action
	switch action {
	case "add":
		action = "kayıt ekle"
		if file != memory.FileArchive {
			// Store.AddIn: the same layer, so the same signature.
			action += " (sığmazsa uzun süreli belleğe)"
		}
	case "replace":
		action = "kayıt değiştir"
	case "remove":
		action = "kayıt sil"
	case "write":
		action = "dosyanın tamamını değiştir"
	}
	req.Summary = fmt.Sprintf("Bellek, %s: %s.md - %s", tools.LayerWords(layer), file, action)
	return req
}

// classifyNoteWrite signs a MemoryWrite call (H4.4c). A new note and an
// addition are free: nothing the person wrote changes and the notes page
// undoes both. Changing or removing what stands asks, note by note. A call the
// tool refuses asks nothing, as for Memory.
func classifyNoteWrite(req Request, call tools.Call) Request {
	in, err := tools.DecodeNoteInput(call.Input)
	if err != nil || in.Action == tools.NoteCreate || in.Action == tools.NoteAppend {
		req.Risk = RiskNone
		return req
	}
	req.Risk = RiskWrite
	req.Signatures = []string{fmt.Sprintf("%s:%s:%s", call.Name, in.Action, strings.TrimSpace(in.Path))}
	if in.Action == tools.NoteDelete {
		req.Summary = "Not silinecek: " + in.Path
		return req
	}
	cut := func(text string) string {
		line := []rune(strings.Join(strings.Fields(redact.Text(text)), " "))
		if len(line) > 160 {
			return string(line[:160]) + "…"
		}
		return string(line)
	}
	after := "silinecek"
	if text := cut(*in.NewText); text != "" {
		after = "“" + text + "”"
	}
	req.Summary = fmt.Sprintf("Not değişecek: %s. “%s” → %s", in.Path, cut(*in.OldText), after)
	return req
}

func memorySignature(layer, file string) string {
	return fmt.Sprintf("%s:write:%s:%s", tools.ToolMemory, layer, file)
}

// memoryLegacySignature is the pre-layer spelling a grant of signature may be
// stored under: `Memory:write:<FILE>` for `Memory:write:shared:<FILE>`, "" for
// every other signature. A grant made before the layers wrote the one store
// there was, which is the shared layer now; it never stands for an agent or a
// project write. Nothing on disk is rewritten: the old entry is matched where
// it is.
func memoryLegacySignature(signature string) string {
	prefix := tools.ToolMemory + ":write:" + string(memory.LayerShared) + ":"
	file, ok := strings.CutPrefix(tools.CanonicalSignature(signature), prefix)
	if !ok || (file != string(memory.FileMemory) && file != string(memory.FileUser)) {
		return ""
	}
	return tools.ToolMemory + ":write:" + file
}

// NeedsApproval reports whether this request has to stop the loop.
func (r Request) NeedsApproval() bool { return r.Risk != RiskNone }

// commandSignature reduces one command segment to "cmd" or "cmd subcommand".
//
// A second token counts as a subcommand only when it looks like one: not a
// flag, and not a path or assignment. `go test` and `git commit` keep their
// verb; `cat notes.md` and `ls -la` do not pick one up, because "cat" is
// already the whole permission being granted.
func commandSignature(segment string) string {
	fields := strings.Fields(segment)
	if len(fields) == 0 {
		return ""
	}
	// Strip leading environment assignments (FOO=bar cmd ...), which would
	// otherwise become the signature and make every invocation unique.
	for len(fields) > 1 && strings.Contains(fields[0], "=") && !strings.HasPrefix(fields[0], "-") {
		fields = fields[1:]
	}
	cmd := fields[0]
	if len(fields) == 1 {
		return cmd
	}
	if sub := fields[1]; isSubcommand(sub) {
		return cmd + " " + sub
	}
	return cmd
}

func isSubcommand(tok string) bool {
	if tok == "" || strings.HasPrefix(tok, "-") {
		return false
	}
	// Paths, globs, redirections and assignments are arguments, not verbs.
	// Whitespace too: before H5.1b a token never held any, and a quoted
	// word's value ('reboot notları') is prose, not a verb.
	if strings.ContainsAny(tok, "/.~$=*\"'` \t\n\r\v\f") {
		return false
	}
	return true
}

// dirPattern renders a file path as the directory-scoped signature. An empty
// or root-level path yields "*", covering the workdir root itself.
func dirPattern(path string) string {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(path)))
	if clean == "" || clean == "." || clean == "/" {
		return "*"
	}
	dir := filepath.ToSlash(filepath.Dir(clean))
	if dir == "." || dir == "/" {
		return "*"
	}
	return dir + "/*"
}
