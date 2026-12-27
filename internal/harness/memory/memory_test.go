package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestReadMissingFileIsEmptyNotError(t *testing.T) {
	s := newStore(t)

	// An agent asking about memory on a fresh machine should be told "nothing
	// yet", not handed a failure it has to reason about.
	for _, f := range []File{FileMemory, FileUser} {
		got, err := s.Read(f)
		if err != nil {
			t.Fatalf("Read(%s) on a fresh store: %v", f, err)
		}
		if got != "" {
			t.Fatalf("Read(%s) = %q, want empty", f, got)
		}
	}
}

func TestWriteAndReadRoundTrip(t *testing.T) {
	s := newStore(t)

	if err := s.Write(FileMemory, "Ada gofmt'siz commit istemiyor.\n"); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := s.Read(FileMemory)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got != "Ada gofmt'siz commit istemiyor.\n" {
		t.Fatalf("Read = %q", got)
	}
}

// TestWriteOverBudgetFailsAndLeavesFileIntact is the rule that makes the budget
// mean anything. A truncating write would drop whatever the agent considered
// least important last - which is exactly the judgement it should be making.
func TestWriteOverBudgetFailsAndLeavesFileIntact(t *testing.T) {
	s := newStore(t)
	original := "önceki içerik"
	if err := s.Write(FileUser, original); err != nil {
		t.Fatal(err)
	}

	tooBig := strings.Repeat("a", BudgetUser+1)
	err := s.Write(FileUser, tooBig)

	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("Write(over budget) = %v, want ErrBudgetExceeded", err)
	}
	got, _ := s.Read(FileUser)
	if got != original {
		t.Fatalf("file was modified by a rejected write: %q", got)
	}
	// The message has to tell the agent how far over it is, or it cannot
	// decide what to cut.
	if !strings.Contains(err.Error(), "1 fazla") {
		t.Fatalf("error = %q, want it to name the overflow", err)
	}
}

// TestBudgetCountsRunesNotBytes: this vault is Turkish. A byte budget would
// silently cost the user a third of their space.
func TestBudgetCountsRunesNotBytes(t *testing.T) {
	s := newStore(t)

	// Every rune here is 2 bytes, so a byte-based budget would reject this.
	content := strings.Repeat("ğ", BudgetUser)
	if utf8.RuneCountInString(content) != BudgetUser {
		t.Fatalf("test fixture is wrong: %d runes", utf8.RuneCountInString(content))
	}
	if len(content) <= BudgetUser {
		t.Fatal("test fixture is wrong: expected multi-byte runes")
	}

	if err := s.Write(FileUser, content); err != nil {
		t.Fatalf("exactly-at-budget write rejected: %v (byte counting?)", err)
	}
	if err := s.Write(FileUser, content+"ğ"); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("one rune over budget = %v, want ErrBudgetExceeded", err)
	}
}

func TestUnknownFileIsRejected(t *testing.T) {
	s := newStore(t)

	if _, err := s.Read(File("SOUL")); !errors.Is(err, ErrUnknownFile) {
		t.Fatalf("Read(unknown) = %v, want ErrUnknownFile", err)
	}
	if err := s.Write(File("SOUL"), "x"); !errors.Is(err, ErrUnknownFile) {
		t.Fatalf("Write(unknown) = %v, want ErrUnknownFile", err)
	}
}

func TestUsageReportsRemainingCapacity(t *testing.T) {
	s := newStore(t)
	if err := s.Write(FileMemory, strings.Repeat("a", 220)); err != nil {
		t.Fatal(err)
	}

	used, budget, err := s.Usage(FileMemory)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if used != 220 || budget != BudgetMemory {
		t.Fatalf("Usage = %d/%d, want 220/%d", used, budget, BudgetMemory)
	}
}

// TestBlockIsEmptyOnFreshInstall: a fresh machine should add nothing to the
// prompt, not a block explaining that there is nothing in it.
func TestBlockIsEmptyOnFreshInstall(t *testing.T) {
	s := newStore(t)

	block, err := s.Block()
	if err != nil {
		t.Fatalf("Block: %v", err)
	}
	if block != "" {
		t.Fatalf("Block = %q, want empty on a fresh store", block)
	}
}

func TestBlockShowsContentAndRemainingCapacity(t *testing.T) {
	s := newStore(t)
	if err := s.Write(FileUser, "Ada, İstanbul, Flutter + NestJS."); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(FileMemory, "Bu repoda testler `go test ./...` ile çalışır."); err != nil {
		t.Fatal(err)
	}

	block, err := s.Block()
	if err != nil {
		t.Fatalf("Block: %v", err)
	}

	for _, want := range []string{
		"Ada, İstanbul",
		"go test ./...",
		"USER.md",
		"MEMORY.md",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("Block missing %q:\n%s", want, block)
		}
	}
	// An agent that cannot see how full its memory is has no basis for
	// deciding when to consolidate.
	if !strings.Contains(block, "/1375") || !strings.Contains(block, "/2200") {
		t.Fatalf("Block does not show budgets:\n%s", block)
	}
	if !strings.Contains(block, "%") {
		t.Fatalf("Block does not show usage percentage:\n%s", block)
	}
	// The freeze contract has to be stated inside the block itself, because
	// the agent's only view of it is the prompt.
	if !strings.Contains(block, "dondurul") {
		t.Fatalf("Block does not explain that it is frozen:\n%s", block)
	}
}

func TestBlockOmitsAnEmptyFile(t *testing.T) {
	s := newStore(t)
	if err := s.Write(FileMemory, "sadece bu var"); err != nil {
		t.Fatal(err)
	}

	block, err := s.Block()
	if err != nil {
		t.Fatalf("Block: %v", err)
	}
	if strings.Contains(block, "USER.md") {
		t.Fatalf("Block includes an empty file's heading:\n%s", block)
	}
	if !strings.Contains(block, "MEMORY.md") {
		t.Fatalf("Block missing the populated file:\n%s", block)
	}
}

// TestBlockReflectsWritesWhenCalledAgain: Block itself always renders current
// state. Pinning is the caller's job - the harness renders once per session
// and keeps the text in the conversation (H4.1a, harness/memory_pin.go) - and
// this test pins which side owns that decision.
func TestBlockReflectsWritesWhenCalledAgain(t *testing.T) {
	s := newStore(t)
	if err := s.Write(FileMemory, "ilk"); err != nil {
		t.Fatal(err)
	}
	first, _ := s.Block()

	if err := s.Write(FileMemory, "ikinci"); err != nil {
		t.Fatal(err)
	}
	second, _ := s.Block()

	if !strings.Contains(first, "ilk") || strings.Contains(first, "ikinci") {
		t.Fatalf("first block = %q", first)
	}
	if !strings.Contains(second, "ikinci") {
		t.Fatalf("second block did not pick up the write: %q", second)
	}
}

func TestFilesArePrivate(t *testing.T) {
	s := newStore(t)
	if err := s.Write(FileUser, "kişisel"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(s.Dir(), "USER.md"))
	if err != nil {
		t.Fatal(err)
	}
	// Memory holds a user profile; it should not be world-readable.
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %v, want 0600", perm)
	}
}

func TestOpenCreatesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b", "memory")

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.Write(FileMemory, "x"); err != nil {
		t.Fatalf("Write into a freshly created dir: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("directory not created: %v", err)
	}
}
