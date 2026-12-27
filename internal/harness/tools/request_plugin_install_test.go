package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type sourceCase struct {
	Name   string  `json:"name"`
	Input  *string `json:"input"`
	OKGo   bool    `json:"ok_go"`
	URL    *string `json:"url"`
	Ref    *string `json:"ref"`
	Subdir *string `json:"subdir"`
}

func loadSourceCases(t *testing.T) []sourceCase {
	t.Helper()
	data, err := os.ReadFile("testdata/plugin_source_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []sourceCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) < 30 {
		t.Fatalf("table too small: %d", len(f.Cases))
	}
	return f.Cases
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestParsePluginInstallSourceSharedTable(t *testing.T) {
	for _, c := range loadSourceCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			in := deref(c.Input)
			got, err := ParsePluginInstallSource(in)
			if (err == nil) != c.OKGo {
				t.Fatalf("ok = %v, want %v (err %v)", err == nil, c.OKGo, err)
			}
			if err != nil {
				// A refusal never repeats the input.
				if trimmed := strings.TrimSpace(in); trimmed != "" && strings.Contains(err.Error(), trimmed) {
					t.Fatalf("error echoes the input: %q", err)
				}
				return
			}
			if got.URL != deref(c.URL) || got.Ref != deref(c.Ref) || got.Subdir != deref(c.Subdir) {
				t.Fatalf("got %+v, want url=%v ref=%v subdir=%v", got, deref(c.URL), deref(c.Ref), deref(c.Subdir))
			}
		})
	}
}

func TestParsePluginInstallSourceTooLong(t *testing.T) {
	long := "https://github.com/a/" + strings.Repeat("b", PluginRequestSourceMax)
	if _, err := ParsePluginInstallSource(long); err == nil || strings.Contains(err.Error(), "bbbb") {
		t.Fatalf("long source: %v", err)
	}
}

func TestNormalizePluginReason(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"Needs it for PDFs", "Needs it for PDFs", true},
		{"two\nlines\r\nand\ttabs", "two lines and tabs", true},
		{"  spaced   out  ", "spaced out", true},
		{"hid\u200bden\u202eone", "hid den one", true},
		{"bell\u0007here", "bell here", true},
		{"line\u2028sep", "line sep", true},
		{"", "", false},
		{" \n\t ", "", false},
		{strings.Repeat("x", 300), strings.Repeat("x", 300), true},
		{strings.Repeat("x", 301), "", false},
		{strings.Repeat("ş", 300), strings.Repeat("ş", 300), true},
	}
	for _, c := range cases {
		got, err := NormalizePluginReason(c.in)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("%q: got %q, %v; want %q ok=%v", c.in, got, err, c.want, c.ok)
		}
		if err != nil && c.in != "" && strings.TrimSpace(c.in) != "" && strings.Contains(err.Error(), c.in) {
			t.Errorf("error echoes the input: %v", err)
		}
	}
}

func TestPluginSourceKey(t *testing.T) {
	a, _ := ParsePluginInstallSource("https://GitHub.com/acme/tools/")
	b, _ := ParsePluginInstallSource("HTTPS://github.com/acme/tools")
	if a.Key() != b.Key() {
		t.Fatalf("%q != %q", a.Key(), b.Key())
	}
	for _, other := range []string{
		"https://github.com/acme/tools#main", "https://github.com/acme/tools#:sub",
		"https://github.com/acme/tools.git", "https://github.com/acme/other",
	} {
		o, err := ParsePluginInstallSource(other)
		if err != nil || o.Key() == a.Key() {
			t.Fatalf("%s: err %v, same key %v", other, err, o.Key() == a.Key())
		}
	}
}

func TestVerifyPluginInstalled(t *testing.T) {
	card, _ := ParsePluginInstallSource("https://github.com/acme/tools.git#main")
	main := "main"
	sum := PluginSummary{ID: "p1", Name: "Tools\nPack\u202e", PluginOrigin: PluginOrigin{SourceURL: "https://github.com/acme/tools.git", SourceRef: &main}, Active: true, Skills: []PluginSkillRef{
		{ID: "s1", Name: "pdf", Kind: "skill", AssignedTo: []string{"agent-a"}},
		{ID: "s2", Name: "deploy", Kind: "command", AssignedTo: []string{"agent-a", "agent-b"}},
	}}
	got, err := VerifyPluginInstalled(card, sum, "agent-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Tools Pack" || len(got.Skills) != 1 || got.Skills[0] != "pdf" || len(got.Commands) != 1 || !got.AssignedToThisAgent {
		t.Fatalf("got %+v", got)
	}
	if got, _ := VerifyPluginInstalled(card, sum, "agent-b"); got.AssignedToThisAgent {
		t.Fatal("assigned to an agent that does not have the skill")
	}
	// Commands are not assigned by the desktop; they do not decide it.
	sum.Skills[1].AssignedTo = nil
	if got, _ := VerifyPluginInstalled(card, sum, "agent-a"); !got.AssignedToThisAgent {
		t.Fatal("an unassigned command made the plugin look unassigned")
	}
	sum.Skills[1].AssignedTo = []string{"agent-a", "agent-b"}
	if got, _ := VerifyPluginInstalled(card, sum, ""); got.AssignedToThisAgent {
		t.Fatal("assigned with no agent")
	}
	other := "other"
	sum.SourceRef = &other
	if _, err := VerifyPluginInstalled(card, sum, "agent-a"); !errors.Is(err, ErrPluginSourceMismatch) {
		t.Fatalf("other ref: %v", err)
	}
	sum.SourceURL, sum.SourceRef = "/Users/me/plugin", nil
	if _, err := VerifyPluginInstalled(card, sum, "agent-a"); !errors.Is(err, ErrPluginSourceMismatch) {
		t.Fatalf("folder source: %v", err)
	}
}

func pluginHost(ask func(context.Context, string, PluginInstallCard) (PluginInstallReply, error)) *PluginRequestHost {
	return &PluginRequestHost{
		Person:    true,
		Installed: func(context.Context) ([]InstalledPlugin, error) { return nil, nil },
		Ask:       ask,
	}
}

const pluginCall = `{"source":"https://github.com/acme/tools.git","reason":"Needs the\nPDF skill"}`

func TestRequestPluginInstallDefinition(t *testing.T) {
	tool := NewRequestPluginInstall(nil)
	if tool.Name() != ToolRequestPluginInstall || ToolRequestPluginInstall != "RequestPluginInstall" || TierOf(tool) != TierWrite || IsReadOnly(tool) {
		t.Fatal("name, tier or read-only flag")
	}
	if res := tool.Execute(context.Background(), json.RawMessage(pluginCall)); !res.IsError {
		t.Fatal("a nil host must refuse")
	}
}

func TestRequestPluginInstallRefusals(t *testing.T) {
	asked := false
	ask := func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asked = true
		return PluginInstallReply{Dismissed: true}, nil
	}
	for name, mod := range map[string]func(*PluginRequestHost){
		"no person": func(h *PluginRequestHost) { h.Person = false },
		"refusal":   func(h *PluginRequestHost) { h.Refusal = "plan modu" },
	} {
		h := pluginHost(ask)
		mod(h)
		if res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(pluginCall)); !res.IsError || asked {
			t.Fatalf("%s: error=%v asked=%v", name, res.IsError, asked)
		}
	}
	for name, in := range map[string]string{
		"http":       `{"source":"http://github.com/a/b","reason":"r"}`,
		"folder":     `{"source":"/tmp/x","reason":"r"}`,
		"no reason":  `{"source":"https://github.com/a/b"}`,
		"blank":      `{"source":"https://github.com/a/b","reason":" \n "}`,
		"extra":      `{"source":"https://github.com/a/b","reason":"r","force":true}`,
		"not object": `[]`,
	} {
		res := NewRequestPluginInstall(pluginHost(ask)).Execute(context.Background(), json.RawMessage(in))
		if !res.IsError || asked {
			t.Fatalf("%s: error=%v asked=%v", name, res.IsError, asked)
		}
		if strings.Contains(res.Output, "github.com") || strings.Contains(res.Output, "force") {
			t.Fatalf("%s: output echoes the input: %s", name, res.Output)
		}
	}
}

func TestRequestPluginInstallAlreadyInstalledAndBackendDown(t *testing.T) {
	asked := false
	h := pluginHost(func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asked = true
		return PluginInstallReply{}, nil
	})
	h.Installed = func(context.Context) ([]InstalledPlugin, error) {
		return []InstalledPlugin{
			{ID: "x", Name: "Other", Active: true, PluginOrigin: PluginOrigin{SourceURL: "https://github.com/acme/tools.git", SourceRef: strPtr("main")}},
			{ID: "y", Name: "Tools\nPack", Active: false, PluginOrigin: PluginOrigin{SourceURL: "https://GITHUB.com/acme/tools.git"}},
			{ID: "z", Name: "Folder", Active: true, PluginOrigin: PluginOrigin{SourceURL: "/Users/me/tools"}},
		}, nil
	}
	res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(pluginCall))
	if res.IsError || asked || !strings.Contains(res.Output, `"already_installed"`) || !strings.Contains(res.Output, `"Tools Pack"`) || !strings.Contains(res.Output, `"active":false`) {
		t.Fatalf("asked=%v %+v", asked, res)
	}
	// A different ref or folder is not installed.
	for _, src := range []string{"https://github.com/acme/tools.git#v2", "https://github.com/acme/tools.git#:sub"} {
		in, _ := json.Marshal(map[string]string{"source": src, "reason": "r"})
		asked = false
		h.Ask = func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
			asked = true
			return PluginInstallReply{Dismissed: true}, nil
		}
		NewRequestPluginInstall(h).Execute(context.Background(), in)
		if !asked {
			t.Fatalf("%s counted as installed", src)
		}
	}
	// The backend cannot be reached: an error and no card.
	asked = false
	h.Installed = func(context.Context) ([]InstalledPlugin, error) { return nil, errors.New("down") }
	if res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(pluginCall)); !res.IsError || asked {
		t.Fatalf("backend down: error=%v asked=%v", res.IsError, asked)
	}
}

func TestRequestPluginInstallInstalledAndDeclined(t *testing.T) {
	var got PluginInstallCard
	var callID string
	h := pluginHost(func(_ context.Context, id string, c PluginInstallCard) (PluginInstallReply, error) {
		got, callID = c, id
		return PluginInstallReply{Installed: &PluginInstalled{Name: "Tools", Skills: []string{"pdf"}, AssignedToThisAgent: true}}, nil
	})
	res := NewRequestPluginInstall(h).Execute(context.WithValue(context.Background(), toolCallIDKey{}, "call-1"), json.RawMessage(pluginCall))
	if res.IsError || callID != "call-1" || got.Reason != "Needs the PDF skill" || got.Source.URL != "https://github.com/acme/tools.git" {
		t.Fatalf("card %+v call %q res %+v", got, callID, res)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatal(err)
	}
	if out["status"] != "installed" || out["name"] != "Tools" || out["assigned_to_this_agent"] != true || out["commands"] == nil ||
		!strings.Contains(out["note"].(string), "next message") {
		t.Fatalf("result %v", out)
	}

	// Declined: remembered, the second ask has no card.
	denied := map[string]bool{}
	asks := 0
	h = pluginHost(func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
		asks++
		return PluginInstallReply{Dismissed: true}, nil
	})
	h.Denied = func(k string) bool { return denied[k] }
	h.Deny = func(k string) { denied[k] = true }
	tool := NewRequestPluginInstall(h)
	for i := 0; i < 2; i++ {
		res := tool.Execute(context.Background(), json.RawMessage(pluginCall))
		if res.IsError || !strings.Contains(res.Output, `"declined"`) {
			t.Fatalf("round %d: %+v", i, res)
		}
	}
	if asks != 1 {
		t.Fatalf("asked %d times", asks)
	}
}

func TestRequestPluginInstallCardsPerTurnAndOneAtATime(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	var mu sync.Mutex
	open, maxOpen := 0, 0
	h := pluginHost(func(ctx context.Context, _ string, _ PluginInstallCard) (PluginInstallReply, error) {
		mu.Lock()
		open++
		maxOpen = max(maxOpen, open)
		mu.Unlock()
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return PluginInstallReply{}, ctx.Err()
		}
		mu.Lock()
		open--
		mu.Unlock()
		return PluginInstallReply{Installed: &PluginInstalled{Name: "n"}}, nil
	})
	tool := NewRequestPluginInstall(h)
	call := func(i int) Result {
		in, _ := json.Marshal(map[string]string{"source": "https://github.com/acme/p" + string(rune('a'+i)), "reason": "r"})
		return tool.Execute(context.Background(), in)
	}
	var wg sync.WaitGroup
	results := make([]Result, 2)
	for i := range results {
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = call(i) }()
	}
	<-entered
	select {
	case <-entered:
		t.Fatal("a second card opened while the first waits")
	case <-time.After(50 * time.Millisecond):
	}
	release <- struct{}{}
	<-entered
	release <- struct{}{}
	wg.Wait()
	if maxOpen != 1 {
		t.Fatalf("%d cards open at once", maxOpen)
	}
	for _, r := range results {
		if r.IsError {
			t.Fatalf("%+v", r)
		}
	}
	if res := call(2); !res.IsError {
		t.Fatalf("third card of the turn: %+v", res)
	}
}

func TestRequestPluginInstallAskEndsWithContext(t *testing.T) {
	h := pluginHost(func(ctx context.Context, _ string, _ PluginInstallCard) (PluginInstallReply, error) {
		<-ctx.Done()
		return PluginInstallReply{}, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result)
	go func() { done <- NewRequestPluginInstall(h).Execute(ctx, json.RawMessage(pluginCall)) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if res := <-done; !res.IsError {
		t.Fatalf("%+v", res)
	}
}

func strPtr(s string) *string { return &s }

// H8.2-5a: a plugin installed from a list entry may hold only part of the
// repository; only a row without a list entry stands for the whole of it.
func TestRequestPluginInstallPartialListInstallOpensCard(t *testing.T) {
	cases := []struct {
		name    string
		entry   *string
		already bool
	}{
		{"whole repository (field absent: an old backend)", nil, true},
		{"whole repository (empty)", strPtr(""), true},
		{"one list entry", strPtr("office"), false},
	}
	for _, c := range cases {
		asked := false
		h := pluginHost(func(context.Context, string, PluginInstallCard) (PluginInstallReply, error) {
			asked = true
			return PluginInstallReply{Dismissed: true}, nil
		})
		h.Installed = func(context.Context) ([]InstalledPlugin, error) {
			return []InstalledPlugin{{ID: "x", Name: "Tools", Active: true, PluginOrigin: PluginOrigin{SourceURL: "https://github.com/acme/tools.git", MarketplacePlugin: c.entry}}}, nil
		}
		res := NewRequestPluginInstall(h).Execute(context.Background(), json.RawMessage(pluginCall))
		if got := strings.Contains(res.Output, `"already_installed"`); got != c.already || asked == c.already {
			t.Fatalf("%s: already=%v asked=%v out=%s", c.name, got, asked, res.Output)
		}
	}
	// The field comes from the backend's JSON.
	var rows []InstalledPlugin
	if err := json.Unmarshal([]byte(`[{"id":"a","name":"A","active":true,"source_url":"u","marketplace_plugin":"office"},{"id":"b","name":"B","active":true,"source_url":"u"}]`), &rows); err != nil {
		t.Fatal(err)
	}
	if rows[0].MarketplacePlugin == nil || *rows[0].MarketplacePlugin != "office" || rows[1].MarketplacePlugin != nil {
		t.Fatalf("%+v", rows)
	}
}

func TestVerifyPluginInstalledRefusesAListEntry(t *testing.T) {
	card, _ := ParsePluginInstallSource("https://github.com/acme/tools.git#main")
	sum := PluginSummary{ID: "p1", Name: "Tools", PluginOrigin: PluginOrigin{SourceURL: "https://github.com/acme/tools.git", SourceRef: strPtr("main"), MarketplacePlugin: strPtr("office")}}
	if _, err := VerifyPluginInstalled(card, sum, "a"); !errors.Is(err, ErrPluginSourceMismatch) {
		t.Fatalf("a part of the repository answered the card: %v", err)
	}
	for _, empty := range []*string{nil, strPtr("")} {
		sum.MarketplacePlugin = empty
		if _, err := VerifyPluginInstalled(card, sum, "a"); err != nil {
			t.Fatalf("whole repository refused: %v", err)
		}
	}
}
