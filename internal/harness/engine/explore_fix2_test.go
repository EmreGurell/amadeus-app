package engine

import (
	"slices"
	"testing"

	"amadeus/internal/harness/tools"
)

// H6.3a review round 2: whether a turn is a search worker's comes from the mark
// the gateway put on it, never from the agent table, so it cannot change while
// the turn is built.

func workerToolSet(f *sharedTasksFixture) []string {
	w := slices.Clone(tools.ExploreWorkerToolNames(f.d.KnowledgeGraph != nil))
	slices.Sort(w)
	return w
}

func exploreSortedNames(r *tools.Registry) []string {
	n := slices.Clone(r.Names())
	slices.Sort(n)
	return n
}

// A real agent that appears under the worker's id after the search was queued
// does not turn the worker into that agent: Build, BuildBridge and Resolve all
// still see a worker, and none gives it the agent's tools.
func TestExploreWorkerStaysAWorkerWhenARealAgentAppearsLater(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	req := f.seatWorker(t, "explore-late111111")
	if err := f.d.Agents.Add(nativeAgent("explore-late111111", "ollama")); err != nil {
		t.Fatal(err)
	}
	if !f.d.exploreWorker(req) {
		t.Fatal("kayıt sonradan eklenince işaretli işçi işçi olmaktan çıktı")
	}
	want := workerToolSet(f)
	built, err := f.d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := exploreSortedNames(built.Registry); !slices.Equal(got, want) {
		t.Fatalf("Build işçisi %v, beklenen %v", got, want)
	}
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := exploreSortedNames(b.Registry); !slices.Equal(got, want) {
		t.Fatalf("BuildBridge işçisi %v, beklenen %v", got, want)
	}
	agent, account, _, err := f.d.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if account.ID != "ollama-1" || agent.Name != "Arama" {
		t.Fatalf("Resolve işçiyi gerçek ajan gibi çözdü: %+v %+v", agent, account)
	}
}

// The reverse: a real agent removed after the turn was queued does not make an
// unmarked turn a worker, and a marked worker does not need the table at all.
func TestExploreClassificationNeverReadsTheAgentTable(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	if err := f.d.Agents.Add(nativeAgent("explore-real2222", "ollama")); err != nil {
		t.Fatal(err)
	}
	unmarked := f.seatWorker(t, "explore-real2222")
	unmarked.ExploreWorker = false
	if f.d.exploreWorker(unmarked) {
		t.Fatal("işaretsiz tur (gerçek ajan) işçi sayıldı")
	}
	if err := f.d.Agents.Remove("explore-real2222"); err != nil {
		t.Fatal(err)
	}
	if f.d.exploreWorker(unmarked) {
		t.Fatal("kayıt silinince işaretsiz tur işçi sayıldı")
	}
	// A seat and a worker-shaped id make nothing a worker without the mark.
	made := f.seatWorker(t, "explore-made3333333")
	made.ExploreWorker = false
	if f.d.exploreWorker(made) {
		t.Fatal("işaret olmadan işçi sayıldı")
	}
}
