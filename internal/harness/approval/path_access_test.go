package approval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

type accessFixture struct {
	wd                        *tools.Workdir
	base, repo, first, second string
}

func newAccessFixture(t *testing.T) accessFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, repo := filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, dir := range []string{work, filepath.Join(repo, ".git"), filepath.Join(repo, "src")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	first, second := filepath.Join(repo, "src", "first.txt"), filepath.Join(repo, "second.txt")
	for _, file := range []string{first, second, filepath.Join(work, "inside.txt")} {
		if err := os.WriteFile(file, []byte("hello"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := tools.NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	return accessFixture{wd, base, repo, first, second}
}
func (f accessFixture) gate(asker Asker, opts ...Option) *Gate {
	return NewGate(asker, append(opts, WithPathAccess(f.wd))...)
}
func runAccess(t *testing.T, g *Gate, f accessFixture, c tools.Call) (Outcome, tools.Result) {
	t.Helper()
	out := g.Evaluate(context.Background(), "session", NewID(), c)
	if !out.Allowed {
		return out, out.Result
	}
	ctx, cleanup := g.CallContext(context.Background(), out.Request.ID)
	defer cleanup()
	return out, tools.NewCoreRegistry(f.wd).Dispatch(ctx, c)
}

func TestPathAccessAskAndDeny(t *testing.T) {
	for _, decision := range []Decision{DecisionOnce, DecisionSession, DecisionAlways, DecisionDeny} {
		t.Run(string(decision), func(t *testing.T) {
			f := newAccessFixture(t)
			asker := &recordingAsker{decision: decision}
			g := f.gate(asker)
			inside := call(t, "Read", map[string]any{"path": "inside.txt"})
			if out, res := runAccess(t, g, f, inside); !out.Allowed || res.IsError || asker.count() != 0 {
				t.Fatal("inside read asked or failed")
			}
			c := call(t, "Read", map[string]any{"path": f.first})
			req, ask := g.WouldAsk(c)
			if !ask || req.Tool != "fs_access" || req.Signatures[0] != "fsroot:r:"+f.repo {
				t.Fatalf("unexpected preview: %+v", req)
			}
			out, res := runAccess(t, g, f, c)
			if asker.count() != 1 || out.Allowed != (decision != DecisionDeny) || res.IsError == (decision != DecisionDeny) {
				t.Fatalf("decision %s: %+v, %+v", decision, out, res)
			}
			_, err := f.wd.Resolve(f.first)
			if (err == nil) != (decision == DecisionSession || decision == DecisionAlways) {
				t.Fatalf("scope leaked or missing: %v", err)
			}
			if decision == DecisionSession || decision == DecisionAlways {
				if out, res := runAccess(t, g, f, call(t, "Read", map[string]any{"path": f.second})); !out.Allowed || res.IsError || asker.count() != 1 {
					t.Fatal("same repo asked again")
				}
			}
		})
	}
}

func TestPathAccessOnceIsolationAndResume(t *testing.T) {
	f := newAccessFixture(t)
	g := f.gate(DenyAll)
	c := call(t, "Write", map[string]any{"path": f.first, "content": "updated"})
	req, _ := g.WouldAsk(c)
	req.ID = NewID()
	if ok, res := g.Apply("session", req, DecisionOnce); !ok {
		t.Fatal(res.Output)
	}
	if _, err := f.wd.ResolveForCreate(f.first); err == nil {
		t.Fatal("once write leaked into shared roots")
	}
	ctx, cleanup := g.CallContext(context.Background(), req.ID)
	registry := tools.NewCoreRegistry(f.wd)
	if res := registry.Dispatch(context.Background(), c); !res.IsError {
		t.Fatal("parallel call inherited once grant")
	}
	if res := registry.Dispatch(ctx, c); res.IsError {
		t.Fatal(res.Output)
	}
	if _, err := f.wd.ForContext(ctx).Resolve(f.first); err != nil {
		t.Fatal("rw did not include read")
	}
	cleanup()
	if res := registry.Dispatch(ctx, c); !res.IsError {
		t.Fatal("completed call retained once grant")
	}
	if ok, _ := g.Apply("session", req, DecisionDeny); ok {
		t.Fatal("resume deny passed")
	}
}

func TestPathAccessStandingPermissionsAcrossTurnsAndSessions(t *testing.T) {
	for _, decision := range []Decision{DecisionSession, DecisionAlways} {
		t.Run(string(decision), func(t *testing.T) {
			f := newAccessFixture(t)
			list, err := LoadAllowlist(filepath.Join(f.base, "allowlist.json"))
			if err != nil {
				t.Fatal(err)
			}
			store := &PathSessions{}
			opts := []Option{WithAllowlist(list), WithAgentID("coder"), WithPathSession(store, "coder/session/work")}
			asker := &recordingAsker{decision: decision}
			g := f.gate(asker, opts...)
			c := call(t, "Write", map[string]any{"path": f.first, "content": "one"})
			if out, res := runAccess(t, g, f, c); !out.Allowed || res.IsError {
				t.Fatal(res.Output)
			}
			fresh, _ := tools.NewWorkdir(f.wd.Root())
			fresh.ConfigurePathAccess([]string{f.base})
			f.wd = fresh
			secondAsker := &recordingAsker{decision: DecisionDeny}
			second := f.gate(secondAsker, opts...)
			if out, res := runAccess(t, second, f, call(t, "Write", map[string]any{"path": f.second, "content": "two"})); !out.Allowed || res.IsError || secondAsker.count() != 0 {
				t.Fatal("new turn lost root grant")
			}
			fresh, _ = tools.NewWorkdir(f.wd.Root())
			fresh.ConfigurePathAccess([]string{f.base})
			f.wd = fresh
			list, err = LoadAllowlist(filepath.Join(f.base, "allowlist.json"))
			if err != nil {
				t.Fatal(err)
			}
			newSession := f.gate(secondAsker, WithAllowlist(list), WithAgentID("coder"), WithPathSession(store, "coder/new-session/work"))
			out, _ := runAccess(t, newSession, f, call(t, "Read", map[string]any{"path": f.first}))
			if out.Allowed != (decision == DecisionAlways) {
				t.Fatal("incorrect new session scope")
			}
		})
	}
}

func TestPathAccessSignatureDirection(t *testing.T) {
	for _, mode := range []string{"r", "rw"} {
		f := newAccessFixture(t)
		list, _ := LoadAllowlist("")
		if err := list.Grant("", "fsroot:"+mode+":"+f.repo, "test"); err != nil {
			t.Fatal(err)
		}
		g := f.gate(DenyAll, WithAllowlist(list))
		if out, _ := runAccess(t, g, f, call(t, "Read", map[string]any{"path": f.first})); !out.Allowed {
			t.Fatal("standing read failed")
		}
		if out, _ := runAccess(t, g, f, call(t, "Write", map[string]any{"path": f.first, "content": "write"})); out.Allowed != (mode == "rw") {
			t.Fatal("r/rw signature mismatch")
		}
	}
}

func TestPathAccessModes(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, tool := range []string{"Read", "Glob", "Grep", "Write", "Edit"} {
			t.Run(string(mode)+"/"+tool, func(t *testing.T) {
				f := newAccessFixture(t)
				asker := &recordingAsker{decision: DecisionDeny}
				g := f.gate(asker, WithApprovalMode(mode))
				c := call(t, tool, map[string]any{"path": f.first})
				_, ask := g.WouldAsk(c)
				out := g.Evaluate(context.Background(), "s", NewID(), c)
				read := tool == "Read" || tool == "Glob" || tool == "Grep"
				automatic := mode == agents.ApprovalModeFullAuto || (mode == agents.ApprovalModeAutoRisky && read)
				if out.Allowed != automatic || ask == automatic || (asker.count() == 0) != automatic {
					t.Fatal("incorrect mode")
				}
			})
		}
	}
}

func TestPathAccessFailsClosedBeforeAsking(t *testing.T) {
	for _, kind := range []string{"outside", "allowed-root", "workdir-overlap", "secrets", "nested-secrets", "home", "ssh", "root", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			f := newAccessFixture(t)
			target := f.first
			switch kind {
			case "outside":
				target = t.TempDir()
			case "allowed-root":
				target = f.base
			case "workdir-overlap":
				if err := os.Mkdir(filepath.Join(f.base, ".git"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(filepath.Join(f.repo, ".git")); err != nil {
					t.Fatal(err)
				}
			case "secrets":
				target = filepath.Join(f.repo, ".secrets")
				if err := os.Mkdir(target, 0755); err != nil {
					t.Fatal(err)
				}
			case "nested-secrets":
				if err := os.Mkdir(filepath.Join(f.repo, "src", ".secrets"), 0755); err != nil {
					t.Fatal(err)
				}
			case "home":
				target, _ = os.UserHomeDir()
			case "ssh":
				home, _ := os.UserHomeDir()
				target = filepath.Join(home, ".ssh", "missing")
			case "root":
				target = "/"
			case "symlink":
				outside := t.TempDir()
				target = filepath.Join(f.repo, "src", "escape")
				if err := os.Symlink(outside, target); err != nil {
					t.Fatal(err)
				}
			}
			asker := &recordingAsker{decision: DecisionAlways}
			g := f.gate(asker, WithApprovalMode(agents.ApprovalModeFullAuto))
			out := g.Evaluate(context.Background(), "s", NewID(), call(t, "Read", map[string]any{"path": target}))
			if out.Allowed || out.Result.Code != tools.CodeApprovalDenied || asker.count() != 0 {
				t.Fatalf("unsafe target accepted: %+v", out)
			}
			if _, ask := g.WouldAsk(call(t, "Read", map[string]any{"path": target})); ask {
				t.Fatal("unsafe target prompted")
			}
		})
	}
}

func TestPathAccessResumeRevalidatesBoundary(t *testing.T) {
	f := newAccessFixture(t)
	g := f.gate(DenyAll)
	req, _ := g.WouldAsk(call(t, "Read", map[string]any{"path": f.first}))
	req.ID = NewID()
	f.wd.ConfigurePathAccess(nil)
	if ok, res := g.Apply("s", req, DecisionAlways); ok || !strings.Contains(res.Output, "izinli köklerin dışında") {
		t.Fatal("resume bypassed boundary")
	}
	if _, err := f.wd.Resolve(f.first); err == nil {
		t.Fatal("resume failure opened root")
	}
}

func TestPathAccessFallbackAndNewDirectory(t *testing.T) {
	f := newAccessFixture(t)
	for _, name := range []string{"plain/note.txt", "new/nested/note.txt"} {
		target := filepath.Join(f.base, name)
		if name == "plain/note.txt" {
			if err := os.Mkdir(filepath.Dir(target), 0755); err != nil {
				t.Fatal(err)
			}
		}
		g := f.gate(&recordingAsker{decision: DecisionOnce})
		c := call(t, "Write", map[string]any{"path": target, "content": "new file"})
		req, ask := g.WouldAsk(c)
		if !ask || req.Signatures[0] != "fsroot:rw:"+filepath.Dir(target) {
			t.Fatal("fallback widened beyond file parent")
		}
		if out, res := runAccess(t, g, f, c); !out.Allowed || res.IsError {
			t.Fatal(res.Output)
		}
		if _, err := f.wd.Resolve(target); err == nil {
			t.Fatal("fallback once grant leaked")
		}
	}
}

func TestPathAccessOnceExecutesEveryFileTool(t *testing.T) {
	for _, name := range []string{"Read", "Glob", "Grep", "Write", "Edit"} {
		t.Run(name, func(t *testing.T) {
			f := newAccessFixture(t)
			input := map[string]any{"path": f.first}
			switch name {
			case "Glob":
				input = map[string]any{"path": f.repo, "pattern": "**/*.txt"}
			case "Grep":
				input = map[string]any{"path": f.repo, "pattern": "hello"}
			case "Write":
				input["content"] = "updated"
			case "Edit":
				input["old_string"] = "hello"
				input["new_string"] = "edited"
			}
			g := f.gate(&recordingAsker{decision: DecisionOnce})
			if out, res := runAccess(t, g, f, call(t, name, input)); !out.Allowed || res.IsError {
				t.Fatal(res.Output)
			}
			if _, err := f.wd.Resolve(f.first); err == nil {
				t.Fatal("once permission survived tool execution")
			}
		})
	}
}

func TestPathSessionsRevokeExactSignature(t *testing.T) {
	store := &PathSessions{}
	r, rw := "fsroot:r:/test", "fsroot:rw:/test"
	for _, key := range []string{"one", "two"} {
		store.grant(key, r)
		store.grant(key, rw)
	}
	store.ForgetSessionGrant(rw)
	for _, key := range []string{"one", "two"} {
		store.grant(key, rw)
		if store.allows(key, rw) || !store.allows(key, r) {
			t.Fatal("revoke changed a different mode or restored a revoked grant")
		}
	}
	g := NewGate(DenyAll, WithPathSession(store, "one"))
	if g.permitted(Request{Signatures: []string{rw}}) || !g.permitted(Request{Signatures: []string{r}}) {
		t.Fatal("incorrect permission direction")
	}
	other := &PathSessions{}
	other.grant("one", r)
	other.grant("one", rw)
	other.ForgetSessionGrant(r)
	g = NewGate(DenyAll, WithPathSession(other, "one"))
	if !g.permitted(Request{Signatures: []string{r}}) {
		t.Fatal("rw must still satisfy r")
	}
}

func TestPathAccessSecretDeniedWithoutCard(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		f := newAccessFixture(t)
		asker := &recordingAsker{decision: DecisionAlways}
		g := f.gate(asker, WithApprovalMode(mode))
		for _, tool := range []string{"Read", "Write", "Edit", "Glob", "Grep"} {
			c := call(t, tool, map[string]any{"path": filepath.Join(f.repo, ".env")})
			out := g.Evaluate(context.Background(), "session", NewID(), c)
			if out.Allowed || !out.Result.IsError || asker.count() != 0 || !strings.Contains(out.Result.Output, "gizli dosya") {
				t.Fatalf("secret target was not denied without card: %+v", out)
			}
		}
	}
}
