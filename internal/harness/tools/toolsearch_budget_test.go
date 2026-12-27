package tools

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

// H2.9d fix 1, item 2: every branch of a ToolSearch answer stays within its
// byte budget, and the input has limits (an explicit error past them).
func TestToolSearchAnswerBudgetEveryBranch(t *testing.T) {
	r := deferredRegistry(t, githubTools()...)

	// Input limits.
	long := strings.Repeat("x", ToolSearchQueryMaxRunes+1)
	if res := searchOut(t, r, `{"query":"`+long+`"}`); !res.IsError || !strings.Contains(res.Output, "500") {
		t.Fatalf("a query over %d characters accepted: %+v", ToolSearchQueryMaxRunes, res)
	}
	atLimit := strings.Repeat("x", ToolSearchQueryMaxRunes)
	if res := searchOut(t, r, `{"query":"`+atLimit+`"}`); res.IsError {
		t.Fatalf("a query at the limit refused: %s", res.Output)
	}
	var names []string
	for i := 0; i < ToolSearchSelectMaxNames+1; i++ {
		names = append(names, fmt.Sprintf("n%d", i))
	}
	if res := searchOut(t, r, `{"query":"select:`+strings.Join(names, ",")+`"}`); !res.IsError || !strings.Contains(res.Output, "20") {
		t.Fatalf("select: with %d names accepted: %+v", len(names), res)
	}

	// A query at the limit with nothing found: the echo is cut.
	none := searchOut(t, r, `{"query":"`+atLimit+`"}`)
	if n := utf8.RuneCountInString(none.Output); n > 800 {
		t.Fatalf("no-match answer echoes the query: %d runes", n)
	}
	if strings.Contains(none.Output, strings.Repeat("x", ToolSearchQueryEchoRunes+1)) {
		t.Fatal("the query is echoed whole")
	}

	// Twenty unknown names, long ones: at most 10 listed, the rest counted.
	var unknown []string
	for i := 0; i < ToolSearchSelectMaxNames; i++ {
		unknown = append(unknown, fmt.Sprintf("yok%02d", i)+strings.Repeat("z", 15))
	}
	query := "select:" + strings.Join(unknown, ",")
	miss := searchOut(t, r, `{"query":"`+query+`"}`)
	if miss.IsError || strings.Count(miss.Output, `"yok`) != ToolSearchMissingListed || !strings.Contains(miss.Output, "ve 10 tane daha") {
		t.Fatalf("unknown names: %s", miss.Output)
	}
	// The same with a tool found: the found branch lists the same way.
	nineteen := "select:" + strings.Join(unknown[:ToolSearchSelectMaxNames-1], ",")
	both := searchOut(t, r, `{"query":"`+nineteen+`,ext_aa_create_issue"}`)
	if len(SearchedToolNames(both.Output)) != 1 || strings.Count(both.Output, `"yok`) != ToolSearchMissingListed || !strings.Contains(both.Output, "ve 9 tane daha") {
		t.Fatalf("found with unknown names: %s", both.Output)
	}

	// The whole answer is within the byte budget on a heavy set too, whatever
	// the query.
	var heavy []Tool
	for i := 0; i < 30; i++ {
		heavy = append(heavy, fakeExternal{
			name: fmt.Sprintf("ext_cc_report_%02d", i), connector: "metrics", server: fmt.Sprintf("report_%02d", i), about: "report",
			params: `{"type":"object","properties":{"x":{"type":"string","description":"` + strings.Repeat("y", 15000) + `"}}}`,
		})
	}
	big := deferredRegistry(t, heavy...)
	for _, q := range []string{"report", "select:" + strings.Join(unknown[:ToolSearchSelectMaxNames-2], ",") + ",ext_cc_report_00,ext_cc_report_01", atLimit[:400] + " report"} {
		for _, in := range []string{`{"query":"` + q + `","max_results":10}`, `{"query":"` + q + `"}`} {
			res := searchOut(t, big, in)
			if len(res.Output) > ToolSearchResultMaxBytes {
				t.Fatalf("answer %d bytes for %.40q", len(res.Output), q)
			}
		}
	}
}

// H2.9d fix 1, item 3: whatever the names, the description (preamble and
// catalog, overflow lines included) is at most 6000 runes, and the same set
// in any order gives the same bytes.
func TestToolSearchCatalogNeverPassesItsBudget(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	word := func(n int) string {
		const letters = "abcçdefgğhıijklmnoöprsştuüvyz_0123456789"
		rs := []rune(letters)
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteRune(rs[rng.Intn(len(rs))])
		}
		return b.String()
	}
	for round := 0; round < 200; round++ {
		count := 1 + rng.Intn(64)
		set := make([]Tool, count)
		for i := range set {
			set[i] = fakeExternal{
				name:      "ext_" + word(1+rng.Intn(64)),
				connector: word(1 + rng.Intn(80)), server: word(1 + rng.Intn(40)),
				about: strings.Repeat(word(1+rng.Intn(30))+" ", rng.Intn(40)),
			}
		}
		desc := NewToolSearch(set).Schema().Description
		if n := utf8.RuneCountInString(desc); n > ToolCatalogMaxRunes {
			t.Fatalf("round %d: %d tools, description %d runes", round, count, n)
		}
		reversed := make([]Tool, count)
		for i, tool := range set {
			reversed[count-1-i] = tool
		}
		if NewToolSearch(reversed).Schema().Description != desc {
			t.Fatalf("round %d: the catalog depends on the order", round)
		}
	}

	// The case the review named: 64 tools, each its own 64-rune connector name.
	set := make([]Tool, 64)
	for i := range set {
		set[i] = fakeExternal{
			name: fmt.Sprintf("ext_%02d_t", i), connector: fmt.Sprintf("%02d", i) + strings.Repeat("ç", 62), server: "t", about: "a",
		}
	}
	desc := NewToolSearch(set).Schema().Description
	if n := utf8.RuneCountInString(desc); n > ToolCatalogMaxRunes {
		t.Fatalf("64 long connectors: %d runes", n)
	}
	if !strings.Contains(desc, "sunucuda") && !strings.Contains(desc, "- ext_") {
		t.Fatalf("the catalog says nothing about the tools:\n%.200s", desc)
	}
}
