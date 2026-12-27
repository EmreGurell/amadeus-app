package tools

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// H5.1d acceptance 1: every native tool's tier, written out. A tool name added
// to names.go without a row here fails the test, so a new tool's tier is a
// decision, never a default nobody looked at.
var nativeTiers = map[string]Tier{
	ToolBash:          TierExec, // one call may be read: approval.CallTier
	ToolRead:          TierRead,
	ToolReadMediaFile: TierRead,
	// H9.1g: one looks at a window, the other presses in it.
	ToolComputer:             TierRead,
	ToolComputerAct:          TierExec,
	ToolWrite:                TierWrite,
	ToolEdit:                 TierWrite,
	ToolGlob:                 TierRead,
	ToolGrep:                 TierRead,
	ToolWebFetch:             TierRead,
	ToolInviteAgent:          TierExec,
	ToolSendMessage:          TierExec,
	ToolLeaveRoom:            TierExec,
	ToolCloseRoom:            TierExec,
	ToolRoomStatus:           TierRead,
	ToolWaitAgent:            TierRead,
	ToolListAgents:           TierRead,
	ToolInterruptAgent:       TierExec,
	ToolCloseAgent:           TierExec,
	ToolResumeAgent:          TierExec,
	ToolReturnResult:         TierWrite,
	ToolMemory:               TierWrite,
	ToolRecall:               TierRead,
	ToolMemorySearch:         TierRead,
	ToolMemoryRead:           TierRead,
	ToolProjectSourcesSearch: TierRead,
	ToolProjectSourcesRead:   TierRead,
	ToolTodoWrite:            TierRead,
	ToolCodeGraph:            TierRead,
	ToolAppSessionCurrent:    TierRead,
	ToolAppChatsList:         TierRead,
	ToolAppProjectsList:      TierRead,
	ToolAppChatMoveToProject: TierWrite,
	ToolMonitor:              TierRead,
	ToolTaskStop:             TierExec,
	ToolSkill:                TierRead,
	ToolAskUserQuestion:      TierRead,
	ToolExitPlanMode:         TierRead,
	// H5.1f: it changes the session's stored plan state; the plan lock lets
	// it through by name (harness.planRefusal), not by tier.
	ToolEnterPlanMode: TierWrite,
	// H7.1a: reading the goal is read; opening, reporting on and budgeting it
	// change the chat's stored goal, so plan mode refuses them.
	ToolGetGoal:       TierRead,
	ToolCreateGoal:    TierWrite,
	ToolUpdateGoal:    TierWrite,
	ToolSetGoalBudget: TierWrite,
	// H7.2a: listing the user's automations reads only.
	ToolCronList: TierRead,
	// H7.2b: the two that write, after the person's card (CronCreate) or on a
	// rule this chat made (CronDelete).
	ToolCronCreate: TierWrite,
	ToolCronDelete: TierWrite,
	// H7.2c: wakes this chat later, after the person's card (or inside the
	// chain the person's card opened).
	ToolScheduleWakeup: TierWrite,
	// H8.2-4: only opens the person's card; the install is theirs. Not read,
	// so plan mode refuses it.
	ToolRequestPluginInstall: TierWrite,
	// H8.2-5b: reads the saved plugin lists only.
	ToolListAvailablePluginsToInstall: TierRead,
	// H2.9f: the session's own task list, read like TodoWrite: no card, and
	// plan mode keeps them.
	ToolTaskCreate: TierRead,
	ToolTaskGet:    TierRead,
	ToolTaskList:   TierRead,
	ToolTaskUpdate: TierRead,
	// H2.9d: searching the deferred tools reads; CallTool declares nothing -
	// the loop judges its target instead (Registry.ResolveProxy), and a path
	// that skipped that meets an exec tool that asks.
	ToolToolSearch: TierRead,
	ToolCallTool:   TierExec,
	// H7.3a: a short notice to the person changes no file or stored state of
	// the session; no card, and plan mode keeps it (like AskUserQuestion).
	ToolNotifyUser: TierRead,
	// H8.6: keeps nothing, like TodoWrite.
	ToolReportFindings: TierRead,
	// H4.4c: writes the person's notes.
	ToolMemoryWrite: TierWrite,
	// H7.3c-1: it reads files and shows them to the person; where that needs
	// a card the tool opens it itself.
	ToolSendFileToUser: TierRead,
	// H7.3d-1: the same for a page shown to the person.
	ToolArtifact: TierRead,
	// H6.3a: the project is only read, by a worker with no way to write it.
	ToolExplore: TierRead,
	// H7.4a: a script may only call the read tools.
	ToolWorkflow: TierRead,
	// H8.4a: asks a language server, never writes the project.
	ToolLSP: TierRead,
	// H9.1a: opens and reads web pages; no click, no form, no file.
	ToolBrowser: TierRead,
	// H9.1b: a press on a site may do anything there.
	ToolBrowserAct: TierExec,
}

// toolNameConstants reads names.go: every Tool* constant is a native tool.
func toolNameConstants(t *testing.T) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "names.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Tool") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out[name.Name] = value
			}
		}
	}
	return out
}

// everyNativeTool builds one instance of every native tool.
func everyNativeTool(t *testing.T) map[string]Tool {
	t.Helper()
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app, _ := newAppRegistry(t, &fakeAppBackend{}, true)
	list := []Tool{
		NewBash(wd), NewReadFile(wd), NewReadMediaFile(wd), NewWriteFile(wd), NewEditFile(wd), NewGlob(wd), NewGrep(wd),
		NewWebFetch(),
		NewInviteAgent(nil, nil, nil, "a1", "s1", wd.Root(), 1, 1, nil),
		NewPostToRoom(nil, nil, "a1", "s1", wd.Root()),
		NewLeaveRoom(nil, "a1", "s1"), NewCloseRoom(nil, "a1", "s1"), NewRoomStatus(nil, nil, nil, "s1"),
		NewWaitAgent(nil, nil, "a1", "s1"), NewReturnResult(nil, "s1", "{}"),
		NewListAgents(nil, nil, "a1", "s1"), NewInterruptAgent(nil, nil, nil, "a1", "s1"), NewCloseAgent(nil, nil, nil, "a1", "s1"), NewResumeAgent(nil, nil, nil, nil, "a1", "s1", wd.Root()),
		NewMemory(nil), NewRecall(nil), NewVaultSearch(nil), NewVaultRead(nil),
		NewProjectSourcesSearch(nil, 1), NewProjectSourcesRead(nil, 1),
		NewTodoWrite(), NewGraphQuery(wd.Root(), nil),
		NewMonitor(JobScope{}), NewTaskStop(JobScope{}),
		NewSkill(nil), NewAskUserQuestion(nil), NewExitPlanMode(nil, &PlanLock{}),
		NewEnterPlanMode(nil, nil),
		NewToolSearch(nil), NewCallTool(),
		NewNotesWrite(nil, nil, ""), NewReportFindings(), NewNotifyUser(nil), NewSendFileToUser(wd, nil), NewArtifact(wd, nil), NewExplore(ExploreConfig{}), NewWorkflow(WorkflowConfig{}), NewLSP(wd, nil), NewBrowser(nil, ""), NewBrowserAct(BrowserActHost{}), NewComputer(ComputerHost{}), NewComputerAct(ComputerHost{}),
		NewCronList(nil), NewCronCreate(nil), NewCronDelete(nil), NewScheduleWakeup(nil), NewRequestPluginInstall(nil), NewListAvailablePluginsToInstall(nil),
	}
	list = append(list, NewGoalTools(nil)...)
	list = append(list, NewTaskTools(nil)...)
	for _, name := range app.Names() {
		tool, _ := app.Get(name)
		list = append(list, tool)
	}
	out := map[string]Tool{}
	for _, tool := range list {
		if _, dup := out[tool.Name()]; dup {
			t.Fatalf("%s built twice", tool.Name())
		}
		out[tool.Name()] = tool
	}
	return out
}

func TestEveryNativeToolHasItsTier(t *testing.T) {
	names := toolNameConstants(t)
	if len(names) < 30 {
		t.Fatalf("read %d tool names from names.go", len(names))
	}
	built := everyNativeTool(t)
	for constant, name := range names {
		want, ok := nativeTiers[name]
		if !ok {
			t.Errorf("%s (%s) has no row in nativeTiers: decide its tier", constant, name)
			continue
		}
		tool, ok := built[name]
		if !ok {
			t.Errorf("%s is not built by everyNativeTool", name)
			continue
		}
		if got := TierOf(tool); got != want {
			t.Errorf("TierOf(%s) = %s, want %s", name, got, want)
		}
		// read is exactly what the MCP readOnlyHint and the old plan lock
		// read (IsReadOnly).
		if (want == TierRead) != IsReadOnly(tool) {
			t.Errorf("%s: tier %s but IsReadOnly %v", name, want, IsReadOnly(tool))
		}
	}
	if len(nativeTiers) != len(names) {
		t.Errorf("nativeTiers has %d rows for %d tool names", len(nativeTiers), len(names))
	}
}

type undeclaredTool struct{ name string }

func (u undeclaredTool) Name() string { return u.name }
func (u undeclaredTool) Schema() Schema {
	return Schema{Name: u.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (u undeclaredTool) Execute(context.Context, json.RawMessage) Result { return Ok("") }

type declaredTool struct {
	undeclaredTool
	tier     Tier
	readOnly bool
}

func (d declaredTool) Tier() Tier     { return d.tier }
func (d declaredTool) ReadOnly() bool { return d.readOnly }

// A tool that declares nothing, an external MCP tool (the registry's
// mediated aliases declare nothing), nil, and a declared tier that is not
// write or exec are exec; read comes only from ReadOnly.
func TestUndeclaredToolIsExec(t *testing.T) {
	for _, tc := range []struct {
		name string
		tool Tool
		want Tier
	}{
		{"undeclared", undeclaredTool{"Mystery"}, TierExec},
		{"external MCP alias", undeclaredTool{"mcp__github__create_issue"}, TierExec},
		{"nil", nil, TierExec},
		{"declares read without ReadOnly", declaredTool{undeclaredTool{"X"}, TierRead, false}, TierExec},
		{"declares nonsense", declaredTool{undeclaredTool{"X"}, Tier("admin"), false}, TierExec},
		{"declares write", declaredTool{undeclaredTool{"X"}, TierWrite, false}, TierWrite},
		{"ReadOnly wins over a declared tier", declaredTool{undeclaredTool{"X"}, TierExec, true}, TierRead},
	} {
		if got := TierOf(tc.tool); got != tc.want {
			t.Errorf("%s: TierOf = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Bash is the one shell tool: its input is read without trusting its name.
func TestShellCallInput(t *testing.T) {
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in, ok := ShellCallInput(NewBash(wd), json.RawMessage(`{"command":"ls","workdir":"sub","run_in_background":true}`))
	if !ok || in != (ShellInput{Command: "ls", Workdir: "sub", Background: true}) {
		t.Fatalf("Bash input %+v %v", in, ok)
	}
	if _, ok := ShellCallInput(NewBash(wd), json.RawMessage(`[1]`)); ok {
		t.Fatal("undecodable input read")
	}
	if _, ok := ShellCallInput(undeclaredTool{ToolBash}, json.RawMessage(`{"command":"ls"}`)); ok {
		t.Fatal("a tool named Bash that is not the shell tool was read as one")
	}
}
