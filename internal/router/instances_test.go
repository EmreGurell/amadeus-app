package router

import "testing"

func TestInstanceTableAddGetDelete(t *testing.T) {
	tbl := NewInstanceTable()

	tbl.Add(Instance{SessionID: "sess-1", AgentID: "hera", AgentName: "Hera"})

	inst, ok := tbl.Get("sess-1")
	if !ok {
		t.Fatal("Get(sess-1): not found after Add")
	}
	if inst.AgentID != "hera" || inst.AgentName != "Hera" {
		t.Fatalf("Get(sess-1) = %+v, want AgentID=hera AgentName=Hera", inst)
	}
	if inst.StartedAt.IsZero() || inst.UpdatedAt.IsZero() {
		t.Fatalf("Get(sess-1) = %+v, want StartedAt/UpdatedAt stamped", inst)
	}

	tbl.Delete("sess-1")
	if _, ok := tbl.Get("sess-1"); ok {
		t.Fatal("Get(sess-1): still found after Delete")
	}
}

func TestInstanceTableUpdate(t *testing.T) {
	tbl := NewInstanceTable()
	tbl.Add(Instance{SessionID: "sess-1", AgentID: "hera", AgentName: "Hera"})

	first, _ := tbl.Get("sess-1")

	if ok := tbl.Update("sess-1", "claude-1", "claude"); !ok {
		t.Fatal("Update(sess-1): expected true, got false")
	}

	inst, ok := tbl.Get("sess-1")
	if !ok {
		t.Fatal("Get(sess-1): not found after Update")
	}
	if inst.AccountID != "claude-1" || inst.Brand != "claude" {
		t.Fatalf("Get(sess-1) = %+v, want AccountID=claude-1 Brand=claude", inst)
	}
	if !inst.UpdatedAt.After(first.UpdatedAt) && inst.UpdatedAt != first.UpdatedAt {
		t.Fatalf("UpdatedAt did not advance: first=%v, after update=%v", first.UpdatedAt, inst.UpdatedAt)
	}
}

func TestInstanceTableUpdateUnknownSessionReturnsFalse(t *testing.T) {
	tbl := NewInstanceTable()
	if ok := tbl.Update("does-not-exist", "claude-1", "claude"); ok {
		t.Fatal("Update(does-not-exist): expected false, got true")
	}
}

func TestInstanceTableDeleteUnknownSessionIsNoop(t *testing.T) {
	tbl := NewInstanceTable()
	tbl.Delete("does-not-exist") // must not panic
}

func TestInstanceTableList(t *testing.T) {
	tbl := NewInstanceTable()
	tbl.Add(Instance{SessionID: "sess-1", AgentID: "hera"})
	tbl.Add(Instance{SessionID: "sess-2", AgentID: "hades"})

	list := tbl.List()
	if len(list) != 2 {
		t.Fatalf("List() = %v, want 2 entries", list)
	}

	seen := map[string]bool{}
	for _, inst := range list {
		seen[inst.SessionID] = true
	}
	if !seen["sess-1"] || !seen["sess-2"] {
		t.Fatalf("List() = %+v, want sess-1 and sess-2", list)
	}
}

func TestInstanceTableAddOverwritesExistingSession(t *testing.T) {
	tbl := NewInstanceTable()
	tbl.Add(Instance{SessionID: "sess-1", AgentID: "hera"})
	tbl.Add(Instance{SessionID: "sess-1", AgentID: "hades"})

	if len(tbl.List()) != 1 {
		t.Fatalf("List() = %v, want exactly 1 entry (Add should overwrite, not duplicate)", tbl.List())
	}
	inst, _ := tbl.Get("sess-1")
	if inst.AgentID != "hades" {
		t.Fatalf("Get(sess-1).AgentID = %q, want hades (second Add should win)", inst.AgentID)
	}
}
