//go:build !windows

package engine

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

var engineJobID = regexp.MustCompile(`\bbg-[0-9a-f]{6}\b`)

func newTestJobs(t *testing.T) *tools.JobManager {
	t.Helper()
	m := tools.NewJobManagerWithLimits(tools.JobLimits{StopGrace: 200 * time.Millisecond})
	t.Cleanup(m.Close)
	return m
}

// startJob starts a job that only TaskStop (or the test's Close) ends.
func startJob(t *testing.T, r *tools.Registry) string {
	t.Helper()
	res := dispatchJSON(t, r, tools.ToolBash, map[string]any{"command": "exec sleep 600", "run_in_background": true})
	id := engineJobID.FindString(res.Output)
	if res.IsError || id == "" {
		t.Fatalf("background start = %q", res.Output)
	}
	return id
}

// followJob checks that r sees job id running and can stop it.
func followJob(t *testing.T, r *tools.Registry, id string) {
	t.Helper()
	if list := dispatchJSON(t, r, tools.ToolMonitor, map[string]any{}); !strings.Contains(list.Output, id+"  çalışıyor") {
		t.Fatalf("next turn's list = %q", list.Output)
	}
	if mon := dispatchJSON(t, r, tools.ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); mon.IsError || !strings.HasPrefix(mon.Output, id+": çalışıyor") {
		t.Fatalf("next turn's Monitor = %q", mon.Output)
	}
	if stop := dispatchJSON(t, r, tools.ToolTaskStop, map[string]any{"job_id": id}); stop.IsError || !strings.Contains(stop.Output, "durduruldu (TaskStop") {
		t.Fatalf("next turn's TaskStop = %q", stop.Output)
	}
}

func notVisible(t *testing.T, r *tools.Registry, id string) {
	t.Helper()
	if mon := dispatchJSON(t, r, tools.ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); !mon.IsError || !strings.HasPrefix(mon.Output, tools.ClassNotFound) {
		t.Fatalf("another session's Monitor = %q", mon.Output)
	}
}

// TestJobsCarryAcrossBridgeTurns: the bridge (Claude Code / Codex through
// mcp__amadeus__*) builds a fresh registry for every turn; a job started in
// one turn is followed and stopped in the next of the same session only.
func TestJobsCarryAcrossBridgeTurns(t *testing.T) {
	root, err := tools.OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &Deps{Spill: root, Jobs: newTestJobs(t)}
	work := t.TempDir()
	first, err := d.BuildBridge(Request{SessionID: "sohbet-1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(first.Registry.Names()[:9], ","); got != "Read,ReadMediaFile,Grep,Glob,Edit,Write,Bash,Monitor,TaskStop" {
		t.Fatalf("bridge registry = %s", got)
	}
	id := startJob(t, first.Registry)

	other, _ := d.BuildBridge(Request{SessionID: "sohbet-2", WorkDir: work})
	notVisible(t, other.Registry, id)

	// Deps is copied per turn by the HTTP layer (chat_stream_bridge.go).
	local := *d
	second, err := local.BuildBridge(Request{SessionID: "sohbet-1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	followJob(t, second.Registry, id)
}

// TestJobsCarryAcrossNativeTurns: the native loop builds its session per
// turn through Build; the same holds there.
func TestJobsCarryAcrossNativeTurns(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Jobs = newTestJobs(t)
	work := t.TempDir()
	first, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: work, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	id := startJob(t, first.Registry)

	other, err := d.Build(Request{SessionID: "s2", AgentID: "hera", WorkDir: work, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	notVisible(t, other.Registry, id)

	second, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: work, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	followJob(t, second.Registry, id)
}

func TestJobToolsFollowBashOnly(t *testing.T) {
	d := &Deps{Jobs: newTestJobs(t)}
	for _, access := range []agents.FilesystemAccess{agents.FilesystemAccessReadOnly, agents.FilesystemAccessNone} {
		bridge, err := d.BuildBridge(Request{SessionID: "s", WorkDir: t.TempDir(), FilesystemAccess: access})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{tools.ToolMonitor, tools.ToolTaskStop} {
			if _, ok := bridge.Registry.Get(name); ok {
				t.Fatalf("%s offered to a %s agent without Bash", name, access)
			}
		}
	}
	plain, err := (&Deps{}).BuildBridge(Request{SessionID: "s", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Registry.Get(tools.ToolMonitor); ok {
		t.Fatal("Monitor offered without a job manager")
	}
	if res := dispatchJSON(t, plain.Registry, tools.ToolBash, map[string]any{"command": "true", "run_in_background": true}); !res.IsError {
		t.Fatalf("run_in_background without a manager = %q", res.Output)
	}
}

// A session without an id gets no background jobs at all: a job it started
// could never be reached again (the next turn has no id to find it by) and
// would run until the lifetime limit. Without jobs it behaves like a session
// without a manager - and sessions without an id share nothing.
func TestNoJobsForSessionsWithoutID(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Jobs = newTestJobs(t)
	bridge, err := d.BuildBridge(Request{WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	native, err := d.Build(Request{AgentID: "hera", WorkDir: t.TempDir(), SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, reg := range []*tools.Registry{bridge.Registry, native.Registry} {
		for _, name := range []string{tools.ToolMonitor, tools.ToolTaskStop} {
			if _, ok := reg.Get(name); ok {
				t.Fatalf("%s offered to a session without an id", name)
			}
		}
		res := dispatchJSON(t, reg, tools.ToolBash, map[string]any{"command": "true", "run_in_background": true})
		if !res.IsError || !strings.Contains(res.Output, "arka plan iş yöneticisi yok") {
			t.Fatalf("run_in_background without a session id = %q", res.Output)
		}
	}
	if n := d.Jobs.Running(); n != 0 {
		t.Fatalf("%d jobs running", n)
	}
}
