package taskmodels

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(filepath.Join(t.TempDir(), "state", FileName))
}

func TestMissingFileIsNoSetting(t *testing.T) {
	s := newTestStore(t)
	if c, ok, err := s.Load(); err != nil || ok || c != (Compaction{}) {
		t.Fatalf("Load = %+v %v %v", c, ok, err)
	}
	var nilStore *Store
	if _, ok := nilStore.Compaction(); ok {
		t.Fatal("nil store has a setting")
	}
}

func TestSetLoadClear(t *testing.T) {
	s := newTestStore(t)
	if err := s.SetCompaction(Compaction{AccountID: " ol ", Model: " qwen3:8b ", ContextWindow: 32_768}); err != nil {
		t.Fatal(err)
	}
	c, ok, err := s.Load()
	if err != nil || !ok || c != (Compaction{AccountID: "ol", Model: "qwen3:8b", ContextWindow: 32_768}) {
		t.Fatalf("Load = %+v %v %v", c, ok, err)
	}
	info, err := os.Stat(s.Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, %v", info.Mode(), err)
	}
	if err := s.ClearCompaction(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Load(); ok || err != nil {
		t.Fatalf("after clear: %v %v", ok, err)
	}
}

func TestValidate(t *testing.T) {
	for _, c := range []Compaction{
		{Model: "m"}, {AccountID: "a"}, {AccountID: "a", Model: " "},
		{AccountID: "a", Model: "m", ContextWindow: MinContextWindow - 1},
		{AccountID: "a", Model: "m", ContextWindow: MaxContextWindow + 1},
		{AccountID: "a", Model: "m", ContextWindow: -1},
	} {
		if c.Validate() == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	for _, c := range []Compaction{{AccountID: "a", Model: "m"}, {AccountID: "a", Model: "m", ContextWindow: MinContextWindow}} {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v refused: %v", c, err)
		}
	}
}

// Names are free text with a bounded shape: no catalog check, a length cap,
// no control characters or line breaks. A file holding a bad one is "not set"
// for a turn.
func TestValidateNameShape(t *testing.T) {
	long := strings.Repeat("m", MaxModelLength+1)
	for name, c := range map[string]Compaction{
		"model too long":          {AccountID: "a", Model: long},
		"account too long":        {AccountID: strings.Repeat("a", MaxAccountIDLength+1), Model: "m"},
		"model newline":           {AccountID: "a", Model: "qwen3\n:8b"},
		"model carriage return":   {AccountID: "a", Model: "qwen3\r8b"},
		"model tab":               {AccountID: "a", Model: "qwen3\t8b"},
		"model NUL":               {AccountID: "a", Model: "qwen3\x008b"},
		"model DEL":               {AccountID: "a", Model: "qwen3\x7f"},
		"model line separator":    {AccountID: "a", Model: "qwen3\xe2\x80\xa88b"},
		"account newline":         {AccountID: "ol\nx", Model: "m"},
		"account escape":          {AccountID: "ol\x1b[2J", Model: "m"},
		"model C1 control":        {AccountID: "a", Model: "qwen3\u00858b"},
		"model paragraph sep":     {AccountID: "a", Model: "m\xe2\x80\xa9x"},
		"model unicode too long ": {AccountID: "a", Model: strings.Repeat("ç", MaxModelLength+1)},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), c.Model) && c.Model != "m" || strings.Contains(err.Error(), c.AccountID) && c.AccountID != "a" {
			t.Errorf("%s: message repeats the value: %v", name, err)
		}
	}
	for _, c := range []Compaction{
		{AccountID: "a", Model: strings.Repeat("m", MaxModelLength)},
		{AccountID: strings.Repeat("a", MaxAccountIDLength), Model: "m"},
		{AccountID: "a", Model: strings.Repeat("ç", MaxModelLength)},
		{AccountID: "lm-studio", Model: "lmstudio-community/Qwen2.5 7B Instruct GGUF@q4_k_m"},
		{AccountID: "a", Model: "  qwen3:8b\n"}, // surrounding space is trimmed, not refused
	} {
		if err := c.Validate(); err != nil {
			t.Errorf("%q refused: %v", c.Model, err)
		}
	}

	s := newTestStore(t)
	if err := s.SetCompaction(Compaction{AccountID: "a", Model: "x\ny"}); err == nil {
		t.Fatal("SetCompaction stored a model with a line break")
	}
	if _, err := os.Stat(s.Path()); err == nil {
		t.Fatal("a refused setting wrote the file")
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	for _, raw := range []string{
		`{"compaction":{"account_id":"a","model":"x\ny"}}`,
		`{"compaction":{"account_id":"a","model":"` + long + `"}}`,
		`{"compaction":{"account_id":"a\u0007","model":"m"}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.Path(), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.Load(); ok || err == nil {
			t.Errorf("Load(%.60s) = %v %v, want an error", raw, ok, err)
		}
		if c, ok := s.Compaction(); ok || c != (Compaction{}) {
			t.Errorf("Compaction(%.60s) = %+v %v, want not set", raw, c, ok)
		}
	}
}

// A newer binary's keys and fields are read past and kept on write.
func TestUnknownKeysAreIgnoredAndKept(t *testing.T) {
	s := newTestStore(t)
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"title":{"account_id":"x","model":"y"},"compaction":{"account_id":"a","model":"m","future":true}}`
	if err := os.WriteFile(s.Path(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, ok := s.Compaction(); !ok || c.AccountID != "a" {
		t.Fatalf("Compaction = %+v %v", c, ok)
	}
	if err := s.SetCompaction(Compaction{AccountID: "b", Model: "n"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.Path())
	var back map[string]json.RawMessage
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	var title bytes.Buffer
	if err := json.Compact(&title, back["title"]); err != nil || title.String() != `{"account_id":"x","model":"y"}` ||
		!strings.Contains(string(back["compaction"]), `"b"`) {
		t.Fatalf("file = %s", data)
	}
}

// A broken file is "not set" for a turn, said once in the log however many
// turns ask; a new choice replaces it.
func TestBrokenFile(t *testing.T) {
	s := newTestStore(t)
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, content := range []string{"{bozuk", `{"compaction":{"account_id":"a","model":"m","context_window":1}}`, `{"compaction":"metin"}`} {
		logs.Reset()
		if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ {
			if _, ok := s.Compaction(); ok {
				t.Fatalf("%q: broken setting used", content)
			}
		}
		if n := strings.Count(logs.String(), "okunamadı"); n != 1 {
			t.Fatalf("%q: logged %d times: %s", content, n, logs.String())
		}
	}
	if err := os.WriteFile(s.Path(), []byte("{bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCompaction(Compaction{AccountID: "a", Model: "m"}); err != nil {
		t.Fatalf("Set over a broken file: %v", err)
	}
	if c, ok := s.Compaction(); !ok || c.AccountID != "a" {
		t.Fatalf("after Set = %+v %v", c, ok)
	}
}
