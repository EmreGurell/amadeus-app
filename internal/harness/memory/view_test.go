package memory

import (
	"strings"
	"testing"
)

// F1: a view's identity follows its layers and nothing else; it never
// carries a raw agent id that is not a safe name.
func TestViewIDFollowsTheLayers(t *testing.T) {
	cases := []View{
		{},
		{Isolated: true},
		{AgentID: "a"},
		{AgentID: "b"},
		{ProjectID: 5},
		{ProjectID: 6},
		{AgentID: "a", ProjectID: 5},
		{AgentID: "a", ProjectID: 5, Isolated: true},
	}
	seen := map[string]View{}
	for _, v := range cases {
		id := v.ID()
		if id == "" {
			t.Fatalf("View%+v.ID() is empty (empty means a pin saved without one)", v)
		}
		if prev, ok := seen[id]; ok {
			t.Fatalf("View%+v and View%+v share the id %q", prev, v, id)
		}
		seen[id] = v
	}
	// Same layers, same id: no agent layer for brand chats and empty ids,
	// no project layer for id <= 0.
	same := [][2]View{
		{{}, {AgentID: "brand:claude"}},
		{{}, {ProjectID: -3}},
		{{AgentID: "a"}, {AgentID: "a", ProjectID: 0}},
	}
	for _, p := range same {
		if p[0].ID() != p[1].ID() {
			t.Fatalf("View%+v and View%+v differ: %q / %q", p[0], p[1], p[0].ID(), p[1].ID())
		}
	}
	odd := View{AgentID: "Ajan/../X"}
	if strings.Contains(odd.ID(), "Ajan") || strings.Contains(odd.ID(), "..") {
		t.Fatalf("raw agent id in the view id: %q", odd.ID())
	}
}

// F3: the session's own write is known only when the disk held what the
// session knew right before it.
func TestApplyOwnWrite(t *testing.T) {
	key := Shared().KeyFor(FileMemory)
	k, c, d := Digest("K"), Digest("C"), Digest("D")
	known := Digests{key: k}

	got := ApplyOwnWrite(known, Digests{key: k}, Digests{key: d})
	if got[key] != d {
		t.Fatalf("clean own write not known: %v", got)
	}
	got = ApplyOwnWrite(known, Digests{key: c}, Digests{key: d})
	if got[key] != k {
		t.Fatalf("own write over a foreign change was taken as known: %v", got)
	}
	// A file never written is the empty digest on both sides.
	got = ApplyOwnWrite(Digests{}, Digests{key: emptyDigest}, Digests{key: d})
	if got[key] != d {
		t.Fatalf("first own write of an empty file not known: %v", got)
	}
	// Nothing known about the disk before the write (unreadable): not known.
	got = ApplyOwnWrite(known, Digests{key: UnknownDigest}, Digests{key: d})
	if got[key] != k {
		t.Fatalf("own write with an unknown before was taken as known: %v", got)
	}
	if known[key] != k {
		t.Fatal("ApplyOwnWrite changed its input")
	}
}
