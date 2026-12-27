package conversation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"amadeus/internal/harness"
)

func TestStoreRoundTripSurvivesReopenWithToolLinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "conversations")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	want := []harness.Message{
		{Role: harness.RoleUser, Content: "dosyayı oku"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{
			ID: "call-17", Name: "Read", Input: json.RawMessage(`{"path":"a.txt"}`),
		}}},
		{Role: harness.RoleTool, Content: "içerik", ToolCallID: "call-17", ToolName: "Read"},
	}
	if err := store.Save("session-a", want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := reopened.Load("session-a")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("konuşma = %#v, want %#v", got, want)
	}
	if got[1].ToolCalls[0].ID != "call-17" || got[2].ToolCallID != "call-17" {
		t.Fatal("araç çağrısı ile sonucu bağlayan kimlikler kayboldu")
	}

	if _, err := reopened.Load("session-b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("başka session Load hatası = %v, want ErrNotFound", err)
	}
	if mode := fileMode(t, dir); mode != 0o700 {
		t.Errorf("dizin izni = %o, want 700", mode)
	}
	if mode := fileMode(t, filepath.Join(dir, "session-a.json")); mode != 0o600 {
		t.Errorf("dosya izni = %o, want 600", mode)
	}
}

func TestLoadCorruptConversationReturnsError(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir(), "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := store.Load("broken")
	if err == nil {
		t.Fatalf("Load = %#v, nil; bozuk dosya sessizce boş konuşmaya dönüştü", got)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("bozuk dosya ErrNotFound olarak gizlendi: %v", err)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s): %v", path, err)
	}
	return info.Mode().Perm()
}

// Create never replaces a conversation, even one written by a concurrent
// Create of the same id: exactly one wins, the file is whole, no temp file
// is left behind. Remove deletes it; a missing one is fine.
func TestCreateIsExclusiveAndRemoveDeletes(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first := []harness.Message{{Role: harness.RoleUser, Content: "ilk"}}
	if err := store.Save("s-var", first); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("s-var", []harness.Message{{Role: harness.RoleUser, Content: "ikinci"}}); !errors.Is(err, ErrExists) {
		t.Fatalf("Create over Save = %v", err)
	}
	if got, _ := store.Load("s-var"); !reflect.DeepEqual(got, first) {
		t.Fatalf("Create replaced the conversation: %+v", got)
	}

	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			errs <- store.Create("s-yeni", []harness.Message{{Role: harness.RoleUser, Content: string(rune('a' + i))}})
		}(i)
	}
	won := 0
	for i := 0; i < n; i++ {
		switch err := <-errs; {
		case err == nil:
			won++
		case !errors.Is(err, ErrExists):
			t.Fatal(err)
		}
	}
	if got, err := store.Load("s-yeni"); won != 1 || err != nil || len(got) != 1 {
		t.Fatalf("winners = %d, conversation = %+v, %v", won, got, err)
	}
	entries, _ := os.ReadDir(store.Dir())
	if len(entries) != 2 {
		t.Fatalf("files left: %d", len(entries))
	}

	if err := store.Remove("s-yeni"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("s-yeni"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after Remove: %v", err)
	}
	if err := store.Remove("s-yeni"); err != nil {
		t.Fatalf("second Remove: %v", err)
	}
	if err := CheckSessionID("../x"); err == nil {
		t.Fatal("CheckSessionID accepted a path")
	}
}
