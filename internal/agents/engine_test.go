package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExistingAgentsKeepTodaysBehavior is the compatibility guarantee: an
// agents.yaml with no engine field anywhere must load and keep running on the
// CLI exactly as before.
func TestExistingAgentsKeepTodaysBehavior(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.yaml")
	yaml := `agents:
  - id: hera
    name: Hera
    persona: "Eğlenceli, meraklı"
    task: "Kod yazma"
    brand: claude
    extra_args: ["--permission-mode", "acceptEdits"]
  - id: crook
    name: Crook
    brand: ollama
    account_id: ollama-qwen3-8b
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := Load(path)
	if err != nil {
		t.Fatalf("existing agents.yaml no longer loads: %v", err)
	}

	hera, _ := table.Resolve("hera")
	if hera.Engine != EngineAuto {
		t.Fatalf("Engine = %q, want the zero value for an agent with no engine field", hera.Engine)
	}
	// A claude subscription account cannot drive the native engine, so this
	// agent must keep running exactly where it runs today.
	if got := hera.EffectiveEngine(false); got != EngineCLI {
		t.Fatalf("EffectiveEngine(false) = %q, want %q", got, EngineCLI)
	}
}

func TestEffectiveEngineDerivation(t *testing.T) {
	cases := []struct {
		name          string
		explicit      EngineMode
		accountNative bool
		want          EngineMode
	}{
		{"auto + account cannot go native", EngineAuto, false, EngineCLI},
		{"auto + account can go native", EngineAuto, true, EngineNative},
		{"explicit cli wins over a native-capable account", EngineCLI, true, EngineCLI},
		{"explicit native wins over derivation", EngineNative, false, EngineNative},
		{"explicit bridge is never derived, only chosen", EngineBridge, true, EngineBridge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := Agent{ID: "x", Name: "X", Brand: "claude", Engine: tc.explicit}
			if got := a.EffectiveEngine(tc.accountNative); got != tc.want {
				t.Fatalf("EffectiveEngine(%v) = %q, want %q", tc.accountNative, got, tc.want)
			}
		})
	}
}

// TestBridgeIsNeverDerived pins the conservative rule: bridge changes how
// tools reach the model, so it is opted into rather than inferred. Deriving it
// would silently change the behavior of every existing claude agent.
func TestBridgeIsNeverDerived(t *testing.T) {
	a := Agent{ID: "x", Name: "X", Brand: "claude"}

	for _, native := range []bool{true, false} {
		if got := a.EffectiveEngine(native); got == EngineBridge {
			t.Fatalf("EffectiveEngine(%v) derived bridge; it must be explicit", native)
		}
	}
}

func TestEngineValidation(t *testing.T) {
	valid := []EngineMode{EngineAuto, EngineCLI, EngineNative, EngineBridge}
	for _, m := range valid {
		if !ValidEngine(m) {
			t.Fatalf("ValidEngine(%q) = false", m)
		}
		if err := validate(Agent{ID: "x", Name: "X", Brand: "claude", Engine: m}); err != nil {
			t.Fatalf("validate with engine %q: %v", m, err)
		}
	}

	if ValidEngine("harness") {
		t.Fatal("ValidEngine accepted an unknown mode")
	}
	err := validate(Agent{ID: "x", Name: "X", Brand: "claude", Engine: "harness"})
	if err == nil || !strings.Contains(err.Error(), "bilinmeyen engine") {
		t.Fatalf("validate with a bogus engine = %v, want a clear rejection", err)
	}
}

func TestEngineLoadsFromYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.yaml")
	yaml := `agents:
  - id: crook
    name: Crook
    brand: ollama
    engine: native
  - id: hera
    name: Hera
    brand: claude
    engine: bridge
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	crook, _ := table.Resolve("crook")
	if crook.Engine != EngineNative {
		t.Fatalf("crook.Engine = %q, want native", crook.Engine)
	}
	hera, _ := table.Resolve("hera")
	if hera.Engine != EngineBridge {
		t.Fatalf("hera.Engine = %q, want bridge", hera.Engine)
	}
}

func TestLoadRejectsBogusEngine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.yaml")
	yaml := `agents:
  - id: x
    name: X
    brand: claude
    engine: turbo
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	// Rejecting at load time beats discovering it at run time, where it would
	// look like an agent quietly ignoring its configuration.
	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted an unknown engine value")
	}
}

// TestUpdatePreservesEngine is the 2026-09-01 regression shape applied to this
// field: a read-modify-write cycle must not silently move an agent to another
// engine.
func TestUpdatePreservesEngine(t *testing.T) {
	table := New()
	if err := table.Add(Agent{
		ID: "crook", Name: "Crook", Brand: "ollama",
		Engine: EngineNative, AccountID: "ollama-qwen3-8b", AllowLocalFallback: true,
	}); err != nil {
		t.Fatal(err)
	}

	current, _ := table.Resolve("crook")
	current.Persona = "Güncellendi"
	if err := table.Update("crook", current); err != nil {
		t.Fatalf("Update: %v", err)
	}

	got, _ := table.Resolve("crook")
	if got.Engine != EngineNative {
		t.Fatalf("Engine = %q after update, want native preserved", got.Engine)
	}
	if got.AccountID != "ollama-qwen3-8b" || !got.AllowLocalFallback {
		t.Fatalf("other fields lost: %+v", got)
	}
	if got.Persona != "Güncellendi" {
		t.Fatal("the intended change was not applied")
	}
}
