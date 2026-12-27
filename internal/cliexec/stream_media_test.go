package cliexec

import (
	"encoding/json"
	"strings"
	"testing"
)

// H2.9a: on the bridge an Amadeus tool may return an MCP image block. The
// CLIs echo it in their stream (shapes below are from live runs: claude
// 2.1.325 stream-json, codex-cli 0.160.1 --json, base64 shortened; the
// home directory in Claude's image-file block is replaced). The tool_result
// event, and with it the session log and the chat journal, must carry the
// tool's own text blocks only: no base64 and no CLI-side file path.
const (
	mediaB64 = "iVBORw0KGgoAAAANSUhEUgAAAQAAAAEACAIAAADTED8xAAACy0lEQVR4nOzVMRGAQBAEwYPCvxA0vZiXccF0K9hk"
	// mediaSourcePath is where Claude Code says it saved the image.
	mediaSourcePath = "/Users/probe-user/.claude/projects/-private-tmp-probe/0b1f3c2e-5d6a-4e7f-8a9b-c0d1e2f3a4b5/tool-results/mcp-amadeus-blob-1792696578375-91gxg2.png"

	fixtureClaudeMediaToolUse    = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_img","name":"mcp__amadeus__ReadMediaFile","input":{"path":"probe.png"}}]},"session_id":"s"}`
	fixtureClaudeMediaToolResult = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_img","type":"tool_result","content":[` +
		`{"type":"text","text":"probe.png: PNG görsel, 256×256 piksel, 772 bayt"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + mediaB64 + `"}},` +
		`{"type":"text","text":"[Image: source: ` + mediaSourcePath + `]"}]}]},` +
		`"tool_use_result":[{"type":"text","text":"probe.png: PNG görsel"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + mediaB64 + `"}}],"session_id":"s"}`

	fixtureCodexMediaCompleted = `{"type":"item.completed","item":{"id":"item_0","type":"mcp_tool_call","server":"amadeus","tool":"ReadMediaFile","arguments":{"path":"probe.png"},` +
		`"result":{"content":[{"type":"text","text":"probe.png: PNG görsel, 256×256 piksel, 772 bayt"},{"type":"image","data":"` + mediaB64 + `","mimeType":"image/png"}]},"error":null,"status":"completed"}}`
)

func TestClaudeStreamImageToolResultKeepsTextOnly(t *testing.T) {
	p := NewClaudeStreamParser()
	p.Parse(fixtureClaudeMediaToolUse)
	events := p.Parse(fixtureClaudeMediaToolResult)
	if len(events) != 1 || events[0].Type != "tool_result" || events[0].Tool != "mcp__amadeus__ReadMediaFile" {
		t.Fatalf("events = %+v", events)
	}
	out := events[0].Output
	if strings.Contains(out, mediaB64[:16]) || out != "probe.png: PNG görsel, 256×256 piksel, 772 bayt" {
		t.Fatalf("Output = %q", out)
	}
	if strings.Contains(out, "probe-user") || strings.Contains(out, "tool-results") || strings.Contains(out, "[Image") {
		t.Fatalf("Output carries the CLI's image path: %q", out)
	}
}

// Claude Code's own image-file block is dropped; any other image reference
// holding an absolute path (a CLI that rewords the block) keeps its text
// with the path masked; references without a path stay.
func TestClaudeToolResultImagePaths(t *testing.T) {
	blocks := func(texts ...string) string {
		var parts []string
		for _, text := range texts {
			b, _ := json.Marshal(map[string]string{"type": "text", "text": text})
			parts = append(parts, string(b))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	for _, c := range []struct {
		name, raw, want string
	}{
		{"exact block", blocks("özet", "[Image: source: "+mediaSourcePath+"]"), "özet"},
		{"exact block, newline", blocks("özet", "[Image: source: "+mediaSourcePath+"]\n"), "özet"},
		{"another server", blocks("[Image: source: /home/u/.claude/projects/p/s/tool-results/mcp-mobbin-blob-1-ab.webp]"), ""},
		{"windows", blocks(`[Image: source: C:\Users\u\.claude\projects\p\tool-results\mcp-amadeus-blob-1-x.png]`), ""},
		{"reworded", blocks("özet", "[Image: saved to /Users/probe-user/.claude/cache/img 1.png]"), "özet\n[Image: saved to " + maskedImagePath + "]"},
		{"source elsewhere", blocks("[Image: source: /Users/probe-user/Desktop/Ekran Resmi 1.png]"), "[Image: source: " + maskedImagePath + "]"},
		{"home shorthand", blocks("bak: [Image: file ~/x/y.png] tamam"), "bak: [Image: file " + maskedImagePath + "] tamam"},
		{"no path", blocks("[Image: original 1206x2622, displayed at 920x2000. Multiply coordinates by 1.31 to map to original image.]"),
			"[Image: original 1206x2622, displayed at 920x2000. Multiply coordinates by 1.31 to map to original image.]"},
		{"relative", blocks("[Image: source: shots/a.png]"), "[Image: source: shots/a.png]"},
		{"string content", `"çıktı [Image: source: /Users/probe-user/x/tool-results/mcp-a-blob-1-x.png]"`, "çıktı [Image: source: " + maskedImagePath + "]"},
		{"plain path outside a reference", blocks("/Users/probe-user/src/main.go:12"), "/Users/probe-user/src/main.go:12"},
	} {
		if got := toolResultText(json.RawMessage(c.raw)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A CLI that quotes the path (double, single or back quotes; spaces,
// brackets, a drive letter or a file URL in it) gets the whole path masked;
// a reference that only looks like it holds a path is masked whole. No
// piece of the path may survive.
func TestMaskImagePathsQuotedAndOtherForms(t *testing.T) {
	const m = maskedImagePath
	for _, c := range []struct {
		name, in, want string
		pieces         []string // parts of the path that must be gone
	}{
		{"double quotes, spaces", `[Image: source: "/Users/probe-user/My Shots/Ekran Resmi 1.png"]`,
			"[Image: source: " + m + "]", []string{"probe-user", "My Shots", "Ekran Resmi", "1.png", `"`}},
		{"single quotes", `[Image: source: '/home/probe user/a b.png']`,
			"[Image: source: " + m + "]", []string{"probe user", "a b.png", "'"}},
		{"back quotes", "[Image: source: `/Users/probe-user/x y/z.png`]",
			"[Image: source: " + m + "]", []string{"probe-user", "x y", "z.png", "`"}},
		{"quoted, bracket in the path", `önce [Image: source: "/Users/probe-user/a]b/c d.png"] sonra`,
			"önce [Image: source: " + m + "] sonra", []string{"probe-user", "b/c", "c d.png"}},
		{"no space after the colon", `[Image: source:"/Users/probe-user/a.png"]`,
			"[Image: source:" + m + "]", []string{"probe-user", "a.png"}},
		{"windows, quoted, spaces", `[Image: source: "C:\Users\probe user\Pictures\Ekran 1.png"]`,
			"[Image: source: " + m + "]", []string{"probe user", "Pictures", "Ekran 1.png", `C:\`}},
		{"windows, forward slashes", `[Image: source: d:/Data/probe-user/x.png]`,
			"[Image: source: " + m + "]", []string{"probe-user", "Data", "x.png"}},
		{"UNC", `[Image: source: \\server\share\probe-user\x.png]`,
			"[Image: source: " + m + "]", []string{"server", "share", "probe-user"}},
		{"file URL", `[Image: source: file:///Users/probe-user/Ekran%20Resmi.png]`,
			"[Image: source: " + m + "]", []string{"file:", "probe-user", "Ekran"}},
		{"file URL, quoted, windows", `[Image: source: "file:///C:/Users/probe user/a.png"]`,
			"[Image: source: " + m + "]", []string{"file:", "probe user", "a.png"}},
		{"named home", `[Image: saved at ~probe-user/shots/a.png]`,
			"[Image: saved at " + m + "]", []string{"probe-user", "shots", "a.png"}},
		{"unclosed reference", "[Image: source: \"/Users/probe-user/a b.png\nsonraki satır",
			"[Image: source: " + m + "\nsonraki satır", []string{"probe-user", "a b.png"}},
		{"path glued to a word", `[Image: source=x/C:\Users\probe-user\a.png]`,
			"[Image: " + m + "]", []string{"probe-user", "a.png", "Users"}},
		{"two references", `[Image: source: "/a/probe-user/1.png"] ve [Image: original 1206x2622, displayed at 920x2000]`,
			"[Image: source: " + m + "] ve [Image: original 1206x2622, displayed at 920x2000]", []string{"probe-user", "1.png"}},
	} {
		got := maskImagePaths(c.in)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		for _, piece := range c.pieces {
			if strings.Contains(got, piece) {
				t.Errorf("%s: %q still holds %q", c.name, got, piece)
			}
		}
	}
	// References without a path, and text outside a reference, stay.
	for _, keep := range []string{
		"[Image: original 1206x2622, displayed at 920x2000. Multiply coordinates by 1.31 to map to original image.]",
		"[Image: source: shots/a.png]",
		`[Image: "ekran görüntüsü", 3 of 4]`,
		`metin "/Users/probe-user/x" [Image: original 10x10]`,
	} {
		if got := maskImagePaths(keep); got != keep {
			t.Errorf("changed %q to %q", keep, got)
		}
	}
	// Through the stream parser too.
	quoted := `[Image: source: "/Users/probe-user/.claude/projects/p/s/tool-results/mcp-amadeus-blob-1-x y.png"]`
	b, _ := json.Marshal([]map[string]string{{"type": "text", "text": "özet"}, {"type": "text", "text": quoted}})
	if got := toolResultText(b); got != "özet\n[Image: source: "+m+"]" {
		t.Errorf("quoted CLI block: %q", got)
	}
}

// A Codex MCP result without a text block used to fall through to its raw
// JSON, base64 included. Binary blocks become placeholders now; text-only
// shapes and unknown ones are as before.
func TestCodexMCPResultWithoutTextNeverCarriesBinary(t *testing.T) {
	completed := func(result string) string {
		return `{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"shots","tool":"capture","arguments":{},` +
			`"result":` + result + `,"error":null,"status":"completed"}}`
	}
	for _, c := range []struct {
		name, result, want string
	}{
		{"image only", `{"content":[{"type":"image","data":"` + mediaB64 + `","mimeType":"image/png"}]}`, "[görsel]"},
		{"two images and audio", `{"content":[{"type":"image","data":"` + mediaB64 + `","mimeType":"image/png"},{"type":"image","data":"` + mediaB64 +
			`","mimeType":"image/png"},{"type":"audio","data":"` + mediaB64 + `","mimeType":"audio/wav"}]}`, "[görsel]\n[görsel]\n[ses]"},
		{"blob resource", `{"content":[{"type":"resource","resource":{"uri":"file:///Users/probe-user/a.bin","blob":"` + mediaB64 + `"}}]}`, "[ikili kaynak]"},
		{"blob resource with a type", `{"content":[{"type":"resource","resource":{"uri":"https://x.test/a.pdf?token=s3cr3t","mimeType":"application/pdf","blob":"` +
			mediaB64 + `"}}]}`, "[ikili kaynak: application/pdf]"},
		{"image beside a text resource", `{"content":[{"type":"resource","resource":{"uri":"x","text":"kaynak metni"}},{"type":"image","data":"` + mediaB64 + `"}]}`,
			"kaynak metni\n[görsel]"},
		{"text wins", `{"content":[{"type":"text","text":"özet"},{"type":"image","data":"` + mediaB64 + `"}]}`, "özet"},
	} {
		events := NewCodexStreamParser().Parse(completed(c.result))
		if len(events) != 1 || events[0].Output != c.want || strings.Contains(events[0].Output, mediaB64[:16]) {
			t.Errorf("%s: %+v, want %q", c.name, events, c.want)
		}
	}
	// No binary block: the raw result, as before.
	raw := `{"content":[{"type":"resource_link","uri":"file:///a.txt","name":"a"}]}`
	if events := NewCodexStreamParser().Parse(completed(raw)); len(events) != 1 || events[0].Output != raw {
		t.Errorf("resource_link only: %+v", events)
	}
}

func TestCodexStreamImageToolResultKeepsTextOnly(t *testing.T) {
	events := NewCodexStreamParser().Parse(fixtureCodexMediaCompleted)
	if len(events) != 1 || events[0].Type != "tool_result" || events[0].Output != "probe.png: PNG görsel, 256×256 piksel, 772 bayt" {
		t.Fatalf("events = %+v", events)
	}
}
