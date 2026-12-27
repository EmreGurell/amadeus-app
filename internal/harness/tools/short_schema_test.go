package tools

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// bare is a schema without its descriptions: what a call is checked against.
func bare(v any, inProperties bool) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range v {
			if _, text := x.(string); k == "description" && text && !inProperties {
				continue
			}
			out[k] = bare(x, k == "properties")
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = bare(x, false)
		}
		return out
	}
	return v
}

func TestShortSchemaKeepsWhatACallIsCheckedAgainst(t *testing.T) {
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	before, after := 0, 0
	for _, s := range NewCoreRegistry(wd).Schemas() {
		short := ShortSchema(s)
		var a, b any
		if json.Unmarshal(s.Parameters, &a) != nil || json.Unmarshal(short.Parameters, &b) != nil {
			t.Fatalf("%s: %s", s.Name, short.Parameters)
		}
		if short.Name != s.Name || !reflect.DeepEqual(bare(a, false), bare(b, false)) {
			t.Fatalf("%s changed:\n%s\n%s", s.Name, s.Parameters, short.Parameters)
		}
		if n := utf8.RuneCountInString(short.Description); n == 0 || n > shortAboutMaxRunes {
			t.Fatalf("%s: %d runes", s.Name, n)
		}
		if again := ShortSchema(short); again.Description != short.Description || string(again.Parameters) != string(short.Parameters) {
			t.Fatalf("%s: cut again\n%s\n%s", s.Name, short.Parameters, again.Parameters)
		}
		before += len(s.Description) + len(s.Parameters)
		after += len(short.Description) + len(short.Parameters)
	}
	if after*10 > before*8 {
		t.Fatalf("saved too little: %d of %d", after, before)
	}
}

func TestShortSchemaTexts(t *testing.T) {
	long := strings.Repeat("uzun ", 60)
	in := Schema{Name: "x", Description: "İlk cümle burada biter ve yeterince uzundur, çünkü sınırın üçte birini geçmesi gerekir. " + long,
		Parameters: json.RawMessage(`{"type":"object","properties":{"b":{"type":"string","description":"` + long + `"},"description":{"type":"string","description":"a < b & c"},"a":{"enum":["` + long + `"],"default":{"description":"` + long + `"}}},"required":["b"]}`)}
	got := ShortSchema(in)
	if got.Description != "İlk cümle burada biter ve yeterince uzundur, çünkü sınırın üçte birini geçmesi gerekir." {
		t.Fatal(got.Description)
	}
	p := string(got.Parameters)
	for _, want := range []string{`{"type":"object","properties":{"b":{"type":"string","description":"uzun uzun`, `uzun…"},"description":{"type":"string","description":"a < b & c"},"a":{"enum":["` + long + `"],"default":{"description":"` + long + `"}}},"required":["b"]}`} {
		if !strings.Contains(p, want) {
			t.Fatalf("%s\nnot in\n%s", want, p)
		}
	}
	for _, name := range []string{ToolToolSearch, ToolCallTool, ToolWorkflow, ToolBrowser, ToolBrowserAct, ToolComputer, ToolComputerAct} {
		in.Name = name
		if got := ShortSchema(in); got.Description != in.Description || string(got.Parameters) != string(in.Parameters) {
			t.Fatal(name, "was cut")
		}
	}
	for _, raw := range []string{"", "null", `{"a":`, "{bozuk}"} {
		if got := ShortSchema(Schema{Name: "x", Parameters: json.RawMessage(raw)}); string(got.Parameters) != raw {
			t.Fatalf("%q became %q", raw, got.Parameters)
		}
	}
}
