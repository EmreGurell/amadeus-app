package room

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// openFile is a store on disk, as the gateway runs it: WAL and busy_timeout,
// which the in-memory one has neither of.
func openFile(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// writersEach is how many of each kind of write run together: far above what a
// group does, and low enough that nobody waits out busy_timeout under -race.
const writersEach = 8

// atOnce runs write(0..n-1) together and fails on any of them failing.
func atOnce(t *testing.T, n int, write func(i int) error) {
	t.Helper()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := write(i); err != nil {
				t.Errorf("write %d: %v", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
}

// wantSeqs checks that roomID's transcript has n messages, numbered 1..n.
func wantSeqs(t *testing.T, s *Store, roomID string, n int) {
	t.Helper()
	messages, err := s.Messages(context.Background(), roomID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []int
	for _, m := range messages {
		got = append(got, m.Seq)
	}
	for i := range n {
		want = append(want, i+1)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("seqs %v, want 1..%d", got, n)
	}
}

// A group's participants and the person write to the room at the same time:
// nobody is turned away.
func TestRoomWritesAtOnceAreAllKept(t *testing.T) {
	s := openFile(t)
	ctx := context.Background()
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	const each = writersEach
	atOnce(t, 3*each, func(i int) error {
		switch i % 3 {
		case 0:
			_, err := s.PostTurn(ctx, "g", "a", "mesaj", []string{"a"}, fmt.Sprintf("t%d", i))
			return err
		case 1:
			return s.PostDelivery(ctx, "g", "a", fmt.Sprintf("t%d", i), MessageTypeUserNotice, "haber", json.RawMessage(`{}`))
		default:
			_, err := s.SystemMessage(ctx, "g", "a", "sistem")
			return err
		}
	})
	wantSeqs(t, s, "g", 3*each)
}

// The same for the writes that change who is in the room.
func TestRoomMembershipWritesAtOnceAreAllKept(t *testing.T) {
	s := openFile(t)
	ctx := context.Background()
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	const each = writersEach
	for i := range each {
		for _, agent := range []string{fmt.Sprintf("leaves%d", i), fmt.Sprintf("returns%d", i)} {
			if _, err := s.Invite(ctx, "g", agent, "g."+agent, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	first, err := s.Post(ctx, "g", "a", "mesaj", nil)
	if err != nil {
		t.Fatal(err)
	}
	atOnce(t, 5*each, func(i int) error {
		n := i / 5
		switch i % 5 {
		case 0:
			agent := fmt.Sprintf("new%d", n)
			_, err := s.InviteUser(ctx, "g", agent, "g."+agent)
			return err
		case 1:
			_, err := s.Leave(ctx, "g", fmt.Sprintf("leaves%d", n), "bitti")
			return err
		case 2:
			return s.Rejoin(ctx, "g", fmt.Sprintf("returns%d", n))
		case 3:
			return s.AddMessageMentions(ctx, "g", first.Seq, []string{fmt.Sprintf("returns%d", n)})
		default:
			_, err := s.Post(ctx, "g", "a", "mesaj", nil)
			return err
		}
	})
	// 2*each invites and the first message before; an invite, a leave and a
	// message of each round after.
	wantSeqs(t, s, "g", 5*each+1)
}

// Closing, reopening and deleting rooms while another one is being written to.
func TestRoomStatusWritesAtOnceAreAllKept(t *testing.T) {
	s := openFile(t)
	ctx := context.Background()
	const each = writersEach
	for i := range each {
		for _, id := range []string{fmt.Sprintf("closes%d", i), fmt.Sprintf("reopens%d", i), fmt.Sprintf("deletes%d", i)} {
			if _, err := s.CreateRoom(ctx, id, "a", id+".a", t.TempDir(), 0, 0); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{fmt.Sprintf("reopens%d", i), fmt.Sprintf("deletes%d", i)} {
			if err := s.CloseRoom(ctx, id, CallerUser, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	atOnce(t, 4*each, func(i int) error {
		n := i / 4
		switch i % 4 {
		case 0:
			return s.CloseRoom(ctx, fmt.Sprintf("closes%d", n), CallerUser, "")
		case 1:
			_, err := s.ReopenRoom(ctx, fmt.Sprintf("reopens%d", n), CallerUser)
			return err
		case 2:
			return s.DeleteRoom(ctx, fmt.Sprintf("deletes%d", n))
		default:
			_, err := s.Post(ctx, "g", "a", "mesaj", nil)
			return err
		}
	})
	wantSeqs(t, s, "g", each)
}

// The goal and task writes read before they write too, and share the database
// with the room's.
func TestSessionWritesBesideRoomWritesAreAllKept(t *testing.T) {
	s := openFile(t)
	ctx := context.Background()
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	const each = writersEach
	var stopped []string
	for i := range each {
		for _, session := range []string{fmt.Sprintf("changes%d", i), fmt.Sprintf("counts%d", i)} {
			goal, err := s.CreateSessionGoal(ctx, NewGoal{SessionID: session, Objective: "iş", Source: GoalSourceUser, MaxTurns: 100})
			if err != nil {
				t.Fatal(err)
			}
			if session == fmt.Sprintf("counts%d", i) {
				if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: session, Status: GoalPaused, Actor: GoalActorUser}); err != nil {
					t.Fatal(err)
				}
				stopped = append(stopped, goal.ID)
			}
		}
		if _, err := s.CreateTask(ctx, NewTask{BoardID: fmt.Sprintf("board%d", i), Subject: "görev"}); err != nil {
			t.Fatal(err)
		}
	}
	atOnce(t, 6*each, func(i int) error {
		n := i / 6
		var err error
		switch i % 6 {
		case 0:
			_, err = s.CreateSessionGoal(ctx, NewGoal{SessionID: fmt.Sprintf("new%d", n), Objective: "iş", Source: GoalSourceUser, MaxTurns: 1})
		case 1:
			_, err = s.RecordGoalUsage(ctx, fmt.Sprintf("changes%d", n), GoalUsage{Tokens: 1})
		case 2:
			_, err = s.AddGoalTokens(ctx, fmt.Sprintf("counts%d", n), stopped[n], 1)
		case 3:
			_, err = s.CreateTask(ctx, NewTask{BoardID: fmt.Sprintf("board%d", n), Subject: "ikinci"})
		case 4:
			status := TaskCompleted
			_, err = s.UpdateTask(ctx, TaskUpdate{BoardID: fmt.Sprintf("board%d", n), ID: 1, Status: &status})
		default:
			_, err = s.Post(ctx, "g", "a", "mesaj", nil)
		}
		return err
	})
	wantSeqs(t, s, "g", each)
}

// The gateway pauses the goals as it starts, while rooms may already be written.
func TestPausingGoalsBesideRoomWritesSucceeds(t *testing.T) {
	s := openFile(t)
	ctx := context.Background()
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	atOnce(t, 2*writersEach, func(i int) error {
		if i%2 == 0 {
			_, err := s.PauseActiveGoals(ctx, "yeniden başladı")
			return err
		}
		_, err := s.Post(ctx, "g", "a", "mesaj", nil)
		return err
	})
	wantSeqs(t, s, "g", writersEach)
}
