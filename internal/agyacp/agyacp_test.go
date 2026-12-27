package agyacp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPrepareOwnsThePermissionsAndKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, appDataDir, "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"theme":"dark","toolPermission":"always-proceed","permissions":{"allow":["command(*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(dir); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Theme          string `json:"theme"`
		ToolPermission string `json:"toolPermission"`
		Permissions    struct{ Allow, Deny []string }
	}
	if err := json.Unmarshal(first, &got); err != nil {
		t.Fatal(err)
	}
	if got.Theme != "dark" || got.ToolPermission != "request-review" {
		t.Fatalf("settings = %+v", got)
	}
	for _, rule := range got.Permissions.Allow {
		if rule == "command(*)" {
			t.Fatal("an older allow rule survived")
		}
	}
	if len(got.Permissions.Deny) != 5 {
		t.Fatalf("deny = %v", got.Permissions.Deny)
	}
	before, _ := os.Stat(path)
	if err := Prepare(dir); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(path); !os.SameFile(before, after) {
		t.Fatal("an unchanged file was written again")
	}
}

func TestModelListPairsFamiliesWithTheirLevels(t *testing.T) {
	// session/new's answer of agy 1.6.4, shortened.
	var s Session
	if err := json.Unmarshal([]byte(`{"sessionId":"x","models":{"availableModels":[
		{"modelId":"gemini-helium-high","name":"Gemini Helium (High)"},{"modelId":"gemini-helium-xhigh","name":"Gemini Helium (XHigh)"},{"modelId":"gemini-helium-low","name":"Gemini Helium (Low)"}]},
		"configOptions":[{"id":"model","currentValue":"gemini-helium","options":[{"value":"gemini-helium","name":"Gemini Helium"},{"value":"plain","name":""}]},
		{"id":"thought_level","currentValue":"high","options":[{"value":"low","name":"Low"}]}]}`), &s); err != nil {
		t.Fatal(err)
	}
	want := []Model{{ID: "gemini-helium", Label: "Gemini Helium", Efforts: []string{"low", "high", "xhigh"}, DefaultEffort: "high"}, {ID: "plain", Label: "plain"}}
	if got := s.ModelList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %+v", got)
	}
}
