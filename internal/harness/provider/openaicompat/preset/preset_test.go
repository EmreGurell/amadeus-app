package preset

import (
	"net/url"
	"strings"
	"testing"
)

func TestTable(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range All() {
		if p.Name == "" || p.Name != strings.ToLower(p.Name) || seen[p.Name] {
			t.Errorf("name %q: want lower case, once", p.Name)
		}
		seen[p.Name] = true
		if p.BaseURL != "" {
			if u, err := url.Parse(p.BaseURL); err != nil || u.Host == "" || strings.HasSuffix(p.BaseURL, "/") {
				t.Errorf("%s base URL %q", p.Name, p.BaseURL)
			}
		}
		switch p.ReasoningField {
		case "", "reasoning", "reasoning_content": // the fields the adapter's wire message has
		default:
			t.Errorf("%s: no wire field %q", p.Name, p.ReasoningField)
		}
	}
	// H3.6d: the effort's place is data; one style per row, from the table.
	for name, style := range map[string]EffortStyle{
		"openrouter": EffortReasoningObject, "deepseek": EffortTopLevel, "moonshot": EffortTopLevel,
		"lmstudio": EffortNone, "openai-compat": EffortTopLevel,
	} {
		if p, _ := Named(name); p.EffortStyle != style {
			t.Errorf("%s effort style = %q, want %q", name, p.EffortStyle, style)
		}
	}
	want := map[string]string{
		"openrouter": "https://openrouter.ai/api/v1", "deepseek": "https://api.deepseek.com",
		"moonshot": "https://api.moonshot.ai/v1", "lmstudio": "http://localhost:1234/v1", "openai-compat": "",
	}
	if len(seen) != len(want) {
		t.Errorf("presets = %v", seen)
	}
	for name, endpoint := range want {
		p, ok := Named(strings.ToUpper(name))
		if !ok || p.Endpoint(" ") != endpoint {
			t.Errorf("%s = %q, %v", name, p.Endpoint(""), ok)
		}
		if got := p.Endpoint(" http://gpu.lan/v1/ "); got != "http://gpu.lan/v1" {
			t.Errorf("%s override = %q", name, got)
		}
	}
	for _, name := range []string{"", "openai", "ollama", "claude", "openrouter "} {
		if _, ok := Named(name); ok {
			t.Errorf("Named(%q) found", name)
		}
	}
	All()[0].Name = "x"
	if _, ok := Named("openrouter"); !ok {
		t.Error("All handed out the table")
	}
}

// One rule for a written base URL, whoever reads it (H3.1c).
func TestCleanBaseURL(t *testing.T) {
	const root = "https://llm.example/v1"
	for _, in := range []string{root, root + "/", " " + root + "// ", root + "/chat/completions", root + "/chat/completions/", root + "//chat/completions"} {
		if got := CleanBaseURL(in); got != root {
			t.Errorf("%q = %q", in, got)
		}
		if got := (Preset{BaseURL: "https://other"}).Endpoint(in); got != root {
			t.Errorf("Endpoint(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{
		"": "", " / ": "", "/chat/completions": "",
		"https://llm.example/chat/completions/v2": "https://llm.example/chat/completions/v2",
	} {
		if got := CleanBaseURL(in); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}
