package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H7.3d-1, engine side: Artifact exists only where Request.Artifacts is set,
// right before SendFileToUser, bound to the session's Workdir and gate.

func artifactHost(sessionID string, person bool, shown *[]tools.Artifact) *tools.ArtifactHost {
	return &tools.ArtifactHost{SessionID: sessionID, Person: person, Limiter: &tools.ArtifactLimiter{},
		Snapshot: fileHost(sessionID, person, nil).Snapshot,
		Classify: func(string, *os.File) error { return nil },
		Check:    func(string) error { return nil },
		Store: func(_, _ string, body io.Reader) (tools.StoredArtifact, error) {
			n, err := io.Copy(io.Discard, body)
			return tools.StoredArtifact{ArtifactID: "art_1", Version: 1, AttachmentID: "a", Size: n}, err
		},
		Publish: func(_ context.Context, a tools.Artifact) error {
			*shown = append(*shown, a)
			return nil
		}}
}

func TestArtifactOnlyWhereItsHostIsSet(t *testing.T) {
	none := nativeAgent("none", "ollama")
	none.FilesystemAccess = agents.FilesystemAccessNone
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama"), none})
	var sent []tools.FileDelivery
	var shown []tools.Artifact
	req := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Goals: &tools.GoalHost{SessionID: "chat-1"},
		Notices: &tools.NoticeHost{SessionID: "chat-1"}, Files: fileHost("chat-1", true, &sent), Artifacts: artifactHost("chat-1", true, &shown)}
	registry := func(req Request, bridge bool) *tools.Registry {
		t.Helper()
		if bridge {
			b, err := d.BuildBridge(req)
			if err != nil {
				t.Fatal(err)
			}
			return b.Registry
		}
		b, err := d.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		return b.Registry
	}
	for _, bridge := range []bool{false, true} {
		with := registry(req, bridge)
		names := registryNames(with)
		n := len(names)
		if got := strings.Join(names[n-7:n-4], ","); got != "Artifact,SendFileToUser,NotifyUser" {
			t.Fatalf("bridge %v: tools %v", bridge, names)
		}
		headless, plain, closed := req, req, req
		headless.Artifacts = artifactHost("chat-1", false, &shown)
		plain.Artifacts = nil
		closed.AgentID, closed.FilesystemAccess = "none", agents.FilesystemAccessNone
		if !bytes.Equal(mustJSON(t, with.Schemas()), mustJSON(t, registry(headless, bridge).Schemas())) {
			t.Fatal("the host changed the tool definitions")
		}
		if got := registryNames(registry(plain, bridge)); strings.Join(got, ",") != strings.Join(append(append([]string{}, names[:n-7]...), names[n-6:]...), ",") {
			t.Fatalf("Artifact changed the other tools: %v", got)
		}
		if _, ok := registry(closed, bridge).Get(tools.ToolArtifact); ok {
			t.Fatal("an agent with no file tools has Artifact")
		}
	}
}

// Fix round 1: a registered tool with a ShownInput is known by name too, where
// a call is shown without the registry (tools.ShownCallInput).
func TestShownInputToolsAreAllByName(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	var sent []tools.FileDelivery
	var shown []tools.Artifact
	b, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Goals: &tools.GoalHost{SessionID: "chat-1"},
		Notices: &tools.NoticeHost{SessionID: "chat-1"}, Files: fileHost("chat-1", true, &sent), Artifacts: artifactHost("chat-1", true, &shown)})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, name := range registryNames(b.Registry) {
		tool, _ := b.Registry.Get(name)
		if _, ok := tool.(tools.ShownInputTool); !ok {
			continue
		}
		found++
		in := json.RawMessage(`{"uydurma":"GOVDE"}`)
		if got, want := string(tools.ShownCallInput(name, in)), string(tools.ShownInput(tool, in)); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if found != 3 {
		t.Errorf("%d tools with a ShownInput", found)
	}
}

// Every mode: a page goes without a card; a file outside the root and a page
// holding a private key open a once-only one each time; a turn nobody reads is
// refused those. The person's Read rules hold for path and not for html.
func TestArtifactThroughTheSessionGate(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, outside := filepath.Join(base, "work"), filepath.Join(base, "other", "b.html")
	for _, path := range []string{filepath.Join(wd, "a.html"), outside} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("<p>a</p>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rules := filepath.Join(t.TempDir(), approval.RulesFileName)
	if err := os.WriteFile(rules, []byte(`{"version":1,"rules":[{"id":"no-read","tool":"Read","decision":"deny","reason":"okuma yok"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		for _, person := range []bool{true, false} {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			d.AllowedWorkdirRoots = []string{base}
			var cards []approval.Request
			d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
				cards = append(cards, r)
				return approval.DecisionAlways, nil
			})
			var shown []tools.Artifact
			call := func(field, value string) tools.Result {
				t.Helper()
				host := artifactHost("chat-1", person, &shown)
				// The chat's order is the host's: held once for what is published
				// and not at all for what is refused.
				taken, held, before := 0, false, len(shown)
				host.Order = func(context.Context) (func(), error) {
					taken, held = taken+1, true
					return func() { held = false }, nil
				}
				defer func() {
					if taken != len(shown)-before || held {
						t.Fatalf("%q %s: the order taken %d times for %d versions, held %v", mode, field, taken, len(shown)-before, held)
					}
				}()
				b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, ApprovalMode: mode, Artifacts: host})
				if err != nil {
					t.Fatal(err)
				}
				in, _ := json.Marshal(map[string]any{"action": "publish", "title": "Rapor", field: value})
				c := tools.Call{ID: "c", Name: tools.ToolArtifact, Input: in}
				if out := b.Gate.Evaluate(context.Background(), "chat-1", "ap", c); !out.Allowed || len(out.Request.Summary) != 0 {
					t.Fatalf("%q: the gate %+v", mode, out)
				}
				return b.Registry.Dispatch(context.Background(), c)
			}
			if a, b := call("html", "<p>a</p>"), call("path", "a.html"); a.IsError || b.IsError || len(cards) != 0 {
				t.Fatalf("%q: %+v, %+v, cards %d", mode, a, b, len(cards))
			}
			for i, c := range [][2]string{{"path", outside}, {"path", outside}, {"html", "-----BEGIN PRIVATE " + "KEY-----"}} {
				res := call(c[0], c[1])
				if !person {
					if !res.IsError || len(cards) != 0 {
						t.Fatalf("%q with nobody to ask: %+v, cards %d", mode, res, len(cards))
					}
					continue
				}
				if res.IsError || len(cards) != i+1 || !approval.OnceOnly(cards[i]) || cards[i].Rule != approval.ArtifactRule {
					t.Fatalf("%q %v: %+v, cards %+v", mode, c, res, cards)
				}
			}
			d.Rules = approval.NewRuleSet(rules, nil)
			if a, b := call("path", "a.html"), call("html", "<p>a</p>"); !a.IsError || !strings.Contains(a.Output, "no-read") || b.IsError {
				t.Fatalf("under a Read deny rule: %+v, %+v", a, b)
			}
		}
	}
}
