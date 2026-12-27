package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/room"
	"amadeus/internal/worktree"
)

// gitT runs git in dir (a directory this test made itself) and returns trimmed output.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// testRepo makes a repository of its own in a temp dir with a.txt and pkg/b.txt committed.
func testRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	gitT(t, dir, "init", "-q", "-b", "main")
	gitT(t, dir, "config", "user.email", "test@example.com")
	gitT(t, dir, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(dir, "a.txt"), "base\n")
	writeT(t, filepath.Join(dir, "pkg", "b.txt"), "base b\n")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "initial")
	return dir
}

func writeT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readT(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testWorktreeConfig(t *testing.T) *WorkerWorktrees {
	t.Helper()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	return &WorkerWorktrees{
		BaseDir: filepath.Join(base, "work"),
		ValidateDir: func(dir string) (string, error) {
			return filepath.EvalSymlinks(dir)
		},
	}
}

type isoFixture struct {
	t          *testing.T
	store      *room.Store
	dispatcher *fakeDispatcher
	invite     *inviteAgentTool
	wait       Tool
	list       Tool
	repo       string
	cfg        *WorkerWorktrees
}

func newIsoFixture(t *testing.T, workDir string, agentIDs ...string) *isoFixture {
	t.Helper()
	if len(agentIDs) == 0 {
		agentIDs = []string{"coder-a", "coder-b", "coder-c", "coder-d", "coder-e", "coder-f"}
	}
	store := newRoomStore(t)
	dispatcher := &fakeDispatcher{}
	table := fixtureAgents(t, append([]string{"boss"}, agentIDs...)...)
	cfg := testWorktreeConfig(t)
	invite := NewInviteAgent(store, dispatcher, table, "boss", "chat-boss", workDir, 0, 0, nil).(*inviteAgentTool)
	invite.worktrees = cfg
	wait := NewWaitAgentWith(store, WaitAgentOptions{WorkerWorktrees: true}, "boss", "chat-boss")
	list := NewListAgents(store, nil, "boss", "chat-boss")
	list.(*listAgentsTool).worktrees = true
	return &isoFixture{t: t, store: store, dispatcher: dispatcher, invite: invite, wait: wait, list: list, repo: workDir, cfg: cfg}
}

func (f *isoFixture) inviteIso(agent string) Result {
	f.t.Helper()
	return call(f.t, f.invite, map[string]any{"agent_id": agent, "task": "do " + agent, "isolation": "worktree"})
}

func (f *isoFixture) roomID() string {
	f.t.Helper()
	id, found, err := f.store.RoomForSession(context.Background(), "chat-boss")
	if err != nil || !found {
		f.t.Fatalf("no room: %v %v", found, err)
	}
	return id
}

func (f *isoFixture) workspace(agent string) room.Workspace {
	f.t.Helper()
	w, found, err := f.store.WorkspaceFor(context.Background(), f.roomID(), agent)
	if err != nil || !found {
		f.t.Fatalf("no workspace for %s: %v %v", agent, found, err)
	}
	return w
}

type inviteWorkspace struct {
	Workspace struct {
		Branch   string `json:"branch"`
		BaseSHA  string `json:"base_sha"`
		Isolated bool   `json:"isolated"`
	} `json:"workspace"`
	Warning string `json:"warning"`
}

// parseInviteWorkspace reads the JSON line InviteAgent appends for an isolated invite.
func parseInviteWorkspace(t *testing.T, res Result) inviteWorkspace {
	t.Helper()
	_, jsonPart, found := strings.Cut(res.Output, "\n")
	if !found {
		t.Fatalf("no workspace line in %q", res.Output)
	}
	var out inviteWorkspace
	if err := json.Unmarshal([]byte(jsonPart), &out); err != nil {
		t.Fatalf("workspace line is not JSON: %v\n%s", err, jsonPart)
	}
	return out
}

// --- flag off ---

func schemaByName(t *testing.T, schemas []Schema, name string) Schema {
	t.Helper()
	for _, s := range schemas {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no tool %s", name)
	return Schema{}
}

// With the switch off the tool list and every description are byte for byte what
// they were before the feature (acceptance 1).
func TestWorkerWorktreesOffKeepsToolSchemasByteIdentical(t *testing.T) {
	w, _ := newTestWorkdir(t)
	store := newRoomStore(t)
	r := NewFullRegistry(w, nil, nil, &RoomConfig{Store: store, AgentID: "pilot", SessionID: "sess-1"})
	got, err := json.MarshalIndent(r.Schemas(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/room_tools_schemas.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("tool schemas changed with the switch off (%d bytes, golden %d)", len(got), len(want))
	}
	if strings.Contains(string(got), "isolation") {
		t.Fatal("isolation appears with the switch off")
	}
}

func TestWorkerWorktreesOffRefusesIsolationAndWritesNothing(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	f.invite.worktrees = nil
	res := f.inviteIso("coder-a")
	if !res.IsError || !strings.Contains(res.Output, "isolation") || !strings.Contains(res.Output, "kapalı") {
		t.Fatalf("res = %+v, want an explicit refusal naming isolation", res)
	}
	if rooms, err := f.store.ListRooms(context.Background(), 0); err != nil || len(rooms) != 0 {
		t.Fatalf("rooms = %+v %v, want none", rooms, err)
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatalf("a turn was dispatched: %+v", f.dispatcher.calls)
	}
	if _, err := os.Stat(f.cfg.BaseDir); err == nil {
		t.Fatal("a worktree base dir was created")
	}
}

func TestWorkerWorktreesOnAddsIsolationAndNothingElse(t *testing.T) {
	w, _ := newTestWorkdir(t)
	store := newRoomStore(t)
	cfg := &RoomConfig{Store: store, AgentID: "pilot", SessionID: "sess-1", WorkerWorktrees: testWorktreeConfig(t)}
	on := NewFullRegistry(w, nil, nil, cfg).Schemas()
	var golden []Schema
	raw, err := os.ReadFile("testdata/room_tools_schemas.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(on) != len(golden) {
		t.Fatalf("tool count %d, want %d", len(on), len(golden))
	}
	changed := map[string]bool{ToolInviteAgent: true, ToolWaitAgent: true, ToolListAgents: true}
	for i, s := range on {
		if s.Name != golden[i].Name {
			t.Fatalf("tool %d is %s, want %s", i, s.Name, golden[i].Name)
		}
		same := s.Description == golden[i].Description && normJSON(t, s.Parameters) == normJSON(t, golden[i].Parameters)
		if changed[s.Name] == same {
			t.Fatalf("%s: unchanged=%v, want changed=%v", s.Name, same, changed[s.Name])
		}
	}
	invite := schemaByName(t, on, ToolInviteAgent)
	if !strings.Contains(string(invite.Parameters), `"isolation"`) {
		t.Fatalf("InviteAgent has no isolation parameter: %s", invite.Parameters)
	}
	for _, name := range []string{ToolWaitAgent, ToolListAgents} {
		s := schemaByName(t, on, name)
		old := schemaByName(t, golden, name)
		if !strings.HasPrefix(s.Description, old.Description) || !strings.Contains(s.Description, "git merge <branch>") {
			t.Fatalf("%s description = %q", name, s.Description)
		}
		if normJSON(t, s.Parameters) != normJSON(t, old.Parameters) {
			t.Fatalf("%s parameters changed", name)
		}
	}
}

// --- acceptance 2 ---

func TestIsolatedWorkersEachGetTheirOwnWorktree(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	ctx := context.Background()
	for _, agent := range []string{"coder-a", "coder-b"} {
		res := f.inviteIso(agent)
		if res.IsError {
			t.Fatalf("invite %s: %s", agent, res.Output)
		}
		info := parseInviteWorkspace(t, res)
		if !info.Workspace.Isolated || !strings.HasPrefix(info.Workspace.Branch, "amadeus/") || len(info.Workspace.BaseSHA) != 40 {
			t.Fatalf("workspace = %+v", info)
		}
	}
	a, b := f.workspace("coder-a"), f.workspace("coder-b")
	if a.Path == b.Path || a.Branch == b.Branch || a.Path == repo || b.Path == repo {
		t.Fatalf("worktrees overlap: %+v %+v", a, b)
	}
	// Outside the repository, under the base dir.
	for _, w := range []room.Workspace{a, b} {
		if !strings.HasPrefix(w.Path, filepath.Join(f.cfg.BaseDir, "workers")) {
			t.Fatalf("path %s not under the base dir", w.Path)
		}
		if strings.HasPrefix(w.Path, repo+string(os.PathSeparator)) {
			t.Fatalf("path %s is inside the repository", w.Path)
		}
	}
	// Both first turns ran in their own directory.
	if len(f.dispatcher.calls) != 2 {
		t.Fatalf("dispatches = %d", len(f.dispatcher.calls))
	}
	for _, c := range f.dispatcher.calls {
		want := map[string]string{"coder-a": a.Path, "coder-b": b.Path}[c.agentID]
		if c.workDir != want {
			t.Fatalf("%s dispatched in %s, want %s", c.agentID, c.workDir, want)
		}
		if !strings.Contains(c.prompt, "Ayrı bir kopyadasın") {
			t.Fatalf("task prompt lacks the isolation note: %q", c.prompt)
		}
	}
	// Same file, different edits.
	writeT(t, filepath.Join(a.Path, "a.txt"), "edit by a\n")
	writeT(t, filepath.Join(b.Path, "a.txt"), "edit by b\n")
	writeT(t, filepath.Join(b.Path, "new-b.txt"), "only b\n")
	if got := readT(t, filepath.Join(repo, "a.txt")); got != "base\n" {
		t.Fatalf("the parent's file changed: %q", got)
	}
	if names, total, err := worktree.DirtyFiles(repo, 20); err != nil || total != 0 {
		t.Fatalf("parent working tree is dirty: %v %d %v", names, total, err)
	}
	for _, agent := range []string{"coder-a", "coder-b"} {
		if err := FinalizeWorkspace(ctx, f.store, f.roomID(), agent); err != nil {
			t.Fatalf("finalize %s: %v", agent, err)
		}
	}
	// Two branches, one commit each, nothing on the parent's branch.
	for agent, want := range map[string]string{"coder-a": "edit by a\n", "coder-b": "edit by b\n"} {
		w := f.workspace(agent)
		if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "1" {
			t.Fatalf("%s branch has %s commits ahead, want 1", agent, n)
		}
		if got := gitT(t, repo, "show", w.Branch+":a.txt"); got+"\n" != want {
			t.Fatalf("%s branch a.txt = %q", agent, got)
		}
		if w.State != room.WorkspaceFinished || w.HeadSHA == w.BaseSHA {
			t.Fatalf("%s record = %+v", agent, w)
		}
	}
	if head := gitT(t, repo, "rev-parse", "main"); head != f.workspace("coder-a").BaseSHA {
		t.Fatal("the parent's branch moved")
	}
	// WaitAgent hands both workspace objects over.
	res := call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0})
	got := waitWorkspaces(t, res)
	if len(got) != 1 || got["coder-a"] == nil || got["coder-a"].CommitsAhead != 1 || got["coder-a"].FilesChanged != 1 {
		t.Fatalf("wait a: %+v\n%s", got, res.Output)
	}
	res = call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-b", "timeout_s": 0})
	got = waitWorkspaces(t, res)
	if got["coder-b"] == nil || got["coder-b"].FilesChanged != 2 || got["coder-b"].Branch != f.workspace("coder-b").Branch ||
		got["coder-b"].BaseSHA != f.workspace("coder-b").BaseSHA || got["coder-b"].HeadSHA != f.workspace("coder-b").HeadSHA ||
		got["coder-b"].Path != b.Path {
		t.Fatalf("wait b: %+v\n%s", got["coder-b"], res.Output)
	}
	if strings.Contains(res.Output, "diff --git") {
		t.Fatal("WaitAgent carries a diff body")
	}
	// ListAgents shows the same object.
	list := decodeListed(t, call(t, f.list, map[string]any{}))
	if len(list.Agents) != 2 {
		t.Fatalf("list = %+v", list)
	}
	var raw struct {
		Agents []struct {
			AgentID   string         `json:"agent_id"`
			Workspace *workspaceView `json:"workspace"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(call(t, f.list, map[string]any{}).Output), &raw); err != nil {
		t.Fatal(err)
	}
	for _, a := range raw.Agents {
		if a.Workspace == nil || a.Workspace.Branch == "" {
			t.Fatalf("ListAgents row %s has no workspace", a.AgentID)
		}
	}
}

type waitOut struct {
	Results []struct {
		AgentID   string         `json:"agent_id"`
		Status    string         `json:"status"`
		Workspace *workspaceView `json:"workspace"`
	} `json:"results"`
}

func waitWorkspaces(t *testing.T, res Result) map[string]*workspaceView {
	t.Helper()
	if res.IsError {
		t.Fatalf("WaitAgent failed: %s", res.Output)
	}
	var out waitOut
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, res.Output)
	}
	m := map[string]*workspaceView{}
	for _, r := range out.Results {
		if r.Workspace != nil {
			m[r.AgentID] = r.Workspace
		}
	}
	return m
}

// --- acceptance 4 ---

func TestIsolatedInviteOutsideAGitRepoWritesNothing(t *testing.T) {
	f := newIsoFixture(t, t.TempDir(), "coder-a")
	res := f.inviteIso("coder-a")
	if !res.IsError || !strings.Contains(res.Output, "git deposu") {
		t.Fatalf("res = %+v, want a refusal naming the git repository", res)
	}
	assertNothingWritten(t, f)
}

func TestIsolatedInviteInAnEmptyRepoWritesNothing(t *testing.T) {
	dir := t.TempDir()
	gitT(t, dir, "init", "-q", "-b", "main")
	f := newIsoFixture(t, dir, "coder-a")
	res := f.inviteIso("coder-a")
	if !res.IsError || !strings.Contains(res.Output, "HEAD") {
		t.Fatalf("res = %+v, want a refusal naming HEAD", res)
	}
	assertNothingWritten(t, f)
}

func assertNothingWritten(t *testing.T, f *isoFixture) {
	t.Helper()
	if rooms, err := f.store.ListRooms(context.Background(), 0); err != nil || len(rooms) != 0 {
		t.Fatalf("rooms = %+v %v, want none (not even the membership)", rooms, err)
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatalf("a turn was dispatched: %+v", f.dispatcher.calls)
	}
	if _, err := os.Stat(f.cfg.BaseDir); err == nil {
		t.Fatal("a worktree base dir was created")
	}
}

func TestIsolatedInviteFromASubdirectoryKeepsTheSubdirectory(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, filepath.Join(repo, "pkg"), "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	if filepath.Base(w.Path) != "pkg" || readT(t, filepath.Join(w.Path, "b.txt")) != "base b\n" {
		t.Fatalf("worker dir = %s, want the pkg directory of the worktree", w.Path)
	}
	if w.RepoDir != repo {
		t.Fatalf("repo dir = %s, want %s", w.RepoDir, repo)
	}
	if f.dispatcher.calls[0].workDir != w.Path {
		t.Fatalf("dispatched in %s", f.dispatcher.calls[0].workDir)
	}
	// A change under pkg is committed by the finalizer run from the subdirectory.
	writeT(t, filepath.Join(w.Path, "b.txt"), "changed\n")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, repo, "show", w.Branch+":pkg/b.txt"); got != "changed" {
		t.Fatalf("committed content = %q", got)
	}
}

func TestIsolatedInviteWarnsAboutADirtyParentTree(t *testing.T) {
	repo := testRepo(t)
	writeT(t, filepath.Join(repo, "a.txt"), "dirty\n")
	for i := 0; i < 25; i++ {
		writeT(t, filepath.Join(repo, "u"+string(rune('a'+i))+".txt"), "x")
	}
	f := newIsoFixture(t, repo, "coder-a")
	res := f.inviteIso("coder-a")
	if res.IsError {
		t.Fatal(res.Output)
	}
	info := parseInviteWorkspace(t, res)
	if info.Warning == "" || !strings.Contains(info.Warning, "26") || !strings.Contains(info.Warning, "a.txt") {
		t.Fatalf("warning = %q", info.Warning)
	}
	// At most 20 file names are listed.
	if n := strings.Count(info.Warning, ".txt"); n > 20 {
		t.Fatalf("warning names %d files, want at most 20", n)
	}
	// The worker does not see the dirty edit.
	if got := readT(t, filepath.Join(f.workspace("coder-a").Path, "a.txt")); got != "base\n" {
		t.Fatalf("worker sees %q", got)
	}
	// A clean parent has no warning.
	clean := testRepo(t)
	g := newIsoFixture(t, clean, "coder-a")
	if w := parseInviteWorkspace(t, g.inviteIso("coder-a")).Warning; w != "" {
		t.Fatalf("clean tree warned: %q", w)
	}
}

func TestFifthWorktreeInARoomIsRefused(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo)
	for _, agent := range []string{"coder-a", "coder-b", "coder-c", "coder-d"} {
		if res := f.inviteIso(agent); res.IsError {
			t.Fatalf("%s: %s", agent, res.Output)
		}
	}
	res := f.inviteIso("coder-e")
	if !res.IsError || !strings.Contains(res.Output, "4") {
		t.Fatalf("fifth = %+v, want a refusal naming the limit", res)
	}
	if n, _ := f.store.CountWorkspaces(context.Background(), f.roomID()); n != 4 {
		t.Fatalf("records = %d", n)
	}
	parts, _ := f.store.Participants(context.Background(), f.roomID())
	for _, p := range parts {
		if p.AgentID == "coder-e" {
			t.Fatal("the refused worker joined the room")
		}
	}
	// A plain invite is not limited.
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-e", "task": "read only"}); res.IsError {
		t.Fatalf("plain invite: %s", res.Output)
	}
}

func TestSecondInviteReusesTheWorktree(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	first := f.workspace("coder-a")
	writeT(t, filepath.Join(first.Path, "keep.txt"), "kept\n")
	// Same agent again, with and without isolation.
	res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "again", "isolation": "worktree"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if info := parseInviteWorkspace(t, res); info.Workspace.Branch != first.Branch {
		t.Fatalf("branch changed: %+v", info)
	}
	second := f.workspace("coder-a")
	if second.Path != first.Path || second.Branch != first.Branch || second.BaseSHA != first.BaseSHA {
		t.Fatalf("record changed: %+v -> %+v", first, second)
	}
	if got := readT(t, filepath.Join(first.Path, "keep.txt")); got != "kept\n" {
		t.Fatal("the worker's file is gone")
	}
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "plain again"}); res.IsError {
		t.Fatal(res.Output)
	}
	for _, c := range f.dispatcher.calls {
		if c.workDir != first.Path {
			t.Fatalf("a dispatch ran in %s, want the worker's worktree %s", c.workDir, first.Path)
		}
	}
	if n, _ := f.store.CountWorkspaces(context.Background(), f.roomID()); n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
}

func TestInviteWithADeletedWorktreeDirIsAnErrorNotAFallback(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	before := len(f.dispatcher.calls)
	if err := os.RemoveAll(w.Path); err != nil {
		t.Fatal(err)
	}
	for _, input := range []map[string]any{
		{"agent_id": "coder-a", "task": "again", "isolation": "worktree"},
		{"agent_id": "coder-a", "task": "again plain"},
	} {
		res := call(t, f.invite, input)
		if !res.IsError || !strings.Contains(res.Output, w.Path) {
			t.Fatalf("input %v: res = %+v, want an error naming the missing dir", input, res)
		}
	}
	if len(f.dispatcher.calls) != before {
		t.Fatal("a turn was dispatched into the parent's directory")
	}
}

func TestBrandIdentityGetsASafeDirAndBranchName(t *testing.T) {
	repo := testRepo(t)
	store := newRoomStore(t)
	brands := accounts.New()
	if err := brands.Add(accounts.Account{ID: "claude-cli", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{}
	cfg := testWorktreeConfig(t)
	invite := NewInviteAgentWithBrands(store, dispatcher, fixtureAgents(t, "boss"), brands, "boss", "chat-boss", repo, 0, 0, nil).(*inviteAgentTool)
	invite.worktrees = cfg
	res := call(t, invite, map[string]any{"agent_id": "brand:claude", "task": "t", "isolation": "worktree"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	roomID, _, _ := store.RoomForSession(context.Background(), "chat-boss")
	w, found, err := store.WorkspaceFor(context.Background(), roomID, "brand:claude")
	if err != nil || !found {
		t.Fatalf("workspace: %v %v", found, err)
	}
	if strings.Contains(w.Path, ":") || strings.Contains(w.Branch, ":") {
		t.Fatalf("unsafe names: %s %s", w.Path, w.Branch)
	}
	if gitT(t, repo, "check-ref-format", "--branch", w.Branch) == "" {
		t.Fatal("not a valid branch name")
	}
	// brand-claude and brand:claude must not collide.
	if workerSafeName("brand:claude") == workerSafeName("brand-claude") {
		t.Fatal("names collide")
	}
}

func TestWorkerSafeName(t *testing.T) {
	for _, id := range []string{"coder", "brand:claude", "a/b c", "..", "-x", "ŞÜ", strings.Repeat("x", 200), "", "name.lock"} {
		name := workerSafeName(id)
		if name == "" || len(name) > 48 || strings.ContainsAny(name, ":/ \\") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".lock") || strings.Contains(name, "..") {
			t.Fatalf("workerSafeName(%q) = %q", id, name)
		}
	}
	if workerSafeName("a/b") == workerSafeName("a-b") {
		t.Fatal("a/b and a-b collide")
	}
}

// --- acceptance 5 ---

func TestPlainInviteBesideAnIsolatedOneStaysInTheParentDir(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	res := call(t, f.invite, map[string]any{"agent_id": "coder-b", "task": "shared work"})
	if res.IsError || strings.Contains(res.Output, "workspace") {
		t.Fatalf("plain invite = %+v", res)
	}
	var plain *dispatchCall
	for i := range f.dispatcher.calls {
		if f.dispatcher.calls[i].agentID == "coder-b" {
			plain = &f.dispatcher.calls[i]
		}
	}
	if plain == nil || plain.workDir != repo {
		t.Fatalf("the plain worker ran in %+v, want %s", plain, repo)
	}
	if strings.Contains(plain.prompt, "Ayrı bir kopyadasın") {
		t.Fatal("the plain worker got the isolation note")
	}
	if _, found, _ := f.store.WorkspaceFor(context.Background(), f.roomID(), "coder-b"); found {
		t.Fatal("a plain worker got a workspace record")
	}
}

func TestIsolationValueMustBeWorktree(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "t", "isolation": "container"})
	if !res.IsError || !strings.Contains(res.Output, "worktree") {
		t.Fatalf("res = %+v", res)
	}
	assertNothingWritten(t, f)
}

// --- acceptance 6 ---

func TestFinalizeMakesNoCommitWithoutChanges(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "0" {
		t.Fatalf("commits ahead = %s, want 0", n)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceFinished || got.HeadSHA != w.BaseSHA {
		t.Fatalf("record = %+v", got)
	}
}

func TestFinalizeRunsNoRepositoryHook(t *testing.T) {
	repo := testRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "post-checkout"} {
		writeT(t, filepath.Join(repo, ".git", "hooks", hook), "#!/bin/sh\ntouch "+marker+"\nexit 1\n")
		if err := os.Chmod(filepath.Join(repo, ".git", "hooks", hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatalf("the invite hit a hook: %s", res.Output)
	}
	writeT(t, filepath.Join(f.workspace("coder-a").Path, "x.txt"), "x")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repository hook ran")
	}
	w := f.workspace("coder-a")
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "1" {
		t.Fatalf("commits ahead = %s", n)
	}
}

// A failed commit does not stop the result: WaitAgent still answers and says why
// (the error is on the record, WaitAgent only reads it).
func TestCommitFailureIsReportedAndTheResultStillArrives(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	writeT(t, filepath.Join(w.Path, "x.txt"), "x")
	// A lock file in the worktree's own git dir makes `git add` fail.
	gitDir := gitT(t, w.Path, "rev-parse", "--absolute-git-dir")
	writeT(t, filepath.Join(gitDir, "index.lock"), "")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err == nil {
		t.Fatal("finalize reported no error")
	}
	res := call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0})
	if res.IsError {
		t.Fatalf("the wait failed: %s", res.Output)
	}
	ws := waitWorkspaces(t, res)["coder-a"]
	if ws == nil || ws.CommitError == "" {
		t.Fatalf("workspace = %+v, want commit_error\n%s", ws, res.Output)
	}
	var out waitOut
	_ = json.Unmarshal([]byte(res.Output), &out)
	if len(out.Results) != 1 || out.Results[0].Status != WaitOK {
		t.Fatalf("results = %+v, want the result delivered as ok", out.Results)
	}
	if len(ws.CommitError) > 300 {
		t.Fatalf("commit_error is %d bytes, want a short text", len(ws.CommitError))
	}
	// WaitAgent only reads: with the lock gone it still shows the error, and the
	// work is committed by the next turn end, not by the report.
	if err := os.Remove(filepath.Join(gitDir, "index.lock")); err != nil {
		t.Fatal(err)
	}
	ws = waitWorkspaces(t, call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0}))["coder-a"]
	if ws == nil || ws.CommitError == "" || ws.CommitsAhead != 0 {
		t.Fatalf("the report committed or lost the error: %+v", ws)
	}
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	ws = waitWorkspaces(t, call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0}))["coder-a"]
	if ws == nil || ws.CommitError != "" || ws.CommitsAhead != 1 {
		t.Fatalf("after the next turn end: %+v", ws)
	}
}

// --- state when a worker is dispatched again ---

func TestMentionRedispatchRunsInTheWorktreeAndReactivatesIt(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if f.workspace("coder-a").State != room.WorkspaceFinished {
		t.Fatal("not finished")
	}
	f.dispatcher.calls = nil
	// The parent mentions the worker: the dispatch must run in its worktree.
	if _, err := PostToRoomAndDispatchTurnWithAgents(context.Background(), f.store, f.dispatcher, nil, nil,
		f.roomID(), "boss", repo, "@coder-a one more thing", ""); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatcher.calls) != 1 || f.dispatcher.calls[0].workDir != w.Path {
		t.Fatalf("mention dispatch = %+v, want the worktree %s", f.dispatcher.calls, w.Path)
	}
	// The seat is taken when the turn really starts, not when it is dispatched:
	// a dispatch that fails before the turn holds none.
	if f.workspace("coder-a").State != room.WorkspaceFinished {
		t.Fatal("the dispatch alone took the seat")
	}
	turn := mustBeginWorkerTurn(t, context.Background(), f.store, room.SessionIDFor(f.roomID(), "coder-a"))
	if f.workspace("coder-a").State != room.WorkspaceActive {
		t.Fatal("the worktree was not reactivated when the turn started")
	}
	turn.End()
	// A user message mentioning the worker takes the same path.
	f.dispatcher.calls = nil
	if _, err := PostToRoomAndDispatchWithAgents(context.Background(), f.store, f.dispatcher, nil, nil,
		f.roomID(), room.CallerUser, repo, "@coder-a from the user"); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatcher.calls) != 1 || f.dispatcher.calls[0].workDir != w.Path {
		t.Fatalf("user dispatch = %+v", f.dispatcher.calls)
	}
	// A mention of a worker without a record keeps the sender's dir.
	other := newIsoFixture(t, repo, "coder-b")
	if res := call(t, other.invite, map[string]any{"agent_id": "coder-b", "task": "plain"}); res.IsError {
		t.Fatal(res.Output)
	}
	other.dispatcher.calls = nil
	if _, err := PostToRoomAndDispatchTurnWithAgents(context.Background(), other.store, other.dispatcher, nil, nil,
		other.roomID(), "boss", repo, "@coder-b hi", ""); err != nil {
		t.Fatal(err)
	}
	if len(other.dispatcher.calls) != 1 || other.dispatcher.calls[0].workDir != repo {
		t.Fatalf("plain mention = %+v", other.dispatcher.calls)
	}
}

func normJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A directory the gateway's rules refuse (outside the allowed roots) is an
// explicit error and the worktree just made is taken back: no room, no
// membership, no worktree, no branch.
func TestRefusedWorktreeDirIsRolledBack(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	f.invite.worktrees.ValidateDir = func(string) (string, error) { return "", os.ErrPermission }
	res := f.inviteIso("coder-a")
	if !res.IsError || !strings.Contains(res.Output, "kabul edilmedi") {
		t.Fatalf("res = %+v", res)
	}
	if rooms, _ := f.store.ListRooms(context.Background(), 0); len(rooms) != 0 {
		t.Fatalf("rooms = %+v", rooms)
	}
	if out := gitT(t, repo, "branch", "--list", "amadeus/*"); out != "" {
		t.Fatalf("a worker branch survived: %q", out)
	}
	if out := gitT(t, repo, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 1 {
		t.Fatalf("worktrees: %s", out)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.cfg.BaseDir, "workers")); len(entries) != 0 {
		t.Fatalf("worktree dirs left: %v", entries)
	}
}
