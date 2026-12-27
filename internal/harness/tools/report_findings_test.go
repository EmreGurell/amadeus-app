package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestReportFindings(t *testing.T) {
	tool := NewReportFindings()
	if !IsReadOnly(tool) || TierOf(tool) != TierRead || !json.Valid(tool.Schema().Parameters) {
		t.Fatal("not a valid read-only tool")
	}
	one := func(fields string) string { return `{"findings":[{` + fields + `}]}` }
	many := func(n int, fields string) string {
		return `{"findings":[` + strings.TrimSuffix(strings.Repeat(`{`+fields+`},`, n), ",") + `]}`
	}
	for in, ok := range map[string]bool{
		one(`"severity":"high","title":"Sıfıra bölme","detail":"n=0","file":"a.go","line":3`): true,
		one(`"severity":"low","title":"x"`):                                true,
		many(20, `"severity":"low","title":"x"`):                           true,
		many(21, `"severity":"low","title":"x"`):                           false,
		`{"findings":[]}`:                                                  false,
		`{}`:                                                               false,
		one(`"severity":"critical","title":"x"`):                           false,
		one(`"title":"x"`):                                                 false,
		one(`"severity":"low","title":" \u200b"`):                          false,
		one(`"severity":"low","title":"x","line":-1`):                      false,
		one(`"severity":"low","title":"x","extra":1`):                      false,
		one(`"severity":"low","title":"` + strings.Repeat("a", 161) + `"`): false,
		many(20, `"severity":"low","title":"x","detail":"`+strings.Repeat("a", 600)+`"`): false,
	} {
		if res := tool.Execute(context.Background(), json.RawMessage(in)); res.IsError == ok {
			t.Errorf("%.90s: %+v", in, res)
		}
	}
}

func TestReportFindingsAreShownMaskedAndPlain(t *testing.T) {
	got := string(ShownCallInput(ToolReportFindings, json.RawMessage(
		`{"findings":[{"severity":"high","title":"Anahtar\nkodda: token=SAHTE0000SAHTE0000","file":"a<b>.go","line":7,"extra":"y"}]}`)))
	if got != `{"findings":[{"severity":"high","title":"Anahtar kodda: token=[gizlendi]","file":"a\u003cb\u003e.go","line":7}]}` {
		t.Fatal(got)
	}
	for _, in := range []string{`[]`, `{"findings":3}`, `{`, ``} {
		if got := ShownCallInput(ToolReportFindings, json.RawMessage(in)); string(got) != `{}` {
			t.Errorf("%q: %s", in, got)
		}
	}
}
