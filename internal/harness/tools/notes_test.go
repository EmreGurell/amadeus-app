package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
)

type storeHost struct{ s *notes.Store }

func (h storeHost) WriteNote(_ context.Context, write func(*notes.Store) (notes.Change, error)) (notes.Change, error) {
	return write(h.s)
}

func TestMemoryWrite(t *testing.T) {
	root := t.TempDir()
	put := func(name, body string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(root, name))
		return string(data)
	}
	put("İş/Plan.md", "bir iki bir\n")
	put("Ev/Liste.md", "süt\n")
	put("Kasa/k.md", "gizli\n")
	if err := os.Symlink(filepath.Join(root, "Ev"), filepath.Join(root, "İş", "kapi")); err != nil {
		t.Fatal(err)
	}
	store := notes.New(vaultread.New(root, []string{"Kasa/"}), filepath.Join(t.TempDir(), "h"))
	run := func(tool Tool, in map[string]any) Result {
		raw, _ := json.Marshal(in)
		return tool.Execute(context.Background(), raw)
	}
	type in = map[string]any
	all := NewNotesWrite(storeHost{store}, nil, "Hera")
	for _, step := range []struct {
		in   in
		ok   bool
		file string
		want string
	}{
		{in{"action": "create", "path": "Yeni/Not.md", "content": "merhaba"}, true, "Yeni/Not.md", "merhaba\n"},
		{in{"action": "create", "path": "Yeni/Not.md", "content": "x"}, false, "Yeni/Not.md", "merhaba\n"},
		{in{"action": "append", "path": "Yeni/Not.md", "content": "ek"}, true, "Yeni/Not.md", "merhaba\nek\n"},
		{in{"action": "append", "path": "Yeni/Yok.md", "content": "ek"}, false, "Yeni/Yok.md", ""},
		{in{"action": "replace", "path": "İş/Plan.md", "old_text": "bir", "new_text": "x"}, false, "İş/Plan.md", "bir iki bir\n"},
		{in{"action": "replace", "path": "İş/Plan.md", "old_text": "iki", "new_text": "üç"}, true, "İş/Plan.md", "bir üç bir\n"},
		{in{"action": "append", "path": "Kasa/k.md", "content": "x"}, false, "Kasa/k.md", "gizli\n"},
		{in{"action": "create", "path": "../disari.md", "content": "x"}, false, "", ""},
		{in{"action": "create", "path": "bos.md"}, false, "bos.md", ""},
		{in{"action": "write", "path": "a.md", "content": "x"}, false, "a.md", ""},
		{in{"action": "delete", "path": "Yeni/Not.md"}, true, "Yeni/Not.md", ""},
	} {
		res := run(all, step.in)
		if res.IsError == step.ok || (step.file != "" && get(step.file) != step.want) {
			t.Errorf("%v: %+v, now %q", step.in, res, get(step.file))
		}
		if strings.Contains(res.Output, root) {
			t.Errorf("full path in %q", res.Content)
		}
	}
	list, err := store.Changes(10)
	if err != nil || len(list) != 4 || list[0].By != "Hera" {
		t.Fatalf("%+v %v", list, err)
	}
	if res := run(all, in{"action": "create", "path": "anahtar.md", "content": "ghp_" + strings.Repeat("a1B2", 9)}); res.IsError || strings.Contains(get("anahtar.md"), "ghp_a1B2") {
		t.Fatalf("a secret was written: %+v", res)
	}

	// An agent with its own folders writes in them alone, a link or not.
	work := NewNotesWrite(storeHost{store}, []string{"İş"}, "")
	for _, p := range []string{"Ev/Liste.md", "İş/kapi/Liste.md"} {
		if res := run(work, in{"action": "append", "path": p, "content": "x"}); !res.IsError || get("Ev/Liste.md") != "süt\n" {
			t.Errorf("%s: %+v", p, res)
		}
	}
	if res := run(work, in{"action": "create", "path": "kok.md", "content": "x"}); !res.IsError {
		t.Error("written outside the scope")
	}
	if res := run(work, in{"action": "create", "path": "İş/yeni.md", "content": "x"}); res.IsError {
		t.Errorf("%+v", res)
	}
	if res := run(NewNotesWrite(storeHost{store}, []string{"Yok"}, ""), in{"action": "create", "path": "b.md", "content": "x"}); !res.IsError {
		t.Error("an agent whose folders are gone wrote elsewhere")
	}
}
