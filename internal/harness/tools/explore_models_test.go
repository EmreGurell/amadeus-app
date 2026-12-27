package tools

import (
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/accounts"
)

func exploreTable(t *testing.T, list ...accounts.Account) *accounts.Table {
	t.Helper()
	table := accounts.New()
	for _, a := range list {
		if err := table.Add(a); err != nil {
			t.Fatalf("hesap eklenemedi %s: %v", a.ID, err)
		}
	}
	return table
}

func claudeAcc(id string) accounts.Account {
	return accounts.Account{ID: id, Brand: "claude", Command: "claude", Active: true}
}

func localAcc(id, model string) accounts.Account {
	return accounts.Account{ID: id, Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: model}
}

func choiceIDs(cs []ExploreChoice) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.AccountID+"/"+c.Model)
	}
	return out
}

func TestExploreCandidatesPerDepth(t *testing.T) {
	table := exploreTable(t, claudeAcc("c1"), claudeAcc("c2"), localAcc("o1", "qwen3:8b"))
	cases := []struct {
		depth string
		want  []string
	}{
		{ExploreQuick, []string{"c1/claude-haiku-5-5", "c2/claude-haiku-5-5", "o1/qwen3:8b"}},
		{ExploreMedium, []string{"c1/claude-haiku-5-5", "c2/claude-haiku-5-5", "o1/qwen3:8b"}},
		{ExploreThorough, []string{
			"c1/claude-sonnet-5-5", "c2/claude-sonnet-5-5",
			"c1/claude-haiku-5-5", "c2/claude-haiku-5-5",
			"o1/qwen3:8b",
		}},
	}
	for _, tc := range cases {
		if got := choiceIDs(ExploreCandidates(tc.depth, table, nil)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, beklenen %v", tc.depth, got, tc.want)
		}
	}
}

func TestExploreCandidatesSkipCoolingAndInactive(t *testing.T) {
	off := claudeAcc("c-off")
	off.Active = false
	table := exploreTable(t, off, claudeAcc("c-cool"), claudeAcc("c-ok"), localAcc("o1", "m"))
	cooling := func(id string) bool { return id == "c-cool" }
	got := choiceIDs(ExploreCandidates(ExploreQuick, table, cooling))
	want := []string{"c-ok/claude-haiku-5-5", "o1/m"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, beklenen %v", got, want)
	}
}

func TestExploreCandidatesNoAccounts(t *testing.T) {
	if got := ExploreCandidates(ExploreMedium, exploreTable(t), nil); len(got) != 0 {
		t.Fatalf("hesap yokken aday var: %v", got)
	}
	if got := ExploreCandidates(ExploreMedium, nil, nil); len(got) != 0 {
		t.Fatalf("tablo yokken aday var: %v", got)
	}
}

func TestExploreCandidatesNeverPickCodexOrRemoteOpenAICompatible(t *testing.T) {
	codex := accounts.Account{ID: "x1", Brand: "codex", Command: "codex", Active: true}
	table := exploreTable(t, codex)
	if got := ExploreCandidates(ExploreThorough, table, nil); len(got) != 0 {
		t.Fatalf("yalnız Codex varken aday var: %v", got)
	}
	// A local account without its own model is not a candidate either.
	table = exploreTable(t, localAcc("o-empty", ""))
	if got := ExploreCandidates(ExploreQuick, table, nil); len(got) != 0 {
		t.Fatalf("modelsiz yerel hesap aday: %v", got)
	}
}

func TestExploreCandidatesLocalOnly(t *testing.T) {
	table := exploreTable(t, localAcc("o1", "qwen3:8b"))
	for _, depth := range []string{ExploreQuick, ExploreMedium, ExploreThorough} {
		got := choiceIDs(ExploreCandidates(depth, table, nil))
		if !reflect.DeepEqual(got, []string{"o1/qwen3:8b"}) {
			t.Fatalf("%s: %v", depth, got)
		}
	}
}

func TestExploreCandidatesAllCoolingMeansNone(t *testing.T) {
	table := exploreTable(t, claudeAcc("c1"), localAcc("o1", "m"))
	if got := ExploreCandidates(ExploreQuick, table, func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("hepsi soğumada ama aday var: %v", got)
	}
}

// A Claude API-key account (paid per use) and a remote account are no candidates
// at any depth; ExploreEligibility is the one test the engine's resolver reuses.
func TestExploreEligibilityIsClaudeCLIOrLocalOnly(t *testing.T) {
	apiKey := accounts.Account{ID: "k1", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "anthropic-key.txt", Active: true}
	remote := accounts.Account{ID: "r1", Brand: "openai", Auth: accounts.AuthAPIKey, SecretRef: "openai-key.txt", Active: true, Model: "gpt-x"}
	noCommand := accounts.Account{ID: "c0", Brand: "claude", Active: true}
	off := claudeAcc("c-off")
	off.Active = false
	cases := map[string]struct {
		a    accounts.Account
		want string
	}{
		"claude cli":        {claudeAcc("c1"), ExploreKindClaude},
		"claude api key":    {apiKey, ""},
		"claude no command": {noCommand, ""},
		"claude inactive":   {off, ""},
		"remote api key":    {remote, ""},
		"local with model":  {localAcc("o1", "m"), ExploreKindLocal},
		"local without":     {localAcc("o2", " "), ""},
		"codex":             {accounts.Account{ID: "x", Brand: "codex", Command: "codex", Active: true}, ""},
		"local inactive":    {accounts.Account{ID: "o3", Brand: "ollama", Active: false, Local: true, Model: "m"}, ""},
	}
	for name, tc := range cases {
		if got := ExploreEligibility(tc.a); got != tc.want {
			t.Errorf("%s: %q, beklenen %q", name, got, tc.want)
		}
	}
	table := exploreTable(t, apiKey, remote, claudeAcc("c1"), localAcc("o1", "m"))
	for _, depth := range []string{ExploreQuick, ExploreMedium, ExploreThorough} {
		for _, c := range ExploreCandidates(depth, table, nil) {
			if c.AccountID == "k1" || c.AccountID == "r1" {
				t.Errorf("%s: %s aday olmamalıydı", depth, c.AccountID)
			}
		}
	}
}

// The model is dispatched whole; only the answer clips it.
func TestExploreCandidateKeepsTheWholeModelName(t *testing.T) {
	long := strings.Repeat("m", 300)
	got := ExploreCandidates(ExploreQuick, exploreTable(t, localAcc("o1", long)), nil)
	if len(got) != 1 || got[0].Model != long {
		t.Fatalf("model adı kırpıldı: %d", len(got[0].Model))
	}
}
