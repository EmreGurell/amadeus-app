package memory

import (
	"encoding/json"
	"os"
	"testing"
	"unicode/utf8"
)

// The choice of lines is judged on made-up Turkish facts and questions that
// were written by another model without seeing the rules (H4.3a): how often
// the line a question needs comes along, how often an unrelated message
// brings anything, and how much text that is next to sending everything.
func TestRecallQuality(t *testing.T) {
	for _, file := range []string{"recall_tr.json", "recall_tr_2.json"} {
		t.Run(file, func(t *testing.T) { recallQuality(t, file) })
	}
}

func recallQuality(t *testing.T, file string) {
	raw, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Facts []struct {
			ID   int
			Text string
		}
		Asks []struct {
			Q    string
			Want []int
		}
		Neutral []string
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	text := map[int]string{}
	var lines []ArchiveLine
	all := 0
	for _, f := range set.Facts {
		text[f.ID] = f.Text
		lines = append(lines, ArchiveLine{Layer: LayerShared, Text: f.Text})
		all += utf8.RuneCountInString(f.Text)
	}
	found, sent := 0, 0
	for _, a := range set.Asks {
		got := map[string]bool{}
		for _, l := range selectLines(lines, a.Q, nil) {
			got[l.Text] = true
			sent += utf8.RuneCountInString(l.Text)
		}
		ok := true
		for _, id := range a.Want {
			ok = ok && got[text[id]]
		}
		if ok {
			found++
		} else {
			t.Logf("missed: %q wants %q, got %d lines", a.Q, text[a.Want[0]], len(got))
		}
	}
	noise := 0
	for _, q := range set.Neutral {
		if got := selectLines(lines, q, nil); len(got) > 0 {
			noise++
			t.Logf("noise: %q -> %q", q, got[0].Text)
		}
	}
	if found*100 < 75*len(set.Asks) || noise*100 > 45*len(set.Neutral) || sent*100 > 3*all*len(set.Asks) {
		t.Errorf("the choice of lines got worse")
	}
	t.Logf("found %d/%d, noise %d/%d, %d of %d characters per question", found, len(set.Asks), noise, len(set.Neutral), sent/len(set.Asks), all)
}
