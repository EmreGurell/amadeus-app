package harness

import (
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

// H4.3a: a long-term line goes next to the message it belongs to, once, and
// is replayed byte for byte; a compaction starts over.
func TestLongTermLineComesWithItsMessageOnce(t *testing.T) {
	store := openMemStore(t)
	if _, err := store.Apply(memory.Shared(), memory.FileArchive, memory.Edit{Action: memory.ActionAdd, Content: "Kestane sunucusu Frankfurt'ta duruyor."}); err != nil {
		t.Fatal(err)
	}
	p := &snapshotProvider{}
	l := newLoop(t, p, cacheRegistry(), WithSystemPrompt("SYS"), WithMemory(store))
	msgs := runTurn(t, l, "kestane nerede", nil)
	msgs = runTurn(t, l, "kestane kaç çekirdek", msgs)
	runTurn(t, l, "teşekkürler", msgs)

	assertPrefixStable(t, p.reqs)
	if got := lastContent(p.reqs[0]); !strings.HasPrefix(got, "<ilgili_bellek>") || !strings.Contains(got, "Frankfurt") || !strings.HasSuffix(got, "\n\nkestane nerede") {
		t.Fatalf("turn 1 = %q", got)
	}
	if got := lastContent(p.reqs[1]); got != "kestane kaç çekirdek" {
		t.Fatalf("the line came again: %q", got)
	}
	if strings.Contains(p.reqs[0].System, "Frankfurt") {
		t.Fatal("the line is in the system prompt")
	}
	fresh := l.repinMemory(msgs)
	l.recallMemory(fresh, len(fresh)-1)
	for i, m := range fresh[:len(fresh)-1] {
		if m.Memory != nil && (m.Memory.Recall != "" || len(m.Memory.Recalled) > 0) {
			t.Fatalf("message %d kept its mark after a compaction", i)
		}
	}
}

// What the session itself wrote to the long-term memory is not brought back.
func TestOwnLongTermWriteIsKnown(t *testing.T) {
	store := openMemStore(t)
	p := &snapshotProvider{}
	l := newLoop(t, p, cacheRegistry(), WithMemory(store))
	msgs := runTurn(t, l, "bir", nil)
	ch, err := store.Apply(memory.Shared(), memory.FileArchive, memory.Edit{Action: memory.ActionAdd, Content: "Kestane sunucusu Frankfurt'ta."})
	if err != nil {
		t.Fatal(err)
	}
	msgs[len(msgs)-1].Memory = &MemoryMark{Recalled: ch.ArchivedIDs()}
	runTurn(t, l, "kestane nerede", msgs)
	if got := lastContent(p.reqs[1]); got != "kestane nerede" {
		t.Fatalf("%q", got)
	}
}
