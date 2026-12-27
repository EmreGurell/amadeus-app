package claudesessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var base = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func sessionData(t *testing.T, prompt string, extra ...any) []byte {
	lines := append([]any{userLine("u1", "", prompt)}, extra...)
	return jsonl(t, lines...)
}

func uid(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func TestListNewestFirstWithTitlesAndSkips(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "-work-a", uid(1)+".jsonl"), sessionData(t, "eski iş"), base)
	write(t, filepath.Join(root, "-work-a", uid(2)+".jsonl"), sessionData(t, "ilk istem",
		m{"type": "custom-title", "customTitle": "Yeniden adlandırılmış"}), base.Add(2*time.Hour))
	write(t, filepath.Join(root, "-work-b", uid(3)+".jsonl"), sessionData(t, "başka klasör"), base.Add(time.Hour))
	// not listed:
	write(t, filepath.Join(root, "-work-a", "not-a-uuid.jsonl"), sessionData(t, "x"), base)
	write(t, filepath.Join(root, "-work-a", "ABCDEF01-0000-4000-8000-000000000004.jsonl"), sessionData(t, "büyük harf"), base)
	write(t, filepath.Join(root, "-work-a", uid(5)+".jsonl"), jsonl(t, userLine("u1", "", "alt ajan", m{"isSidechain": true})), base)
	write(t, filepath.Join(root, "-work-a", uid(6)+".jsonl"), jsonl(t, m{"type": "file-history-snapshot"}), base)
	write(t, filepath.Join(root, "-work-a", uid(7)+".jsonl"), jsonl(t, userLine("u1", "", "<command-name>/clear</command-name>")), base)
	write(t, filepath.Join(root, "-work-a", uid(8), "subagents", uid(9)+".jsonl"), sessionData(t, "alt dosya"), base)

	res, err := New(root).List(ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range res.Sessions {
		got = append(got, s.ID[len(s.ID)-1:]+":"+s.Title+":"+s.Workdir)
	}
	equal(t, got, "2:Yeniden adlandırılmış:/work/proj", "3:başka klasör:/work/proj", "1:eski iş:/work/proj")
	if res.NextCursor != "" || res.Truncated {
		t.Fatalf("%+v", res)
	}
	if s := res.Sessions[0]; s.SizeBytes <= 0 || !s.UpdatedAt.Equal(base.Add(2*time.Hour)) || s.TooLarge {
		t.Fatalf("%+v", s)
	}
}

func TestListSkipsLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, uid(1)+".jsonl"), sessionData(t, "dışarıda"), base)
	if err := os.MkdirAll(filepath.Join(root, "-real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, uid(1)+".jsonl"), filepath.Join(root, "-real", uid(1)+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "-linked-dir")); err != nil {
		t.Fatal(err)
	}
	res, err := New(root).List(ListOptions{})
	if err != nil || len(res.Sessions) != 0 {
		t.Fatalf("links must not be followed: %+v %v", res, err)
	}
	if _, ok, _ := New(root).Find(uid(1)); ok {
		t.Fatal("Find must not return a link either")
	}
}

func TestListMissingRootIsEmpty(t *testing.T) {
	res, err := New(filepath.Join(t.TempDir(), "yok")).List(ListOptions{})
	if err != nil || len(res.Sessions) != 0 || res.Sessions == nil {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestListPagesAndSearch(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= 7; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("-w%d", i%2), uid(i)+".jsonl"), sessionData(t, fmt.Sprintf("iş numarası %d", i)), base.Add(time.Duration(i)*time.Minute))
	}
	l := New(root)
	var ids []string
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		res, err := l.List(ListOptions{Limit: 3, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range res.Sessions {
			ids = append(ids, s.ID[len(s.ID)-1:])
		}
		if cursor = res.NextCursor; cursor == "" {
			break
		}
	}
	equal(t, ids, "7", "6", "5", "4", "3", "2", "1")

	res, _ := l.List(ListOptions{Query: "NUMARASı 3"})
	if len(res.Sessions) != 1 || !strings.HasSuffix(res.Sessions[0].ID, "3") {
		t.Fatalf("%+v", res)
	}
	res, _ = l.List(ListOptions{Query: "/work/proj"}) // the folder is searched too
	if len(res.Sessions) != 7 {
		t.Fatalf("%d", len(res.Sessions))
	}
	if _, err := l.List(ListOptions{Cursor: "garbage"}); err != ErrBadCursor {
		t.Fatalf("err = %v", err)
	}
}

func TestListSearchBoundSaysTruncated(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= maxExamine+20; i++ {
		write(t, filepath.Join(root, "-w", uid(i)+".jsonl"), sessionData(t, "boş"), base.Add(time.Duration(i)*time.Second))
	}
	l := New(root)
	res, err := l.List(ListOptions{Query: "yok böyle bir şey"})
	if err != nil || !res.Truncated || res.NextCursor == "" || len(res.Sessions) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	// continuing from the cursor reaches the rest
	res, _ = l.List(ListOptions{Query: "yok böyle bir şey", Cursor: res.NextCursor})
	if res.Truncated || res.NextCursor != "" {
		t.Fatalf("%+v", res)
	}
}

func TestListTitleComesFromTheTail(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "-w", uid(1)+".jsonl")
	data := sessionData(t, "ilk istem")
	data = append(data, []byte(strings.Repeat(`{"type":"attachment","uuid":"x","pad":"`+strings.Repeat("p", 2000)+`"}`+"\n", 300))...) // >128 KiB
	data = append(data, jsonl(t, m{"type": "ai-title", "aiTitle": "Sondaki başlık"})...)
	write(t, path, data, base)
	res, _ := New(root).List(ListOptions{})
	if len(res.Sessions) != 1 || res.Sessions[0].Title != "Sondaki başlık" {
		t.Fatalf("%+v", res)
	}
}

func TestListCacheFollowsMtimeAndSize(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "-w", uid(1)+".jsonl")
	write(t, path, sessionData(t, "birinci"), base)
	l := New(root)
	if res, _ := l.List(ListOptions{}); res.Sessions[0].Title != "birinci" {
		t.Fatal("first")
	}
	// same size, same mtime: the cached row is used (no read happens)
	write(t, path, sessionData(t, "ikinci!"), base)
	if res, _ := l.List(ListOptions{}); res.Sessions[0].Title != "birinci" {
		t.Fatal("expected the cached title while path+mtime+size are unchanged")
	}
	write(t, path, sessionData(t, "ikinci!"), base.Add(time.Minute))
	if res, _ := l.List(ListOptions{}); res.Sessions[0].Title != "ikinci!" {
		t.Fatal("a new mtime must invalidate the cache")
	}
}

func TestListTooLarge(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "-w", uid(1)+".jsonl")
	write(t, path, sessionData(t, "dev dosya"), base)
	if err := os.Truncate(path, MaxCopyBytes+1); err != nil { // sparse
		t.Fatal(err)
	}
	res, _ := New(root).List(ListOptions{})
	if len(res.Sessions) != 1 || !res.Sessions[0].TooLarge {
		t.Fatalf("%+v", res)
	}
}

func TestFindUsesTheWalkOnly(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "-a", uid(1)+".jsonl"), sessionData(t, "eski"), base)
	write(t, filepath.Join(root, "-b", uid(1)+".jsonl"), sessionData(t, "yeni"), base.Add(time.Hour))
	l := New(root)
	e, ok, err := l.Find(uid(1))
	if err != nil || !ok || !strings.Contains(e.rel, "-b") {
		t.Fatalf("%v %v %v", e, ok, err)
	}
	write(t, filepath.Join(root, "-a", "abcdef01-0000-4000-8000-000000000004.jsonl"), sessionData(t, "x"), base)
	for _, bad := range []string{"", "../x", uid(1) + "/..", "ABCDEF01-0000-4000-8000-000000000004", "-a/" + uid(1)} {
		if _, ok, _ := l.Find(bad); ok {
			t.Fatalf("%q found", bad)
		}
	}
	if _, ok, _ := l.Find(uid(2)); ok {
		t.Fatal("unknown id found")
	}
}

// A project folder swapped for a link after the walk does not lead out of the root.
func TestFolderSwappedForALinkIsNotFollowed(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	data := jsonl(t, userLine("u1", "", "gizli"))
	write(t, filepath.Join(root, "-p", id1+".jsonl"), data, time.Time{})
	write(t, filepath.Join(outside, id1+".jsonl"), data, time.Time{})
	l := New(root)
	e, ok, err := l.Find(id1)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "-p")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "-p")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Import(e, t.TempDir(), "/work/proj"); err == nil {
		t.Fatal("the link was followed")
	}
	if l.summarize(e).listable {
		t.Fatal("the linked file was read for the listing")
	}
}
