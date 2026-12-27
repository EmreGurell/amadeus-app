package engine

import (
	"testing"

	"amadeus/internal/harness/room"
)

// A failing room lookup closes the one-level rule: the session gets neither
// InviteAgent nor WaitAgent, rather than whatever the lookup could not tell.
func TestSubagentRoleFailsClosed(t *testing.T) {
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	d := &Deps{Room: store}
	if noSpawn, _ := d.subagentRole("chat-1"); noSpawn {
		t.Fatal("a session that is in no room is an ordinary chat")
	}
	store.Close()
	if noSpawn, _ := d.subagentRole("chat-1"); !noSpawn {
		t.Fatal("an unreadable room store must not hand out spawning")
	}
}
