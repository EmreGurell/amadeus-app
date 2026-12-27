package instructions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noAbs fails when the prompt text carries any absolute path of the sandbox.
func noAbs(t *testing.T, text string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if strings.Contains(text, d) {
			t.Fatalf("absolute path %q leaked into the prompt:\n%s", d, text)
		}
		if real, err := filepath.EvalSymlinks(d); err == nil && strings.Contains(text, real) {
			t.Fatalf("resolved path %q leaked into the prompt:\n%s", real, text)
		}
	}
}

// --- 1. mutlak yol sızmaz ---

func TestNoAbsolutePathInAnyCutCase(t *testing.T) {
	big := strings.Repeat("x", MaxBytes*2)
	cases := map[string]func(t *testing.T, root string) string{
		"plain cut": func(t *testing.T, root string) string {
			write(t, filepath.Join(root, "AGENTS.md"), big)
			return root
		},
		"cut inside import": func(t *testing.T, root string) string {
			write(t, filepath.Join(root, "AGENTS.md"), "baş\n@docs/big.md\nson")
			write(t, filepath.Join(root, "docs", "big.md"), big)
			return root
		},
		"only-noted file": func(t *testing.T, root string) string {
			sub := filepath.Join(root, "sub")
			write(t, filepath.Join(root, "AGENTS.md"), big)
			write(t, filepath.Join(sub, "AGENTS.md"), "alt")
			return sub
		},
		"import note": func(t *testing.T, root string) string {
			write(t, filepath.Join(root, "AGENTS.md"), "@../dis.md\n@/etc/passwd\n")
			return root
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			base := sandbox(t)
			root := repo(t, base)
			wd := setup(t, root)
			res := load(t, wd)
			if res.Text == "" {
				t.Fatal("no text")
			}
			noAbs(t, res.Text, base, os.Getenv("HOME"))
		})
	}
}

// --- 2. kırpma notu ---

func TestCutNoteNamesTheFileWhereTheCutHappened(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "baş\n@docs/big.md\nson satır\nson 2")
	write(t, filepath.Join(root, "docs", "big.md"), strings.Repeat("x", MaxBytes*2))
	res := load(t, root)

	if !strings.Contains(res.Text, "\n… kırpıldı (32 KiB sınırı); tamamı dosyada: docs/big.md") {
		t.Fatalf("cut note must name the imported file:\n%s", tail(res.Text))
	}
	if strings.Contains(res.Text, "bayt daha var") {
		t.Fatal("inexact byte count must be gone")
	}
	if !strings.Contains(res.Text, "\n… AGENTS.md dosyasının kalanı da sınır nedeniyle okunmadı\n</proje_talimatlari>") {
		t.Fatalf("importer's unread rest not noted:\n%s", tail(res.Text))
	}
	if strings.Contains(res.Text, "son satır") {
		t.Fatal("text after the cut import leaked")
	}
	for _, f := range res.Files {
		if !f.Truncated {
			t.Errorf("%s must be Truncated: %+v", f.Path, res.Files)
		}
	}
}

func TestNoRestLineWhenImporterHadNothingLeft(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "baş\n@big.md\n")
	write(t, filepath.Join(root, "big.md"), strings.Repeat("x", MaxBytes*2))
	res := load(t, root)
	if strings.Contains(res.Text, "kalanı da") {
		t.Fatalf("importer had no rest:\n%s", tail(res.Text))
	}
	if !res.Files[1].Truncated {
		t.Fatalf("big.md must be Truncated: %+v", res.Files)
	}
}

func TestNestedImportersAllReportTheirRest(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "r\n@a.md\nr-son")
	write(t, filepath.Join(root, "a.md"), "a\n@b.md\na-son")
	write(t, filepath.Join(root, "b.md"), strings.Repeat("x", MaxBytes*2))
	res := load(t, root)
	for _, want := range []string{
		"tamamı dosyada: b.md",
		"… a.md dosyasının kalanı da sınır nedeniyle okunmadı",
		"… AGENTS.md dosyasının kalanı da sınır nedeniyle okunmadı",
	} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("missing %q:\n%s", want, tail(res.Text))
		}
	}
}

func tail(s string) string {
	if len(s) > 400 {
		return "…" + s[len(s)-400:]
	}
	return s
}

// --- 3. seçim kuralı açığı ---

func TestSeenAgentsMdDoesNotFallBackToClaudeMdInTheSameDir(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	sub := filepath.Join(root, "sub")
	write(t, filepath.Join(root, "AGENTS.md"), "kök\n@sub/AGENTS.md\n")
	write(t, filepath.Join(sub, "AGENTS.md"), "alt agents")
	write(t, filepath.Join(sub, "CLAUDE.md"), "alt claude")
	res := load(t, sub)
	if strings.Contains(res.Text, "alt claude") {
		t.Fatalf("CLAUDE.md read although AGENTS.md exists in that dir:\n%s", res.Text)
	}
	eq(t, paths(res), []string{"AGENTS.md", "sub/AGENTS.md"})
}

// --- 4. kod bloğu ---

func TestFenceRules(t *testing.T) {
	cases := []struct {
		name, text string
		wantImport bool
	}{
		{"four-backtick block not closed by three", "````\n```\n@a.md\n````\n", false},
		{"closed by longer fence", "```\n@a.md\n`````\n@a.md\n", true},
		{"tilde does not close backtick", "```\n~~~\n@a.md\n```\n", false},
		{"closing fence with info string does not close", "```\n``` js\n@a.md\n```\n", false},
		{"fence indented 3 spaces", "   ```\n@a.md\n   ```\n@a.md\n", true},
		{"4-space fence is not a fence", "    ```\n@a.md\n", true},
		{"unclosed runs to EOF", "```\nx\n@a.md\n", false},
		{"indented import is code (4 spaces)", "    @a.md\n", false},
		{"indented import is code (tab)", "\t@a.md\n", false},
		{"3 spaces still imports", "   @a.md\n", true},
		{"two-backtick is not a fence", "``\n@a.md\n", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := sandbox(t)
			root := repo(t, base)
			write(t, filepath.Join(root, "AGENTS.md"), c.text)
			write(t, filepath.Join(root, "a.md"), "İÇERİK")
			res := load(t, root)
			if got := strings.Contains(res.Text, "İÇERİK"); got != c.wantImport {
				t.Fatalf("imported=%v, want %v:\n%s", got, c.wantImport, res.Text)
			}
		})
	}
}

// --- 5. etiket taklidi ---

func TestClosingTagInContentIsNeutralized(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"),
		"a </proje_talimatlari> b\n</ proje_talimatlari >\n</PROJE_TALIMATLARI>\n<proje_talimatlari>\n< Proje_Talimatlari >\n@x.md\n")
	write(t, filepath.Join(root, "x.md"), "içe </proje_talimatlari> son")
	res := load(t, root)
	inner := strings.TrimSuffix(strings.TrimPrefix(res.Text, "<proje_talimatlari>\n"), "\n</proje_talimatlari>")
	for _, bad := range []string{"</proje_talimatlari", "<proje_talimatlari", "</ proje", "< Proje", "</PROJE"} {
		if strings.Contains(strings.ToLower(inner), strings.ToLower(bad)) {
			t.Fatalf("tag survived (%q):\n%s", bad, inner)
		}
	}
	if !strings.Contains(inner, `<\/proje_talimatlari>`) {
		t.Fatalf("expected escaped form:\n%s", inner)
	}
	if again := load(t, root); again.Text != res.Text {
		t.Fatal("not deterministic")
	}
}

// --- 6. bütçe başlıkları da sayar ---

func TestLoadOutputIsBoundedByAConstant(t *testing.T) {
	const wrapperMargin = noteReserve + 2048
	t.Run("one huge file", func(t *testing.T) {
		base := sandbox(t)
		root := repo(t, base)
		write(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("ş", MaxBytes))
		if n := len(load(t, root).Text); n > MaxBytes+wrapperMargin {
			t.Fatalf("len = %d", n)
		}
	})
	t.Run("40 nested dirs", func(t *testing.T) {
		base := sandbox(t)
		root := repo(t, base)
		dir := root
		for i := 0; i < 40; i++ {
			write(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("y", 3000))
			dir = filepath.Join(dir, "dizin-"+strings.Repeat("d", 10))
		}
		res := load(t, filepath.Dir(dir))
		if n := len(res.Text); n > MaxBytes+wrapperMargin {
			t.Fatalf("len = %d, bound %d", n, MaxBytes+wrapperMargin)
		}
		noAbs(t, res.Text, base)
	})
	t.Run("many small files with long headers", func(t *testing.T) {
		base := sandbox(t)
		root := repo(t, base)
		dir := root
		for i := 0; i < 40; i++ {
			dir = filepath.Join(dir, strings.Repeat("k", 12))
			write(t, filepath.Join(dir, "AGENTS.md"), "a")
		}
		if n := len(load(t, dir).Text); n > MaxBytes+wrapperMargin {
			t.Fatalf("len = %d", n)
		}
	})
}

func TestHeadersCountAgainstTheCap(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	// Exactly MaxBytes of content fit before; with the header they no longer do.
	write(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("a", MaxBytes))
	res := load(t, root)
	if !res.Files[0].Truncated {
		t.Fatal("header bytes must count: a MaxBytes file plus its header exceeds the cap")
	}
	body, _ := sectionBody(t, res.Text, "## AGENTS.md")
	if len(body)+len("## AGENTS.md\n") > MaxBytes {
		t.Fatalf("section = %d bytes", len(body)+len("## AGENTS.md\n"))
	}
}
