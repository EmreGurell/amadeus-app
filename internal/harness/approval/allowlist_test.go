package approval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAllowlistMissingFileIsEmptyNotError(t *testing.T) {
	a, err := LoadAllowlist(filepath.Join(t.TempDir(), "yok.json"))
	if err != nil {
		t.Fatalf("LoadAllowlist(missing): %v", err)
	}
	if len(a.List()) != 0 {
		t.Fatalf("List() = %v, want empty", a.List())
	}
}

// TestAllowlistCorruptFileIsAnError: silently resetting would either ask the
// user for everything again or, in the other direction, drop permissions they
// still expect. Neither should happen without them knowing.
func TestAllowlistCorruptFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	if err := os.WriteFile(path, []byte("{bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadAllowlist(path); err == nil {
		t.Fatal("LoadAllowlist(corrupt) = nil error, want an error")
	}
}

func TestGrantAndRevokeRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	a, _ := LoadAllowlist(path)

	if err := a.Grant("hera", "Bash:go test", "go test ./..."); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if !a.Allows("hera", "Bash:go test") {
		t.Fatal("granted signature is not allowed")
	}

	reloaded, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Allows("hera", "Bash:go test") {
		t.Fatal("grant did not survive a reload")
	}

	if err := reloaded.Revoke("hera", "Bash:go test"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	again, _ := LoadAllowlist(path)
	if again.Allows("hera", "Bash:go test") {
		t.Fatal("revoked signature is still allowed after reload")
	}
}

// TestAllowlistGrantIsScopedToItsAgent is OA-06's core regression test
// (2026-09-13 audit): a signature granted "always" for one agent must never
// silently apply to a different one - the exact live evidence was
// InviteAgent:*/SendMessage:* granted once and then permanently open to
// every agent and room.
func TestAllowlistGrantIsScopedToItsAgent(t *testing.T) {
	a, _ := LoadAllowlist("")
	if err := a.Grant("hera", "InviteAgent:*", "hera görevi"); err != nil {
		t.Fatal(err)
	}
	if !a.Allows("hera", "InviteAgent:*") {
		t.Fatal("hera's own grant is not allowed for hera")
	}
	if a.Allows("coder", "InviteAgent:*") {
		t.Fatal("hera's grant leaked to a different agent (coder) - OA-06 regression")
	}
	if a.Allows("", "InviteAgent:*") {
		t.Fatal("hera's grant leaked to an identity-less caller - OA-06 regression")
	}
}

// TestAllowlistPreOA06GlobalEntryStillAppliesToEveryAgent covers the
// deliberate backward-compat contract: an entry already on disk before
// AgentID existed (empty AgentID) keeps meaning "every agent", forever - no
// migration silently narrows or widens it (Entry's own doc). Loads a raw
// pre-OA-06 JSON shape directly rather than using Grant, which never writes
// one itself anymore.
func TestAllowlistPreOA06GlobalEntryStillAppliesToEveryAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	legacy := `[{"signature":"Bash:git status","granted_at":"2026-01-01T00:00:00Z","summary":"eski format"}]`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{"hera", "coder", ""} {
		if !a.Allows(agentID, "Bash:git status") {
			t.Errorf("Allows(%q, ...) = false, want a pre-OA-06 global entry to still apply to every agent", agentID)
		}
	}
}

// TestAllowlistStoresSummaryForReview: a bare signature does not remind anyone
// months later what they actually said yes to. This file is meant to be read
// and pruned by a human.
func TestAllowlistStoresSummaryForReview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	a, _ := LoadAllowlist(path)
	if err := a.Grant("hera", "Bash:git push", "git push origin feat/x"); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries []Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("file is not readable JSON: %v", err)
	}
	if len(entries) != 1 || entries[0].Summary != "git push origin feat/x" {
		t.Fatalf("entries = %+v, want the summary preserved", entries)
	}
	if entries[0].GrantedAt.IsZero() {
		t.Fatal("granted_at not recorded")
	}
	// Indented so a human can actually read it.
	if !strings.Contains(string(data), "\n  ") {
		t.Fatalf("file is not indented for review:\n%s", data)
	}
}

func TestAllowlistIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	a, _ := LoadAllowlist(path)
	if err := a.Grant("hera", "Bash:x", ""); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %v, want 0600", perm)
	}
}

// TestAllowlistWritesAtomically: a truncated file after a crash would fail to
// load and block the next session entirely (LoadAllowlist treats corrupt as an
// error, by design).
func TestAllowlistWritesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allowlist.json")
	a, _ := LoadAllowlist(path)

	for i := 0; i < 5; i++ {
		if err := a.Grant("hera", "Bash:cmd"+string(rune('a'+i)), "x"); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file %q left behind", e.Name())
		}
	}
	if _, err := LoadAllowlist(path); err != nil {
		t.Fatalf("file unreadable after repeated writes: %v", err)
	}
}

func TestAllowlistListIsSorted(t *testing.T) {
	a, _ := LoadAllowlist("")
	for _, s := range []string{"Bash:git push", "Bash:go test", "Edit:internal/*"} {
		if err := a.Grant("hera", s, ""); err != nil {
			t.Fatal(err)
		}
	}

	list := a.List()
	for i := 1; i < len(list); i++ {
		if list[i-1].Signature > list[i].Signature {
			t.Fatalf("List() is not sorted: %v", list)
		}
	}
}

func TestGrantRejectsEmptySignature(t *testing.T) {
	a, _ := LoadAllowlist("")
	if err := a.Grant("hera", "", "x"); err == nil {
		t.Fatal("Grant(signature=\"\") = nil error")
	}
}

func TestM10105ConcurrentGrantsPersistAllEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if err := a.Grant("helper", fmt.Sprintf("read:%d", i), "fixture"); err != nil {
				t.Error(err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	disk, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(disk.List()) != 32 {
		t.Fatalf("persisted %d grants, want 32", len(disk.List()))
	}
}
