package instructions

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// sandbox gives each test its own HOME (so the walk's home boundary is under
// control) and a base directory holding everything else.
func sandbox(t *testing.T) (base string) {
	t.Helper()
	t.Setenv("HOME", filepath.Join(t.TempDir(), "home"))
	if err := os.MkdirAll(os.Getenv("HOME"), 0o755); err != nil {
		t.Fatal(err)
	}
	return t.TempDir()
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// repo returns a directory with a .git directory in it.
func repo(t *testing.T, base string) string {
	t.Helper()
	root := mkdir(t, filepath.Join(base, "repo"))
	mkdir(t, filepath.Join(root, ".git"))
	return root
}

func load(t *testing.T, dir string) Result {
	t.Helper()
	res, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return res
}

func paths(r Result) []string { return r.Names() }

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestLoadRejectsEmptyWorkDir(t *testing.T) {
	if _, err := Load("  "); err == nil {
		t.Fatal("empty workdir must be an error")
	}
}

func TestLoadMissingWorkDirIsEmptyNotAnError(t *testing.T) {
	base := sandbox(t)
	if res := load(t, filepath.Join(base, "yok")); res.Text != "" {
		t.Fatalf("text = %q", res.Text)
	}
}

// --- Seçim ---

func TestOnlyAgentsMd(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "Kural bir.\n")
	res := load(t, root)
	eq(t, paths(res), []string{"AGENTS.md"})
	for _, want := range []string{"<proje_talimatlari>\n", "\n## AGENTS.md\nKural bir.\n</proje_talimatlari>"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("text missing %q:\n%s", want, res.Text)
		}
	}
	if !strings.HasPrefix(res.Text, "<proje_talimatlari>\nBu talimatlar çalışma dizinindeki") {
		t.Errorf("preamble missing:\n%s", res.Text)
	}
}

func TestOnlyClaudeMd(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "CLAUDE.md"), "Claude kuralı.")
	res := load(t, root)
	eq(t, paths(res), []string{"CLAUDE.md"})
	if !strings.Contains(res.Text, "Claude kuralı.") {
		t.Fatal(res.Text)
	}
}

func TestBothReadsOnlyAgentsMd(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "agents içeriği")
	write(t, filepath.Join(root, "CLAUDE.md"), "claude içeriği")
	res := load(t, root)
	eq(t, paths(res), []string{"AGENTS.md"})
	if strings.Contains(res.Text, "claude içeriği") {
		t.Fatalf("CLAUDE.md must not be read when AGENTS.md exists:\n%s", res.Text)
	}
}

func TestOtherNamesAreNotRead(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "GEMINI.md"), "gemini")
	write(t, filepath.Join(root, ".cursorrules"), "cursor")
	if res := load(t, root); res.Text != "" || len(res.Files) != 0 {
		t.Fatalf("got %q", res.Text)
	}
}

func TestNoFilesGivesEmptyString(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	res := load(t, root)
	if res.Text != "" || len(res.Files) != 0 {
		t.Fatalf("got %+v", res)
	}
}

// Names are matched exactly. The directory is listed and compared, so this
// holds on macOS's case-insensitive file system too.
func TestNameMatchIsCaseSensitive(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "agents.md"), "küçük harf")
	write(t, filepath.Join(root, "Claude.md"), "karışık")
	if res := load(t, root); res.Text != "" {
		t.Fatalf("lower-case names were read:\n%s", res.Text)
	}
}

func TestChainRunsFromRepoRootToWorkDir(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	deep := mkdir(t, filepath.Join(root, "apps", "web", "src"))
	write(t, filepath.Join(root, "AGENTS.md"), "kök")
	write(t, filepath.Join(root, "apps", "web", "CLAUDE.md"), "web")
	write(t, filepath.Join(deep, "AGENTS.md"), "src")
	write(t, filepath.Join(root, "apps", "AGENTS.md"), "apps") // between, also read
	write(t, filepath.Join(root, "other", "AGENTS.md"), "başka dal")

	res := load(t, deep)
	eq(t, paths(res), []string{"AGENTS.md", "apps/AGENTS.md", "apps/web/CLAUDE.md", "apps/web/src/AGENTS.md"})
	i := func(s string) int { return strings.Index(res.Text, s) }
	if !(i("## AGENTS.md") < i("## apps/AGENTS.md") && i("## apps/AGENTS.md") < i("## apps/web/CLAUDE.md") &&
		i("## apps/web/CLAUDE.md") < i("## apps/web/src/AGENTS.md")) {
		t.Fatalf("sections out of order:\n%s", res.Text)
	}
	if strings.Contains(res.Text, "başka dal") {
		t.Fatal("a sibling directory was read")
	}
}

func TestWorkDirAboveTheRepoRootOnlyReadsItself(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "depo kökü")
	write(t, filepath.Join(base, "AGENTS.md"), "depo üstü")
	// workdir = the parent of the repo: no .git on the way up, only itself.
	res := load(t, base)
	eq(t, paths(res), []string{"AGENTS.md"})
	if !strings.Contains(res.Text, "depo üstü") || strings.Contains(res.Text, "depo kökü") {
		t.Fatal(res.Text)
	}
}

func TestGitFileMarksAWorktreeRoot(t *testing.T) {
	base := sandbox(t)
	root := mkdir(t, filepath.Join(base, "wt"))
	write(t, filepath.Join(root, ".git"), "gitdir: /somewhere/else\n")
	sub := mkdir(t, filepath.Join(root, "pkg"))
	write(t, filepath.Join(root, "AGENTS.md"), "worktree kökü")
	write(t, filepath.Join(base, "AGENTS.md"), "worktree üstü")
	res := load(t, sub)
	eq(t, paths(res), []string{"AGENTS.md"})
	if !strings.Contains(res.Text, "worktree kökü") || strings.Contains(res.Text, "worktree üstü") {
		t.Fatal(res.Text)
	}
}

func TestNoGitMeansWorkDirOnly(t *testing.T) {
	base := sandbox(t)
	write(t, filepath.Join(base, "AGENTS.md"), "üst")
	wd := mkdir(t, filepath.Join(base, "a", "b"))
	write(t, filepath.Join(wd, "AGENTS.md"), "alt")
	write(t, filepath.Join(base, "a", "AGENTS.md"), "orta")
	res := load(t, wd)
	eq(t, paths(res), []string{"AGENTS.md"})
	if strings.Contains(res.Text, "üst") || strings.Contains(res.Text, "orta") {
		t.Fatal(res.Text)
	}
}

// A .git in the home directory (dotfiles repo) is not a project root, and the
// walk never goes above home.
func TestHomeDirectoryIsNeverARootAndNeverCrossed(t *testing.T) {
	base := sandbox(t)
	home := os.Getenv("HOME")
	mkdir(t, filepath.Join(home, ".git"))
	write(t, filepath.Join(home, "AGENTS.md"), "ev dizini kuralı")
	proj := mkdir(t, filepath.Join(home, "proj", "x"))
	write(t, filepath.Join(proj, "AGENTS.md"), "proje")
	_ = base
	res := load(t, proj)
	eq(t, paths(res), []string{"AGENTS.md"})
	if strings.Contains(res.Text, "ev dizini kuralı") {
		t.Fatal("home AGENTS.md was read")
	}
	// workdir == home: still only itself, but even then .git there does not
	// make it a root (and nothing above is read).
	res = load(t, home)
	eq(t, paths(res), []string{"AGENTS.md"})
}

func TestUserLevelFilesAreNotRead(t *testing.T) {
	base := sandbox(t)
	home := os.Getenv("HOME")
	write(t, filepath.Join(home, ".claude", "CLAUDE.md"), "kullanıcı düzeyi")
	write(t, filepath.Join(home, ".codex", "AGENTS.md"), "codex düzeyi")
	root := repo(t, base)
	if res := load(t, root); res.Text != "" {
		t.Fatalf("user-level file read:\n%s", res.Text)
	}
}

func TestSymlinkedWorkDirIsResolved(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "kök")
	link := filepath.Join(base, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skip("symlink unsupported")
	}
	eq(t, paths(load(t, link)), []string{"AGENTS.md"})
}

func TestLoadIsDeterministic(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "a\n@CLAUDE.md\nb")
	write(t, filepath.Join(root, "CLAUDE.md"), "c")
	if a, b := load(t, root), load(t, root); a.Text != b.Text {
		t.Fatalf("two loads differ:\n%s\n---\n%s", a.Text, b.Text)
	}
}

// --- İçe aktarma ---

// This repository's own case: a 2-line AGENTS.md that is just "@CLAUDE.md".
func TestImportThisRepositorysCase(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "Bu projenin ajan kuralları `CLAUDE.md` içindedir.\nTek kaynak orasıdır; bu dosyayı düzenleme.\n\n@CLAUDE.md\n")
	write(t, filepath.Join(root, "CLAUDE.md"), "# Amadeus\n\nGerçek kurallar.\n")
	res := load(t, root)
	eq(t, paths(res), []string{"AGENTS.md", "CLAUDE.md"})
	if !res.Files[1].Imported || res.Files[0].Imported {
		t.Fatalf("Imported flags wrong: %+v", res.Files)
	}
	want := "## AGENTS.md\nBu projenin ajan kuralları `CLAUDE.md` içindedir.\nTek kaynak orasıdır; bu dosyayı düzenleme.\n\n# Amadeus\n\nGerçek kurallar.\n</proje_talimatlari>"
	if !strings.Contains(res.Text, want) {
		t.Fatalf("text:\n%s", res.Text)
	}
	if strings.Contains(res.Text, "@CLAUDE.md") {
		t.Fatal("import line left in place")
	}
}

func TestImportNestedAndRelativeToTheImportingFile(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "üst\n@docs/a.md\nson")
	write(t, filepath.Join(root, "docs", "a.md"), "A başı\n@sub/b.md\nA sonu")
	write(t, filepath.Join(root, "docs", "sub", "b.md"), "B içeriği")
	res := load(t, root)
	if !strings.Contains(res.Text, "üst\nA başı\nB içeriği\nA sonu\nson\n</proje_talimatlari>") {
		t.Fatalf("text:\n%s", res.Text)
	}
	eq(t, paths(res), []string{"AGENTS.md", "docs/a.md", "docs/sub/b.md"})
}

func TestImportCycleIsBroken(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "kök\n@a.md\n@AGENTS.md")
	write(t, filepath.Join(root, "a.md"), "a\n@b.md")
	write(t, filepath.Join(root, "b.md"), "b\n@a.md")
	res := load(t, root)
	if strings.Count(res.Text, "\na\n") != 1 || strings.Count(res.Text, "\nb\n") != 1 {
		t.Fatalf("a file was opened twice:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "zaten yüklendi") {
		t.Fatalf("no cycle note:\n%s", res.Text)
	}
}

func TestImportDepthLimit(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "d0\n@1.md")
	write(t, filepath.Join(root, "1.md"), "d1\n@2.md")
	write(t, filepath.Join(root, "2.md"), "d2\n@3.md")
	write(t, filepath.Join(root, "3.md"), "d3\n@4.md")
	write(t, filepath.Join(root, "4.md"), "d4-OKUNMAMALI")
	res := load(t, root)
	for _, want := range []string{"d0", "d1", "d2", "d3", "en çok 3 düzey"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("missing %q:\n%s", want, res.Text)
		}
	}
	if strings.Contains(res.Text, "OKUNMAMALI") {
		t.Fatalf("4th level was read:\n%s", res.Text)
	}
}

func TestImportInsideCodeFenceIsLeftAlone(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "önce\n```md\n@a.md\n```\n~~~\n@a.md\n~~~\n@a.md\n")
	write(t, filepath.Join(root, "a.md"), "İÇERİK")
	res := load(t, root)
	if strings.Count(res.Text, "@a.md") != 2 {
		t.Fatalf("fenced lines must stay:\n%s", res.Text)
	}
	if strings.Count(res.Text, "İÇERİK") != 1 {
		t.Fatalf("only the unfenced import should expand:\n%s", res.Text)
	}
}

func TestInlineAtSignsAreNotImports(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	body := "Yaz: ada@example.com\nSor @ada ya da `@a.md` içinde\n  metin @a.md sonra\n@ a.md"
	write(t, filepath.Join(root, "AGENTS.md"), body)
	write(t, filepath.Join(root, "a.md"), "İÇERİK")
	res := load(t, root)
	if strings.Contains(res.Text, "İÇERİK") {
		t.Fatalf("an inline @ was treated as an import:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, body) {
		t.Fatalf("body altered:\n%s", res.Text)
	}
}

func TestImportsThatLeaveTheRepoAreNotRead(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	outside := filepath.Join(base, "outside.md")
	write(t, outside, "SIR-DIŞARIDA")
	imports := []string{
		"@../outside.md",
		"@../../etc/passwd",
		"@" + outside,
		"@~/outside.md",
		"@docs/../../outside.md",
	}
	write(t, filepath.Join(root, "AGENTS.md"), "başla\n"+strings.Join(imports, "\n")+"\nbitir")
	res := load(t, root)
	if strings.Contains(res.Text, "SIR-DIŞARIDA") || strings.Contains(res.Text, "root:") {
		t.Fatalf("outside content leaked:\n%s", res.Text)
	}
	if n := strings.Count(res.Text, "(içe aktarma okunmadı:"); n != len(imports) {
		t.Fatalf("want %d one-line notes, got %d:\n%s", len(imports), n, res.Text)
	}
	if !strings.Contains(res.Text, "başla\n(içe aktarma") || !strings.Contains(res.Text, ")\nbitir") {
		t.Fatalf("notes must replace the lines in place:\n%s", res.Text)
	}
}

func TestImportThroughASymlinkOutsideIsNotRead(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(base, "outside.md"), "SIR-SYMLINK")
	if err := os.Symlink(filepath.Join(base, "outside.md"), filepath.Join(root, "link.md")); err != nil {
		t.Skip("symlink unsupported")
	}
	// A symlinked directory pointing out works the same way.
	mkdir(t, filepath.Join(base, "outdir"))
	write(t, filepath.Join(base, "outdir", "x.md"), "SIR-DIZIN")
	if err := os.Symlink(filepath.Join(base, "outdir"), filepath.Join(root, "dirlink")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "AGENTS.md"), "@link.md\n@dirlink/x.md")
	res := load(t, root)
	if strings.Contains(res.Text, "SIR-") {
		t.Fatalf("leak:\n%s", res.Text)
	}
	if strings.Count(res.Text, "depo dışına çıkıyor") != 2 {
		t.Fatalf("notes:\n%s", res.Text)
	}
}

func TestImportOfAMissingFileKeepsTheLine(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "a\n@yok.md\n@ada\nb")
	res := load(t, root)
	if !strings.Contains(res.Text, "a\n@yok.md\n@ada\nb\n</proje_talimatlari>") {
		t.Fatalf("text:\n%s", res.Text)
	}
	eq(t, paths(res), []string{"AGENTS.md"})
}

func TestImportOfADirectoryOrBinaryKeepsTheLine(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	mkdir(t, filepath.Join(root, "dizin"))
	write(t, filepath.Join(root, "ikili.md"), "x\x00y")
	write(t, filepath.Join(root, "AGENTS.md"), "@dizin\n@ikili.md")
	res := load(t, root)
	if !strings.Contains(res.Text, "@dizin\n@ikili.md") {
		t.Fatalf("text:\n%s", res.Text)
	}
}

// --- Kök dosya symlink'i ---

func TestRootFileSymlinkInsideTheRepoIsRead(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "docs", "kurallar.md"), "gerçek kurallar")
	if err := os.Symlink(filepath.Join("docs", "kurallar.md"), filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Skip("symlink unsupported")
	}
	res := load(t, root)
	eq(t, paths(res), []string{"CLAUDE.md"})
	if !strings.Contains(res.Text, "gerçek kurallar") {
		t.Fatal(res.Text)
	}
}

func TestRootFileSymlinkOutsideTheRepoIsNotRead(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(base, "dış", "AGENTS.md"), "SIR-KÖK")
	if err := os.Symlink(filepath.Join(base, "dış", "AGENTS.md"), filepath.Join(root, "AGENTS.md")); err != nil {
		t.Skip("symlink unsupported")
	}
	if res := load(t, root); res.Text != "" {
		t.Fatalf("leak:\n%s", res.Text)
	}
}

func TestRootFileSymlinkCanPointAtAgentsMdWithoutDuplicating(t *testing.T) {
	// The usual layout: CLAUDE.md -> AGENTS.md. AGENTS.md wins, read once.
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "tek kaynak")
	if err := os.Symlink("AGENTS.md", filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Skip("symlink unsupported")
	}
	res := load(t, root)
	eq(t, paths(res), []string{"AGENTS.md"})
	if strings.Count(res.Text, "tek kaynak") != 1 {
		t.Fatal(res.Text)
	}
}

// --- Sınırlar ---

// section returns the text between a section header and the next section / the
// closing tag, with the truncation note split off.
func sectionBody(t *testing.T, text, header string) (body, note string) {
	t.Helper()
	i := strings.Index(text, header+"\n")
	if i < 0 {
		t.Fatalf("no section %q", header)
	}
	rest := text[i+len(header)+1:]
	if j := strings.Index(rest, "\n\n## "); j >= 0 {
		rest = rest[:j]
	} else {
		rest = strings.TrimSuffix(rest, "\n</proje_talimatlari>")
	}
	if k := strings.Index(rest, "\n… kırpıldı ("); k >= 0 {
		return rest[:k], rest[k+1:]
	}
	return rest, ""
}

func TestTruncationAtThe32KiBCapOnAUTF8Boundary(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	// "ş" is two bytes; a 3 MiB single line also exercises the read cap.
	size := 3 << 20
	content := strings.Repeat("ş", size/2)
	write(t, filepath.Join(root, "AGENTS.md"), content)
	res := load(t, root)

	body, note := sectionBody(t, res.Text, "## AGENTS.md")
	if got := len(body) + len("## AGENTS.md\n"); got > MaxBytes {
		t.Fatalf("section %d bytes, cap %d", got, MaxBytes)
	} else if got < MaxBytes-1 {
		t.Fatalf("section %d bytes: cut too early", got)
	}
	if !utf8.ValidString(res.Text) || !strings.HasPrefix(content, body) {
		t.Fatal("cut is not on a UTF-8 boundary")
	}
	if want := "… kırpıldı (32 KiB sınırı); tamamı dosyada: AGENTS.md"; note != want {
		t.Fatalf("note = %q, want %q", note, want)
	}
	if !res.Files[0].Truncated || res.Files[0].Bytes <= 0 {
		t.Fatalf("file info: %+v", res.Files[0])
	}
}

func TestExactlyAtTheCapIsNotTruncated(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("a", MaxBytes-len("## AGENTS.md\n")))
	res := load(t, root)
	if strings.Contains(res.Text, "kırpıldı") || res.Files[0].Truncated {
		t.Fatal("a file that exactly fits was cut")
	}
}

func TestBudgetIsSharedAcrossFilesAndImports(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	sub := mkdir(t, filepath.Join(root, "sub"))
	write(t, filepath.Join(root, "AGENTS.md"), "baş\n@big.md\nson satır")
	write(t, filepath.Join(root, "big.md"), strings.Repeat("x", MaxBytes*2))
	write(t, filepath.Join(sub, "AGENTS.md"), "alt dizin içeriği")
	res := load(t, sub)

	// The root file's import ate the budget: the sub file is named but not read.
	eq(t, paths(res), []string{"AGENTS.md", "big.md", "sub/AGENTS.md"})
	if strings.Contains(res.Text, "alt dizin içeriği") {
		t.Fatalf("sub file content fit past the cap:\n%s", res.Text[:200])
	}
	if strings.Count(res.Text, "… kırpıldı (") != 2 {
		t.Fatalf("want a note for the cut file and one for the unread file:\n%d notes", strings.Count(res.Text, "… kırpıldı ("))
	}
	if want := "## sub/AGENTS.md\n… kırpıldı (32 KiB sınırı); tamamı dosyada: sub/AGENTS.md"; !strings.Contains(res.Text, want) {
		t.Fatal("unread file not named")
	}
	if strings.Contains(res.Text, "son satır") {
		t.Fatal("text after the cut import should be lost, not silently kept")
	}
	if got := strings.Count(res.Text, "x"); got > MaxBytes {
		t.Fatalf("%d content bytes", got)
	}
}

func TestBinaryAndInvalidAndEmptyFilesAreSkipped(t *testing.T) {
	for name, content := range map[string]string{
		"nul":     "metin\x00metin",
		"invalid": "metin \xff\xfe metin",
		"empty":   "",
		"blank":   " \n\t\n",
	} {
		t.Run(name, func(t *testing.T) {
			base := sandbox(t)
			root := repo(t, base)
			write(t, filepath.Join(root, "AGENTS.md"), content)
			if res := load(t, root); res.Text != "" {
				t.Fatalf("read %q:\n%s", name, res.Text)
			}
		})
	}
}

func TestUnusableAgentsMdFallsBackToClaudeMd(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "x\x00")
	write(t, filepath.Join(root, "CLAUDE.md"), "yedek kural")
	res := load(t, root)
	eq(t, paths(res), []string{"CLAUDE.md"})
}

func TestDirectoryNamedAgentsMdIsSkipped(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	mkdir(t, filepath.Join(root, "AGENTS.md"))
	if res := load(t, root); res.Text != "" {
		t.Fatalf("got %q", res.Text)
	}
	write(t, filepath.Join(root, "CLAUDE.md"), "claude")
	eq(t, paths(load(t, root)), []string{"CLAUDE.md"})
}

func TestUnreadableFileIsSkippedNotFatal(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not restrict this user")
	}
	base := sandbox(t)
	root := repo(t, base)
	path := filepath.Join(root, "AGENTS.md")
	write(t, path, "gizli")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	res, err := Load(root)
	if err != nil || res.Text != "" {
		t.Fatalf("res=%q err=%v", res.Text, err)
	}
}

func TestCRLFAndBOMAreNormalized(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	write(t, filepath.Join(root, "AGENTS.md"), "\uFEFFbir\r\n@a.md\r\niki\r\n")
	write(t, filepath.Join(root, "a.md"), "içe\r\n")
	res := load(t, root)
	if strings.ContainsRune(res.Text, '\r') || strings.ContainsRune(res.Text, '\uFEFF') {
		t.Fatalf("not normalized: %q", res.Text)
	}
	if !strings.Contains(res.Text, "bir\niçe\niki\n</proje_talimatlari>") {
		t.Fatalf("text:\n%q", res.Text)
	}
}
