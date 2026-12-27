package engine

import (
	"encoding/json"
	"slices"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/tools"
)

// H3.5a: the web search worker in the engine: its registry, its account rule and
// the main chat's Explore schema with the gateway's -explore-web off and on.

func schemaOf(t *testing.T, r *tools.Registry, name string) tools.Schema {
	t.Helper()
	for _, s := range r.Schemas() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("%s şeması yok", name)
	return tools.Schema{}
}

func hasProperty(t *testing.T, s tools.Schema, prop string) bool {
	t.Helper()
	var p struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(s.Parameters, &p); err != nil {
		t.Fatal(err)
	}
	_, ok := p.Properties[prop]
	return ok
}

func exploreWebOn(f *sharedTasksFixture) {
	f.d.Explore = &ExploreDeps{Gate: tools.NewExploreGate(), Dispatcher: noExploreDispatch{}, Web: true}
}

func (f *sharedTasksFixture) seatWebWorker(t *testing.T, id string) Request {
	t.Helper()
	req := f.seatWorker(t, id)
	req.ExploreWeb = true
	// A web worker runs on a Claude account over the CLI bridge.
	if _, ok := f.d.Accounts.Resolve("claude-1"); !ok {
		if err := f.d.Accounts.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: "claude", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	req.AccountID, req.Model = "claude-1", "claude-haiku-5-5"
	return req
}

func TestExploreWebWorkerHoldsOnlyWebFetchAndReturnResult(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreWebOn(f)
	req := f.seatWebWorker(t, "explore-cccc333333")
	want := tools.ExploreWebWorkerToolNames()
	slices.Sort(want)
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Clone(b.Registry.Names())
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("web işçisi araçları %v, beklenen %v", got, want)
	}
	for _, banned := range []string{tools.ToolRead, tools.ToolGrep, tools.ToolGlob, tools.ToolCodeGraph, tools.ToolBash, tools.ToolExplore} {
		if slices.Contains(got, banned) {
			t.Fatalf("web işçisinde %s var", banned)
		}
	}
}

func TestExploreWebMarkIsIgnoredWithWebOff(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f) // Web false
	req := f.seatWebWorker(t, "explore-dddd444444")
	if f.d.ExploreWebWorker(req) {
		t.Fatal("-explore-web kapalıyken web işçisi kabul edildi")
	}
	if _, _, _, err := f.d.Resolve(req); err == nil {
		t.Fatal("-explore-web kapalıyken web turu proje araması gibi çözüldü")
	}
	exploreWebOn(f)
	if !f.d.ExploreWebWorker(req) {
		t.Fatal("web işçisi kabul edilmedi")
	}
	plain := req
	plain.ExploreWeb = false
	if f.d.ExploreWebWorker(plain) {
		t.Fatal("proje işçisi web sayıldı")
	}
	notWorker := req
	notWorker.ExploreWorker = false
	if f.d.ExploreWebWorker(notWorker) {
		t.Fatal("işaretsiz istek web işçisi sayıldı")
	}
}

func TestExploreWebWorkerResolvesOnlyAClaudeCLIAccount(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreWebOn(f)
	req := f.seatWebWorker(t, "explore-eeee555555")
	// The local account of the fixture: fine for a project worker, never for a web one.
	req.AccountID, req.Model = "ollama-1", "qwen3:8b"
	if _, _, _, err := f.d.Resolve(req); err == nil {
		t.Fatal("web işçisi yerel hesapla çözüldü")
	}
	project := req
	project.ExploreWeb = false
	if _, _, _, err := f.d.Resolve(project); err != nil {
		t.Fatalf("proje işçisi yerel hesapla çözülmeliydi: %v", err)
	}
	req.AccountID, req.Model = "claude-1", "claude-haiku-5-5"
	_, account, mode, err := f.d.Resolve(req)
	if err != nil || account.ID != "claude-1" || mode == "" {
		t.Fatalf("Claude hesabı çözülmedi: %v", err)
	}
}

func TestExploreWebMainChatSchema(t *testing.T) {
	// Off: the tool's schema is exactly what it was.
	f := newSharedTasksFixture(t)
	exploreOn(f)
	k := kindNamed(t, "native-main")
	off := schemaOf(t, f.registryOf(t, k), tools.ToolExplore)
	if hasProperty(t, off, "where") {
		t.Fatal("-explore-web kapalıyken şemada where var")
	}
	// On: where is there.
	g := newSharedTasksFixture(t)
	exploreWebOn(g)
	on := schemaOf(t, g.registryOf(t, k), tools.ToolExplore)
	if !hasProperty(t, on, "where") {
		t.Fatal("-explore-web açıkken şemada where yok")
	}
}
