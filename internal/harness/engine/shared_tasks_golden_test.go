package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// H6.2c acceptance 1: with -shared-tasks off, the tool schemas of every kind
// of session are byte for byte what they were before the switch existed. The
// golden files in testdata/shared_tasks_golden come from main at commit
// 6e7e05e8, the code as it was BEFORE H6.2c. The test only compares; it never
// rewrites them. To re-create them, check out that commit and write the
// schemas of sharedTasksKinds() there, by hand.

const sharedTasksGoldenDir = "testdata/shared_tasks_golden"

type sharedTasksFixture struct {
	d     *Deps
	store *room.Store
	wd    string
	// sessions of the fixture rooms.
	chatRoom, groupRoom, loopRoom string
}

// newSharedTasksFixture builds a gateway-like Deps with a room store and four
// rooms: a chat's sub-agent room (worker "coder"), a group room, and a
// task-runner loop room (origin session) with worker "coder".
func newSharedTasksFixture(t *testing.T) *sharedTasksFixture {
	t.Helper()
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")},
		[]agents.Agent{nativeAgent("hera", "ollama"), nativeAgent("coder", "ollama")})
	store := goalStore(t)
	d.Room = store
	f := &sharedTasksFixture{d: d, store: store, wd: t.TempDir()}
	ctx := context.Background()
	f.chatRoom, f.groupRoom, f.loopRoom = "room-chat", "room-group", "room-loop"
	if _, err := store.CreateRoomFrom(ctx, room.OriginChat, f.chatRoom, "hera", "chat-1", f.wd, 10, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, f.chatRoom, "coder", room.SessionIDFor(f.chatRoom, "coder"), "do it"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRoomWithKind(ctx, f.groupRoom, "hera", "chat-2", f.wd, 10, 5, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, f.groupRoom, "coder", room.SessionIDFor(f.groupRoom, "coder"), "talk"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRoomFrom(ctx, room.OriginSession, f.loopRoom, "hera", "loop-1", f.wd, 10, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, f.loopRoom, "coder", room.SessionIDFor(f.loopRoom, "coder"), "loop"); err != nil {
		t.Fatal(err)
	}
	return f
}

// sessionKind is one kind of session the switch must not touch while off.
type sessionKind struct {
	name   string
	bridge bool
	req    func(f *sharedTasksFixture) Request
	// tasks says the request carries the -task-tools host.
	tasks bool
}

func sharedTasksKinds() []sessionKind {
	chat := func(f *sharedTasksFixture) Request {
		return Request{SessionID: "chat-1", AgentID: "hera", WorkDir: f.wd, MainChat: true, Questioner: testQuestioner, PlanSwitch: true,
			Goals: &tools.GoalHost{SessionID: "chat-1"}}
	}
	worker := func(roomID string) func(f *sharedTasksFixture) Request {
		return func(f *sharedTasksFixture) Request {
			id := f.chatRoom
			if roomID == "group" {
				id = f.groupRoom
			}
			if roomID == "loop" {
				id = f.loopRoom
			}
			return Request{SessionID: room.SessionIDFor(id, "coder"), AgentID: "coder", WorkDir: f.wd}
		}
	}
	return []sessionKind{
		{name: "native-main", req: chat},
		{name: "native-main-task-tools", req: chat, tasks: true},
		{name: "bridge-main", req: chat, bridge: true},
		{name: "native-worker", req: worker("chat")},
		{name: "bridge-worker", req: worker("chat"), bridge: true},
		{name: "native-group-member", req: worker("group")},
		{name: "bridge-group-member", req: worker("group"), bridge: true},
		{name: "native-loop-worker", req: worker("loop")},
		{name: "native-loop-owner", req: func(f *sharedTasksFixture) Request {
			return Request{SessionID: "loop-1", AgentID: "hera", WorkDir: f.wd}
		}},
		{name: "native-queued", req: func(f *sharedTasksFixture) Request {
			return Request{SessionID: "queued-1", AgentID: "hera", WorkDir: f.wd}
		}},
	}
}

// schemasOf builds the session and returns its tool schemas as JSON.
func (f *sharedTasksFixture) schemasOf(t *testing.T, k sessionKind) []byte {
	t.Helper()
	req := k.req(f)
	if k.tasks {
		req.Tasks = &tools.TaskHost{Store: f.store, BoardID: req.SessionID}
	}
	var schemas []tools.Schema
	if k.bridge {
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatalf("%s: %v", k.name, err)
		}
		schemas = b.Registry.Schemas()
	} else {
		built, err := f.d.Build(req)
		if err != nil {
			t.Fatalf("%s: %v", k.name, err)
		}
		schemas = built.Registry.Schemas()
	}
	return mustJSON(t, schemas)
}

func readGolden(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(sharedTasksGoldenDir, name+".json"))
}

func TestSharedTasksOffKeepsEverySchemaByteForByte(t *testing.T) {
	f := newSharedTasksFixture(t)
	for _, k := range sharedTasksKinds() {
		t.Run(k.name, func(t *testing.T) {
			got := f.schemasOf(t, k)
			path := filepath.Join(sharedTasksGoldenDir, k.name+".json")
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(want, got) {
				t.Fatalf("%s: tool schemas changed with -shared-tasks off (%d bytes before, %d now)", k.name, len(want), len(got))
			}
		})
	}
}
