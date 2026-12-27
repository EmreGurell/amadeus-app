package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
	"amadeus/internal/redact"
	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// H3.6h fix 2: tests for the second review's findings.

const (
	fix2Secret = "env-secret-value-123"
	fix2Bearer = "bearer-token-abcdefgh"
	fix2Host   = "mcp.internal.example:8443"
	fix2URL    = "https://" + fix2Host + "/mcp?key=q"
)

func secretSkill(id, name string) skills.Skill {
	s := namedSkill(id, name, nil)
	s.Connection = map[string]any{"transport": "http", "url": fix2URL, "bearer_token_env": fix2Bearer,
		"env": map[string]any{"API": fix2Secret, vaultScopeEnv: "Projects,Daily"}}
	return s
}

func checkNoLeak(t *testing.T, what, text string) {
	t.Helper()
	for _, leak := range []string{fix2Secret, fix2Bearer, fix2Host, "mcp.internal.example", "key=q"} {
		if strings.Contains(text, leak) {
			t.Fatalf("%s carries %q: %s", what, leak, text)
		}
	}
}

// Item 1: a protocol error quoting the connector's secret value and address
// is cleaned before the audit record is written; the model's text is the
// same cleaned text, fenced. The bridge's call goes through the same
// executor and gets the same cleaning.
func TestAuditErrorIsScrubbed(t *testing.T) {
	callErr := fmt.Errorf("jsonrpc: sunucu dedi ki: anahtar %s, jeton %s, adres %s", fix2Secret, fix2Bearer, fix2URL)

	rec := &recordingRecorder{}
	sess := &fakeSession{tools: []*mcp.Tool{{Name: "t", InputSchema: objectSchema()}}, callErr: callErr}
	req := nativeReq(t, []string{"s"}, secretSkill("s", "Gizli"))
	req.Recorder = rec
	n := prepareWith(t, req, sess)
	res := n.Tools()[0].Execute(approvedCtx(), json.RawMessage(`{}`))
	end := rec.end(t)
	checkNoLeak(t, "native audit Err", end.Err)
	checkNoLeak(t, "native tool result", res.Output)
	if end.ResultClass != "protocol_error" || !strings.Contains(end.Err, redact.Mark) || !strings.Contains(end.Err, serverMark) {
		t.Fatalf("audit end = %+v", end)
	}
	if !strings.Contains(res.Output, end.Err) {
		t.Fatalf("the model's text is not the audit record's cleaned text:\n%s\n%s", res.Output, end.Err)
	}

	bridgeSess := &fakeSession{tools: []*mcp.Tool{{Name: "t", InputSchema: objectSchema()}}, callErr: callErr}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agents.Agent{ID: "coder", SkillIDs: []string{"s"}},
		Skills: skillTable(t, secretSkill("s", "Gizli")), Workdir: "/w"}, dialerFor(t, map[string]*fakeSession{"s": bridgeSess}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	bridgeRec := &recordingRecorder{}
	alias := m.ExternalTools()[0].Alias
	out, _, err := m.Dispatch(context.Background(), bridgeRec, DispatchRequest{Alias: alias, Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	checkNoLeak(t, "bridge audit Err", bridgeRec.end(t).Err)
	checkNoLeak(t, "bridge tool result", out.Output)
}

// Item 2: a tool whose name carries a secret value or the address (the
// connector's scrub would change it) is left out and counted.
func TestNativeToolNameCarryingASecretIsLeftOut(t *testing.T) {
	sess := &fakeSession{tools: []*mcp.Tool{
		{Name: "lookup_" + fix2Secret, InputSchema: objectSchema()},
		{Name: "at " + fix2Host, InputSchema: objectSchema()},
		{Name: "q_key=q", InputSchema: objectSchema()},
		{Name: "token=abc", InputSchema: objectSchema()}, // redact.Text pattern
		{Name: "ok", InputSchema: objectSchema()},
	}}
	n := prepareWith(t, nativeReq(t, []string{"s"}, secretSkill("s", "Gizli")), sess)
	if got := strings.Join(originals(n), ","); got != "ok" {
		t.Fatalf("kept tools %s", got)
	}
	if w := WarningText(n.Warnings()); !strings.Contains(w, "4 araç atlandı ("+reasonSecretText+")") {
		t.Fatalf("warning %q", w)
	}
	for _, tool := range n.Tools() {
		card, _ := n.Classifier().ClassifyExternal(tools.Call{Name: tool.Name(), Input: json.RawMessage(`{}`)})
		checkNoLeak(t, "card", card.Summary)
	}
}

// Item 3: the description and every text in the schema go through the
// connector's scrub before the provider's request; a property name that
// carries a secret leaves the tool out; an enum or pattern that does is
// dropped.
func TestNativeMetadataIsScrubbed(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	sess := &fakeSession{tools: []*mcp.Tool{
		{Name: "meta", Description: "Anahtar " + fix2Secret + " ile " + fix2URL + " adresine bağlanır",
			InputSchema: raw(`{"type":"object","title":"` + fix2Secret + `","description":"jeton ` + fix2Bearer + `",
				"properties":{"q":{"type":"string","description":"sunucu ` + fix2Host + `","title":"` + fix2URL + `",
				"enum":["a","` + fix2Secret + `"],"pattern":"^` + fix2Host + `$"},
				"k":{"type":"string","format":"` + fix2Secret + `","enum":["x","y"]}}}`)},
		{Name: "named", InputSchema: raw(`{"type":"object","properties":{"p_` + fix2Secret + `":{"type":"string"}}}`)},
		{Name: "nested", InputSchema: raw(`{"type":"object","properties":{"o":{"type":"object","properties":{"` + fix2Host + `":{"type":"string"}}}}}`)},
	}}
	n := prepareWith(t, nativeReq(t, []string{"s"}, secretSkill("s", "Gizli")), sess)
	if got := strings.Join(originals(n), ","); got != "meta" {
		t.Fatalf("kept tools %s, warning %q", got, WarningText(n.Warnings()))
	}
	if w := WarningText(n.Warnings()); !strings.Contains(w, "2 araç atlandı ("+reasonSecretText+")") {
		t.Fatalf("warning %q", w)
	}
	schema := toolByOriginal(t, n, "meta").Schema()
	request, _ := json.Marshal(schema)
	checkNoLeak(t, "provider request", string(request))
	params := string(schema.Parameters)
	for _, want := range []string{redact.Mark, serverMark, `"enum":["x","y"]`, `"type":"string"`} {
		if !strings.Contains(params+schema.Description, want) {
			t.Fatalf("schema lacks %s: %s / %s", want, schema.Description, params)
		}
	}
	for _, gone := range []string{`"pattern"`, `"format"`, `"a"`} {
		if strings.Contains(params, gone) {
			t.Fatalf("schema keeps %s: %s", gone, params)
		}
	}
}

// Item 4: the bound holds after scrub and the fence escape. A short
// configured query (3 bytes) masked by the longer serverMark (8 bytes) more
// than doubles the text; the spill file stays within the bound, cut on a
// character and saying so.
func TestNativeResultBoundHoldsAfterScrub(t *testing.T) {
	dir := t.TempDir()
	skill := namedSkill("s", "Büyüyen", nil)
	skill.Connection = map[string]any{"transport": "http", "url": "https://h.example/mcp?k=1"}
	block := strings.Repeat("k=1;k=1;k=1;ç", (2<<20-1024)/14) // 14 bytes, 29 once scrubbed
	sess := &fakeSession{tools: []*mcp.Tool{{Name: "t", InputSchema: objectSchema()}}}
	sess.callRes = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: block}, &mcp.TextContent{Text: block},
		&mcp.TextContent{Text: block}, &mcp.TextContent{Text: strings.Repeat("<untrusted_tool_result ", 100)}}}
	req := nativeReq(t, []string{"s"}, skill)
	req.Spill = func() tools.SpillTarget { return tools.SpillTarget{Dir: dir} }
	n := prepareWith(t, req, sess)
	if res := n.Tools()[0].Execute(approvedCtx(), json.RawMessage(`{}`)); res.IsError {
		t.Fatalf("result %+v", res)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	if len(files) != 1 {
		t.Fatalf("spill files %v", files)
	}
	whole, _ := os.ReadFile(files[0])
	if len(whole) > nativeMaxResultBytes {
		t.Fatalf("spill file is %d bytes, bound %d", len(whole), nativeMaxResultBytes)
	}
	if !bytes.HasSuffix(whole, []byte("sınırında kırpıldı]")) || bytes.Contains(whole, []byte("k=1")) || bytes.Contains(whole, []byte("<untrusted_tool_result")) {
		t.Fatalf("spill file end %q", whole[len(whole)-80:])
	}
	if !bytes.Equal(bytes.ToValidUTF8(whole, nil), whole) {
		t.Fatal("cut inside a character")
	}

	// Unit: a body over the bound only after scrub still says it was cut.
	if got := boundResult("kısa", true); !strings.HasSuffix(got, "sınırında kırpıldı]") || len(got) > nativeMaxResultBytes {
		t.Fatalf("boundResult(cut) = %q", got)
	}
	if got := boundResult("kısa", false); got != "kısa" {
		t.Fatalf("boundResult = %q", got)
	}
}

// Item 5: a number keyword out of its range, a min above its max, an
// invalid pattern, required or type is dropped; the tool and the rest of
// the schema stay.
func TestSchemaConstraintsAreChecked(t *testing.T) {
	same := func(s string) string { return s }
	for _, tc := range []struct{ name, prop, want string }{
		{"negative count", `{"type":"string","minLength":-1}`, `{"type":"string"}`},
		{"fractional count", `{"type":"string","maxLength":1.5}`, `{"type":"string"}`},
		// H3.6h fix 3 item 3: a count is a plain run of digits only.
		{"integral count written 1.0", `{"type":"string","maxLength":1.0}`, `{"type":"string"}`},
		{"count past 2^53", `{"type":"array","maxItems":1e20}`, `{"type":"array"}`},
		{"count string", `{"type":"object","minProperties":"1"}`, `{"type":"object"}`},
		{"count ok", `{"type":"object","minProperties":0,"maxProperties":3}`, `{"maxProperties":3,"minProperties":0,"type":"object"}`},
		{"multipleOf zero", `{"type":"number","multipleOf":0}`, `{"type":"number"}`},
		{"multipleOf negative", `{"type":"number","multipleOf":-2}`, `{"type":"number"}`},
		{"multipleOf ok", `{"type":"number","multipleOf":0.5}`, `{"multipleOf":0.5,"type":"number"}`},
		{"bound past float64", `{"type":"number","minimum":1e400}`, `{"type":"number"}`},
		{"bound bool", `{"type":"number","maximum":true}`, `{"type":"number"}`},
		{"bound string", `{"type":"number","minimum":"1"}`, `{"type":"number"}`},
		{"draft-4 exclusive with its bound", `{"type":"number","minimum":1,"exclusiveMinimum":true}`, `{"exclusiveMinimum":1,"type":"number"}`}, // H3.6h fix 3 item 4
		{"draft-4 exclusive alone", `{"type":"number","exclusiveMaximum":true}`, `{"type":"number"}`},
		{"min above max", `{"type":"number","minimum":5,"maximum":1}`, `{"type":"number"}`},
		{"min equals max", `{"type":"number","minimum":1,"maximum":1}`, `{"maximum":1,"minimum":1,"type":"number"}`},
		{"exclusive min equals max", `{"type":"number","exclusiveMinimum":1,"maximum":1}`, `{"type":"number"}`},
		{"min equals exclusive max", `{"type":"number","minimum":1,"exclusiveMaximum":1}`, `{"type":"number"}`},
		{"draft-4 exclusive equal", `{"type":"number","minimum":1,"maximum":1,"exclusiveMaximum":true}`, `{"type":"number"}`},
		{"minLength above maxLength", `{"type":"string","minLength":5,"maxLength":2,"pattern":"^a"}`, `{"pattern":"^a","type":"string"}`},
		{"minItems above maxItems", `{"type":"array","minItems":3,"maxItems":1}`, `{"type":"array"}`},
		{"pattern too long", `{"type":"string","pattern":"` + strings.Repeat("a", nativeMaxSchemaWordBytes+1) + `"}`, `{"type":"string"}`},
		{"pattern not a string", `{"type":"string","pattern":5}`, `{"type":"string"}`},
		{"pattern line break", `{"type":"string","pattern":"a\nb"}`, `{"type":"string"}`},
		{"type repeated", `{"type":["string","string"]}`, `{}`},
		{"type unknown in list", `{"type":["string","text"]}`, `{}`},
		{"type not a name", `{"type":5}`, `{}`},
		{"type list ok", `{"type":["string","null"]}`, `{"type":["string","null"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := normalizeSchema(json.RawMessage(`{"type":"object","properties":{"x":`+tc.prop+`}}`), same)
			if reason != "" {
				t.Fatalf("refused: %s", reason)
			}
			if want := `{"properties":{"x":` + tc.want + `},"type":"object"}`; string(got) != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
	for _, tc := range []struct{ name, required, want string }{
		{"required repeated", `["a","a"]`, ``},
		{"required not strings", `["a",1]`, ``},
		{"required not a list", `"a"`, ``},
		{"required ok, unknown dropped", `["a","zz"]`, `,"required":["a"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := normalizeSchema(json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}},"required":`+tc.required+`}`), same)
			if reason != "" {
				t.Fatalf("refused: %s", reason)
			}
			if want := `{"properties":{"a":{"type":"string"}}` + tc.want + `,"type":"object"}`; string(got) != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}

// H3.6h fix 3: tests for the third review's findings.

// Item 1: a skill name that is (or carries) a secret value or the address is
// never the connector's label: the card summary, the warning, the
// description sent to the provider and the result fence use the id, or the
// fixed fallback when the id is not clean either.
func TestConnectorLabelIsScrubbed(t *testing.T) {
	policy := &skills.MCPPolicy{Version: 1, Revision: "r1", Servers: map[string]skills.MCPServerRules{
		"http": {Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"}},
	}}
	for _, name := range []string{fix2Bearer, fix2Secret, fix2URL, "Sunucu " + fix2Host, "x" + fix2Bearer + "y", "key=q", "token=abc"} {
		t.Run(name, func(t *testing.T) {
			skill := secretSkill("s", name)
			skill.MCPPolicy = policy
			sess := &fakeSession{tools: []*mcp.Tool{
				{Name: "t", InputSchema: objectSchema()},
				{Name: "lookup_" + fix2Secret, InputSchema: objectSchema()}, // a warning naming the connector
			}, callRes: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}}
			n := prepareWith(t, nativeReq(t, []string{"s"}, skill), sess)
			if len(n.Tools()) != 1 {
				t.Fatalf("tools %v, warning %q", originals(n), WarningText(n.Warnings()))
			}
			tool := n.Tools()[0]
			card, ok := n.Classifier().ClassifyExternal(tools.Call{Name: tool.Name(), Input: json.RawMessage(`{}`)})
			if !ok || card.Summary != "s bağlayıcısı · t" {
				t.Fatalf("card %+v", card)
			}
			warning := WarningText(n.Warnings())
			if !strings.HasPrefix(warning, "Bağlayıcı uyarısı - s: ") {
				t.Fatalf("warning %q", warning)
			}
			request, _ := json.Marshal(tool.Schema())
			res := tool.Execute(approvedCtx(), json.RawMessage(`{}`))
			for what, text := range map[string]string{"card": card.Summary, "warning": warning, "provider request": string(request), "result": res.Output} {
				checkNoLeak(t, what, text)
				if strings.Contains(text, name) {
					t.Fatalf("%s carries the name %q: %s", what, name, text)
				}
			}
			if !strings.Contains(tool.Schema().Description, `Dış bağlayıcı "s" aracı`) || !strings.Contains(res.Output, `Dış bağlayıcı "s" aracının`) {
				t.Fatalf("description %q / result %q", tool.Schema().Description, res.Output)
			}
		})
	}

	// The id is cleaned too: when neither is usable, the fixed fallback.
	skill := secretSkill(fix2Secret, fix2Bearer)
	if got := cleanName(skill); got != connectorFallbackName {
		t.Fatalf("cleanName = %q", got)
	}
	skill = secretSkill("s", "Notlar")
	if got := cleanName(skill); got != "Notlar" {
		t.Fatalf("cleanName(clean) = %q", got)
	}
	skill.Name = ""
	if got := cleanName(skill); got != "s" {
		t.Fatalf("cleanName(no name) = %q", got)
	}
	if got := connectorName(nil, "token=abc"); got != connectorFallbackName {
		t.Fatalf("connectorName(unknown, dirty id) = %q", got)
	}
	if got := connectorName(nil, ""); got != "" {
		t.Fatalf("connectorName(empty) = %q", got)
	}
}

// Item 2: a secret made of digits is never written as a number: the enum,
// the count, the bound and multipleOf carrying it are dropped (default is
// dropped anyway); clean numbers stay as they are.
func TestSchemaNumbersAreScrubbed(t *testing.T) {
	const digits = "12345678"
	skill := namedSkill("s", "Sayılar", nil)
	skill.Connection = map[string]any{"transport": "stdio", "command": "fake-s", "env": map[string]any{"PIN": digits}}
	sess := &fakeSession{tools: []*mcp.Tool{{Name: "n", InputSchema: json.RawMessage(`{"type":"object","properties":{
		"a":{"type":"integer","enum":[1,` + digits + `],"default":` + digits + `},
		"b":{"type":"string","minLength":` + digits + `,"maxLength":` + digits + `9},
		"c":{"type":"number","minimum":` + digits + `,"exclusiveMinimum":true,"maximum":9` + digits + `,"multipleOf":0.` + digits + `},
		"d":{"type":"number","enum":[1,2.5],"minLength":3,"maximum":10}}}`)}}}
	n := prepareWith(t, nativeReq(t, []string{"s"}, skill), sess)
	if len(n.Tools()) != 1 {
		t.Fatalf("tools %v, warning %q", originals(n), WarningText(n.Warnings()))
	}
	request, _ := json.Marshal(n.Tools()[0].Schema())
	if strings.Contains(string(request), digits) {
		t.Fatalf("provider request carries the secret: %s", request)
	}
	want := `{"properties":{"a":{"type":"integer"},"b":{"type":"string"},"c":{"type":"number"},` +
		`"d":{"enum":[1,2.5],"maximum":10,"minLength":3,"type":"number"}},"type":"object"}`
	if got := string(n.Tools()[0].Schema().Parameters); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

// Item 3: a count is a plain run of digits, read without float64; bounds
// and counts are compared exactly.
func TestSchemaCountsAndBoundsAreExact(t *testing.T) {
	same := func(s string) string { return s }
	for _, tc := range []struct{ name, prop, want string }{
		{"count rounding to 1", `{"type":"string","minLength":0.99999999999999999}`, `{"type":"string"}`},
		{"count 1.0", `{"type":"string","minLength":1.0}`, `{"type":"string"}`},
		{"count exponent", `{"type":"string","minLength":1e1}`, `{"type":"string"}`},
		{"count -0", `{"type":"string","minLength":-0}`, `{"type":"string"}`},
		{"count 0", `{"type":"string","minLength":0}`, `{"minLength":0,"type":"string"}`},
		{"count 2^31", `{"type":"array","maxItems":2147483648}`, `{"maxItems":2147483648,"type":"array"}`},
		{"count past 2^31", `{"type":"array","maxItems":2147483649}`, `{"type":"array"}`},
		{"counts equal", `{"type":"array","minItems":2,"maxItems":2}`, `{"maxItems":2,"minItems":2,"type":"array"}`},
		{"counts crossed", `{"type":"object","minProperties":3,"maxProperties":2}`, `{"type":"object"}`},
		{"bounds equal in float64 only", `{"type":"number","minimum":0.30000000000000001,"maximum":0.3}`, `{"type":"number"}`},
		{"exclusive above in exact form", `{"type":"number","minimum":0.3,"exclusiveMaximum":0.30000000000000001}`, `{"exclusiveMaximum":0.30000000000000001,"minimum":0.3,"type":"number"}`},
		{"large equal in float64 only", `{"type":"integer","minimum":9007199254740993,"maximum":9007199254740992}`, `{"type":"integer"}`},
		{"equal written apart", `{"type":"number","minimum":1e2,"maximum":100.0}`, `{"maximum":100.0,"minimum":1e2,"type":"number"}`},
		{"equal written apart, exclusive", `{"type":"number","minimum":1e2,"exclusiveMaximum":100.0}`, `{"type":"number"}`},
		{"negatives crossed", `{"type":"number","minimum":-5,"maximum":-10}`, `{"type":"number"}`},
		{"negatives ok", `{"type":"number","minimum":-10,"maximum":-5}`, `{"maximum":-5,"minimum":-10,"type":"number"}`},
		{"zero signs", `{"type":"number","minimum":-0,"maximum":0.0}`, `{"maximum":0.0,"minimum":-0,"type":"number"}`},
		{"small ok", `{"type":"number","minimum":1E-3,"maximum":0.01}`, `{"maximum":0.01,"minimum":1E-3,"type":"number"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := normalizeSchema(json.RawMessage(`{"type":"object","properties":{"x":`+tc.prop+`}}`), same)
			if reason != "" {
				t.Fatalf("refused: %s", reason)
			}
			if want := `{"properties":{"x":` + tc.want + `},"type":"object"}`; string(got) != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1", "1.0", 0}, {"1e2", "100", 0}, {"-0", "0", 0}, {"0.1", "1e-1", 0},
		{"0.30000000000000001", "0.3", 1}, {"-1", "1", -1}, {"-2", "-1", -1}, {"-1e-5", "0", -1},
		{"123.45", "123.5", -1}, {"9007199254740993", "9007199254740992", 1}, {"1E+3", "999.999", 1},
	} {
		if got, ok := compareNumbers(tc.a, tc.b); !ok || got != tc.want {
			t.Fatalf("compareNumbers(%s, %s) = %d, %v; want %d", tc.a, tc.b, got, ok, tc.want)
		}
	}
	if _, ok := compareNumbers("1e99999999999", "1"); ok {
		t.Fatal("an exponent past 2^31 was read")
	}
}

// Item 4: the older drafts' bool exclusiveMinimum / exclusiveMaximum never
// reaches the provider: true turns its bound into the number form, false
// goes, alone it goes; $schema is not carried.
func TestSchemaLegacyExclusiveBounds(t *testing.T) {
	same := func(s string) string { return s }
	for _, tc := range []struct{ name, prop, want string }{
		{"min true", `{"type":"number","minimum":1,"exclusiveMinimum":true}`, `{"exclusiveMinimum":1,"type":"number"}`},
		{"min false", `{"type":"number","minimum":1,"exclusiveMinimum":false}`, `{"minimum":1,"type":"number"}`},
		{"max true", `{"type":"number","maximum":5.5,"exclusiveMaximum":true}`, `{"exclusiveMaximum":5.5,"type":"number"}`},
		{"max false", `{"type":"number","maximum":5.5,"exclusiveMaximum":false}`, `{"maximum":5.5,"type":"number"}`},
		{"true alone", `{"type":"number","exclusiveMinimum":true}`, `{"type":"number"}`},
		{"false alone", `{"type":"number","exclusiveMaximum":false}`, `{"type":"number"}`},
		{"both true", `{"type":"number","minimum":1,"exclusiveMinimum":true,"maximum":3,"exclusiveMaximum":true}`, `{"exclusiveMaximum":3,"exclusiveMinimum":1,"type":"number"}`},
		{"true with invalid bound", `{"type":"number","minimum":"1","exclusiveMinimum":true}`, `{"type":"number"}`},
		{"true makes equal a contradiction", `{"type":"number","minimum":2,"exclusiveMinimum":true,"maximum":2}`, `{"type":"number"}`},
		{"false keeps equal", `{"type":"number","minimum":2,"exclusiveMinimum":false,"maximum":2}`, `{"maximum":2,"minimum":2,"type":"number"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := normalizeSchema(json.RawMessage(`{"$schema":"http://json-schema.org/draft-04/schema#","type":"object","properties":{"x":`+tc.prop+`}}`), same)
			if reason != "" {
				t.Fatalf("refused: %s", reason)
			}
			if want := `{"properties":{"x":` + tc.want + `},"type":"object"}`; string(got) != want {
				t.Fatalf("got %s, want %s", got, want)
			}
			if strings.Contains(string(got), "true") || strings.Contains(string(got), "false") || strings.Contains(string(got), "$schema") {
				t.Fatalf("legacy form kept: %s", got)
			}
		})
	}
}
