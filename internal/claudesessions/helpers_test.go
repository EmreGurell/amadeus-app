package claudesessions

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type m = map[string]any

func jsonl(t *testing.T, lines ...any) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func userLine(uuid, parent, text string, extra ...m) m {
	l := m{"type": "user", "uuid": uuid, "parentUuid": parent, "isSidechain": false, "cwd": "/work/proj",
		"message": m{"role": "user", "content": text}}
	for _, e := range extra {
		for k, v := range e {
			l[k] = v
		}
	}
	return l
}

func assistantLine(uuid, parent string, blocks ...m) m {
	content := make([]any, len(blocks))
	for i, b := range blocks {
		content[i] = b
	}
	return m{"type": "assistant", "uuid": uuid, "parentUuid": parent, "isSidechain": false, "cwd": "/work/proj",
		"message": m{"role": "assistant", "id": "msg_" + uuid, "model": "claude-test-1", "content": content}}
}

func textBlock(s string) m { return m{"type": "text", "text": s} }

func toolResultLine(uuid, parent, toolUseID string, content any, isErr bool) m {
	return m{"type": "user", "uuid": uuid, "parentUuid": parent, "isSidechain": false,
		"message": m{"role": "user", "content": []any{m{"type": "tool_result", "tool_use_id": toolUseID, "content": content, "is_error": isErr}}}}
}

func write(t *testing.T, path string, data []byte, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func historyOf(t *testing.T, data []byte) History {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	write(t, path, data, time.Time{})
	h, err := ReadHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func texts(items []Item) []string {
	var out []string
	for _, it := range items {
		s := it.Kind
		if it.Text != nil {
			s += ":" + *it.Text
		}
		if it.Tool != nil {
			s += ":" + *it.Tool
		}
		out = append(out, s)
	}
	return out
}

const id1 = "11111111-1111-4111-8111-111111111111"
const id2 = "22222222-2222-4222-8222-222222222222"
const id3 = "33333333-3333-4333-8333-333333333333"
