package engine

import (
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func TestReportFindingsOnlyWhereItIsSet(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	for _, on := range []bool{true, false} {
		req := Request{SessionID: "s", AgentID: "hera", WorkDir: t.TempDir(), Findings: on}
		native, err := d.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		bridge, err := d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		for name, r := range map[string]*tools.Registry{"native": native.Registry, "bridge": bridge.Registry} {
			if _, ok := r.Get(tools.ToolReportFindings); ok != on {
				t.Errorf("%s, Findings %v: offered %v", name, on, ok)
			}
		}
	}
}
