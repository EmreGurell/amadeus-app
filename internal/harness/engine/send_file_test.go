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

// H7.3c-1, engine side: SendFileToUser exists only where Request.Files is set,
// right before NotifyUser, bound to the session's Workdir and gate.

func fileHost(sessionID string, person bool, sent *[]tools.FileDelivery) *tools.FileHost {
	return &tools.FileHost{SessionID: sessionID, Person: person, Limiter: &tools.FileLimiter{},
		Snapshot: func() (*os.File, error) {
			f, err := os.CreateTemp("", "send-file-test")
			if err != nil {
				return nil, err
			}
			return f, os.Remove(f.Name())
		},
		Classify: func(string, *os.File) error { return nil },
		Store: func(name string, body io.Reader) (tools.SentFile, error) {
			n, err := io.Copy(io.Discard, body)
			return tools.SentFile{AttachmentID: "a", Name: name, Size: n}, err
		},
		Publish: func(_ context.Context, d tools.FileDelivery) error {
			*sent = append(*sent, d)
			return nil
		}}
}

func TestSendFileOnlyWhereFilesAreSet(t *testing.T) {
	none := nativeAgent("none", "ollama")
	none.FilesystemAccess = agents.FilesystemAccessNone
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama"), none})
	wd := t.TempDir()
	var sent []tools.FileDelivery
	req := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		Goals: &tools.GoalHost{SessionID: "chat-1"}, Notices: &tools.NoticeHost{SessionID: "chat-1"}, Files: fileHost("chat-1", true, &sent)}
	native, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	names := registryNames(native.Registry)
	if got := strings.Join(names[len(names)-8:], ","); got != "SendFileToUser,NotifyUser,CreateGoal,GetGoal,UpdateGoal,SetGoalBudget,EnterPlanMode,ExitPlanMode" {
		t.Fatalf("last native tools %s", got)
	}
	// The definition is the same with a person or without one.
	headless := req
	headless.Files = fileHost("chat-1", false, &sent)
	other, err := d.Build(headless)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(t, native.Registry.Schemas()), mustJSON(t, other.Registry.Schemas())) {
		t.Fatal("the file host changed the tool definitions")
	}

	req.PlanSwitch = false
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	names = registryNames(bridge.Registry)
	if got := strings.Join(names[len(names)-6:], ","); got != "SendFileToUser,NotifyUser,CreateGoal,GetGoal,UpdateGoal,SetGoalBudget" {
		t.Fatalf("last bridge tools %s", got)
	}
	plain := req
	plain.Files = nil
	without, err := d.BuildBridge(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(registryNames(without.Registry), ",") != strings.Join(append(append([]string{}, names[:len(names)-6]...), names[len(names)-5:]...), ",") {
		t.Fatal("SendFileToUser changed the bridge's other tools")
	}

	// An agent with no file tools does not get this one either.
	closed := req
	closed.AgentID, closed.FilesystemAccess = "none", agents.FilesystemAccessNone
	noFiles, err := d.BuildBridge(closed)
	if err != nil {
		t.Fatal(err)
	}
	closedNative, err := d.Build(closed)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*tools.Registry{without.Registry, noFiles.Registry, closedNative.Registry} {
		if _, ok := r.Get(tools.ToolSendFileToUser); ok {
			t.Fatal("a session that should not have it has SendFileToUser")
		}
	}
}

// Every mode, plan mode included: a file in the root goes without a card, one
// outside it opens a card each time, an environment or secret file neither; a
// turn nobody reads is refused what needs a card.
func TestSendFileThroughTheSessionGate(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, outside := filepath.Join(base, "work"), filepath.Join(base, "other")
	for path, content := range map[string]string{"work/a.txt": "a", "work/.env": "A=1", "work/.ssh/config": "x", "other/b.txt": "bb"} {
		path = filepath.Join(base, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, person := range []bool{true, false} {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			d.AllowedWorkdirRoots = []string{base}
			var cards []approval.Request
			d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
				cards = append(cards, r)
				return approval.DecisionAlways, nil
			})
			var sent []tools.FileDelivery
			b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, ApprovalMode: mode, Files: fileHost("chat-1", person, &sent)})
			if err != nil {
				t.Fatal(err)
			}
			call := func(path string) tools.Result {
				in, _ := json.Marshal(map[string]any{"paths": []string{path}})
				c := tools.Call{ID: "c", Name: tools.ToolSendFileToUser, Input: in}
				out := b.Gate.Evaluate(context.Background(), "chat-1", "ap", c)
				if !out.Allowed {
					t.Fatalf("%q: the gate stopped the call: %+v", mode, out)
				}
				return b.Registry.Dispatch(context.Background(), c)
			}
			// Relative: to the session's working directory.
			if res := call("a.txt"); res.IsError || len(cards) != 0 {
				t.Fatalf("%q in the root: %+v, cards %d", mode, res, len(cards))
			}
			for _, path := range []string{".env", ".ssh/config", "/etc/hosts"} {
				if res := call(path); !res.IsError || len(cards) != 0 {
					t.Fatalf("%q %s: %+v, cards %d", mode, path, res, len(cards))
				}
			}
			for i := 1; i <= 2; i++ {
				res := call(filepath.Join(outside, "b.txt"))
				if !person {
					if !res.IsError || len(cards) != 0 {
						t.Fatalf("%q with nobody to ask: %+v, cards %d", mode, res, len(cards))
					}
					continue
				}
				if res.IsError || len(cards) != i || !approval.OnceOnly(cards[i-1]) || !strings.Contains(cards[i-1].Summary, filepath.Join(outside, "b.txt")+" (boyut bilinmiyor)") {
					t.Fatalf("%q outside, send %d: %+v, cards %+v", mode, i, res, cards)
				}
			}
			if want := map[bool]int{true: 3, false: 1}[person]; len(sent) != want {
				t.Fatalf("%q sent %d, want %d", mode, len(sent), want)
			}
		}
	}
}

// Fix round 1, finding 1, through the real gate: under a Read ask rule, and
// for a name that looks like a secret's, a turn nobody reads gets the same
// answer whether the file is there, is not, or is a link out of the folder; a
// person is asked in each case.
func TestSendFileAskRuleHidesWhatIsThere(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd := filepath.Join(base, "work")
	for path, content := range map[string]string{"work/rapor-1.txt": "a", "work/secret.1": "a", "other/b.txt": "b"} {
		path = filepath.Join(base, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []string{"rapor-2.txt", "secret.2"} {
		if err := os.Symlink(filepath.Join(base, "other", "b.txt"), filepath.Join(wd, link)); err != nil {
			t.Fatal(err)
		}
	}
	rules := filepath.Join(t.TempDir(), approval.RulesFileName)
	if err := os.WriteFile(rules, []byte(`{"version":1,"rules":[{"id":"ask-read","tool":"Read","decision":"ask","reason":"sor"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		rules bool
		// there, a link out of the folder, missing
		paths [3]string
	}{
		{"ask rule", true, [3]string{"rapor-1.txt", "rapor-2.txt", "rapor-3.txt"}},
		{"secret name", false, [3]string{"secret.1", "secret.2", "secret.3"}},
	} {
		for _, person := range []bool{false, true} {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			d.AllowedWorkdirRoots = []string{base}
			audit := filepath.Join(t.TempDir(), "audit.jsonl")
			d.AuditPath = audit
			if tc.rules {
				d.Rules = approval.NewRuleSet(rules, nil)
			}
			cards := 0
			d.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
				cards++
				return approval.DecisionOnce, nil
			})
			var sent []tools.FileDelivery
			b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, ApprovalMode: agents.ApprovalModeFullAuto, Files: fileHost("chat-1", person, &sent)})
			if err != nil {
				t.Fatal(err)
			}
			first := ""
			for i, path := range tc.paths {
				in, _ := json.Marshal(map[string]any{"paths": []string{path}})
				res := b.Registry.Dispatch(context.Background(), tools.Call{ID: "c", Name: tools.ToolSendFileToUser, Input: in})
				if person {
					if cards != i+1 || res.IsError != (i > 0) {
						t.Fatalf("%s, %s: %+v, cards %d", tc.name, path, res, cards)
					}
					continue
				}
				// Nor does the audit tell one from another: nothing was looked at.
				if log, err := os.ReadFile(audit); err == nil && strings.Contains(string(log), path) {
					t.Fatalf("%s, %s: the path policy looked at it: %s", tc.name, path, log)
				}
				text := strings.ReplaceAll(res.Output, path, "P")
				if first == "" {
					first = text
				}
				if !res.IsError || cards != 0 || text != first {
					t.Fatalf("%s, %s: %q, want %q (cards %d)", tc.name, path, text, first, cards)
				}
			}
		}
	}
}

// The person's Read rules hold for this tool (rules.json).
func TestSendFileFollowsThePersonsReadRule(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	path := filepath.Join(t.TempDir(), approval.RulesFileName)
	if err := os.WriteFile(path, []byte(`{"version":1,"rules":[{"id":"no-read","tool":"Read","decision":"deny","reason":"okuma yok"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.Rules = approval.NewRuleSet(path, nil)
	wd := t.TempDir()
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	var sent []tools.FileDelivery
	built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, ApprovalMode: agents.ApprovalModeFullAuto, Files: fileHost("chat-1", true, &sent)})
	if err != nil {
		t.Fatal(err)
	}
	res := built.Registry.Dispatch(context.Background(), tools.Call{ID: "c", Name: tools.ToolSendFileToUser, Input: json.RawMessage(`{"paths":["a.txt"]}`)})
	if !res.IsError || !strings.Contains(res.Output, "no-read") || len(sent) != 0 {
		t.Fatalf("%+v, sent %d", res, len(sent))
	}
}
