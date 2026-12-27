package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/browser"
	"amadeus/internal/harness/tools"
)

func browserOn(t *testing.T, f *sharedTasksFixture, dir string) {
	t.Helper()
	s := browser.New(browser.Config{Dir: dir})
	t.Cleanup(s.Close)
	f.d.Browser = &BrowserDeps{Service: s, Dir: dir}
}

// H9.1a: the main chat only. With -browser off the lists are byte for byte what
// they were: TestLSPOffKeepsEverySchemaByteForByte runs without it.
func TestBrowserOnlyInTheMainChat(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	workflowOn(f)
	browserOn(t, f, t.TempDir())
	for _, k := range sharedTasksKinds() {
		want := k.name == "native-main" || k.name == "native-main-task-tools" || k.name == "bridge-main"
		if got := slices.Contains(namesOf(f.registryOf(t, k)), tools.ToolBrowser); got != want {
			t.Fatalf("%s: Browser present=%v, want %v", k.name, got, want)
		}
		if got := slices.Contains(namesOf(f.registryOf(t, k)), tools.ToolBrowserAct); got != want {
			t.Fatalf("%s: BrowserAct present=%v, want %v", k.name, got, want)
		}
	}
	// A main chat's sub-agent, by the gateway's word for it (H9.1f), in both
	// engines; its cards reach the person though it is no turn they read.
	for _, name := range []string{"native-worker", "bridge-worker"} {
		k := kindNamed(t, name)
		plain := k.req
		k.req = func(f *sharedTasksFixture) Request { r := plain(f); r.SubagentBrowser = true; return r }
		names := namesOf(f.registryOf(t, k))
		if !slices.Contains(names, tools.ToolBrowser) || !slices.Contains(names, tools.ToolBrowserAct) {
			t.Fatalf("%s: no browser for a sub-agent: %v", name, names)
		}
	}
	worker := kindNamed(t, "bridge-worker").req(f)
	worker.SubagentBrowser = true
	b0, err := f.d.BuildBridge(worker)
	if err != nil {
		t.Fatal(err)
	}
	if browserCard(b0, worker) == nil {
		t.Fatal("a sub-agent's step has no card")
	}
	worker.SubagentBrowser = false
	if browserCard(b0, worker) != nil {
		t.Fatal("a card where nobody reads")
	}
	req := f.seatWorker(t, "explore-aaaa111111")
	req.SubagentBrowser = true // even then
	f.d.Explore.Web = true
	for _, web := range []bool{false, true} {
		req.ExploreWeb = web
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(b.Registry.Names(), tools.ToolBrowser) || slices.Contains(b.Registry.Names(), tools.ToolBrowserAct) {
			t.Fatalf("search worker (web=%v) has Browser", web)
		}
	}
	// It only looks: plan mode keeps it, and it needs no file access.
	req = kindNamed(t, "bridge-main").req(f)
	req.PlanMode, req.FilesystemAccess = true, agents.FilesystemAccessNone
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Registry.Names(), tools.ToolBrowser) {
		t.Fatal("Browser missing in plan mode")
	}
	if slices.Contains(b.Registry.Names(), tools.ToolBrowserAct) {
		t.Fatal("BrowserAct in plan mode")
	}
	scripts, _, err := f.d.workflowRegistry(kindNamed(t, "native-main").req(f), f.wd)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(scripts.Names(), tools.ToolBrowser) || slices.Contains(scripts.Names(), tools.ToolBrowserAct) {
		t.Fatal("a script can call Browser")
	}
}

func TestBrowserManagedDirectoryIsProtected(t *testing.T) {
	f := newSharedTasksFixture(t)
	dir := filepath.Join(f.wd, "tarayici")
	browserOn(t, f, dir)
	wd, err := f.d.sessionWorkdir(kindNamed(t, "native-main").req(f))
	if err != nil {
		t.Fatal(err)
	}
	if !wd.ProtectedStatePath(filepath.Join(dir, "manifest.json")) {
		t.Fatal("the approval gate would not see a Bash write there")
	}
}

// H9.1c-2: a session without files gives none and takes none; one that only
// reads takes none.
func TestBrowserFilesFollowTheFileAccess(t *testing.T) {
	f := newSharedTasksFixture(t)
	browserOn(t, f, t.TempDir())
	for _, c := range []struct {
		access     agents.FilesystemAccess
		give, take bool
	}{{agents.FilesystemAccessNone, false, false}, {agents.FilesystemAccessReadOnly, true, false}, {agents.FilesystemAccessWorkspaceRW, true, true}} {
		var sent []tools.FileDelivery
		req := kindNamed(t, "bridge-main").req(f)
		req.FilesystemAccess, req.Files = c.access, fileHost("chat-1", true, &sent)
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		h := f.d.browserActHost(b, req)
		if give, take := h.Workdir != nil && h.Files != nil && h.Files.CheckRead != nil, h.Workdir != nil && h.Save && h.CheckWrite != nil; give != c.give || take != c.take {
			t.Errorf("%s: gives %v, takes %v", c.access, give, take)
		}
		if h.Files != nil && (h.Files.Publish != nil || h.Files.Store != nil) {
			t.Error("it can publish")
		}
	}
}

// H9.1d-2: a bot the person closed the browser to has no such tool, and every
// agent's WebFetch keeps to the closed sites.
func TestBrowserRulesInTheRegistry(t *testing.T) {
	f := newSharedTasksFixture(t)
	browserOn(t, f, t.TempDir())
	req := kindNamed(t, "bridge-main").req(f)
	if err := f.d.Browser.Service.AllowAgent(req.AgentID, false); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Browser.Service.BlockSite("ornek.com", true); err != nil {
		t.Fatal(err)
	}
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(b.Registry.Names(), tools.ToolBrowser) || slices.Contains(b.Registry.Names(), tools.ToolBrowserAct) {
		t.Fatal("the browser is there")
	}
	fetch, _ := b.Registry.Get(tools.ToolWebFetch)
	if r := fetch.Execute(context.Background(), json.RawMessage(`{"url":"https://sube.ornek.com/x"}`)); !r.IsError || !strings.Contains(r.Output, "kapattı") {
		t.Fatal(r.Output)
	}
}

// Closed between the two registrations: the tool that is left is refused.
func TestBrowserClosedWhileTheTurnIsBuilt(t *testing.T) {
	f := newSharedTasksFixture(t)
	browserOn(t, f, t.TempDir())
	req := kindNamed(t, "bridge-main").req(f)
	registry := tools.NewRegistry()
	f.d.registerBrowser(registry, req)
	if err := f.d.Browser.Service.AllowAgent(req.AgentID, false); err != nil {
		t.Fatal(err)
	}
	f.d.registerBrowserAct(Bridge{Registry: registry}, req)
	left, _ := registry.Get(tools.ToolBrowser)
	if r := left.Execute(context.Background(), json.RawMessage(`{"action":"open","url":"https://ornek.com"}`)); !r.IsError || !strings.Contains(r.Output, "bu bota") {
		t.Fatal(r.Output)
	}
}
