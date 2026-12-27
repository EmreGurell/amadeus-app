package engine

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

func instructionDeps(t *testing.T) *Deps {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.SystemPrompt = "Temel talimat."
	return d
}

func instructionReq(workDir string) Request {
	return Request{SessionID: "s1", AgentID: "hera", WorkDir: workDir}
}

func TestBuildPutsTheProjectInstructionFileInTheSystemPrompt(t *testing.T) {
	d := instructionDeps(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Dokunma listesi: vendor"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := instructionReq(dir)

	built, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(built.InstructionFiles) != 1 || built.InstructionFiles[0] != "AGENTS.md" {
		t.Fatalf("InstructionFiles = %v", built.InstructionFiles)
	}
	body := string(firstRequestBody(t, d, req))
	if !strings.Contains(body, "proje_talimatlari") || !strings.Contains(body, "Dokunma listesi: vendor") {
		t.Fatalf("instruction block missing from the request:\n%s", body)
	}

	req.SkipInstructionFiles = true
	built, err = d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(built.InstructionFiles) != 0 {
		t.Fatalf("InstructionFiles with skip = %v", built.InstructionFiles)
	}
	body = string(firstRequestBody(t, d, req))
	if strings.Contains(body, "proje_talimatlari") || strings.Contains(body, "Dokunma listesi") {
		t.Fatalf("SkipInstructionFiles still sent the file:\n%s", body)
	}
}

// With no instruction file (or with it skipped) the request is byte-identical
// to what it was before H2.2b; with the file the prefix is stable across Builds
// and changes when the file does.
func TestInstructionFilePrefixStability(t *testing.T) {
	d := instructionDeps(t)
	dir := t.TempDir()
	req := instructionReq(dir)

	noFile := firstRequestBody(t, d, req)

	path := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("Kural A."), 0o644); err != nil {
		t.Fatal(err)
	}
	skipReq := req
	skipReq.SkipInstructionFiles = true
	if got := firstRequestBody(t, d, skipReq); !bytes.Equal(got, noFile) {
		t.Fatalf("skipped file changed the request:\n%s\n---\n%s", got, noFile)
	}

	a1, a2 := firstRequestBody(t, d, req), firstRequestBody(t, d, req)
	if !bytes.Equal(a1, a2) {
		t.Fatal("two Builds over the same file differ")
	}
	if bytes.Equal(a1, noFile) {
		t.Fatal("the file did not reach the request")
	}

	if err := os.WriteFile(path, []byte("Kural B."), 0o644); err != nil {
		t.Fatal(err)
	}
	b := firstRequestBody(t, d, req)
	if bytes.Equal(a1, b) || !strings.Contains(string(b), "Kural B.") {
		t.Fatal("an edited file must change the next Build's prompt")
	}
}

func TestSystemPromptPutsInstructionsAfterEveryExistingPart(t *testing.T) {
	profile := agents.UserProfile{Nickname: "Ada", ProjectName: "P", ProjectInstructions: "Proje kuralı."}
	without := systemPrompt("Base", agents.Agent{Persona: "Sakin."}, "Skill metni.", profile, "")
	with := systemPrompt("Base", agents.Agent{Persona: "Sakin."}, "Skill metni.", profile, "<proje_talimatlari>\nx\n</proje_talimatlari>")
	if with != without+"\n\n<proje_talimatlari>\nx\n</proje_talimatlari>" {
		t.Fatalf("existing bytes moved:\n%q\n%q", without, with)
	}
	if got := systemPrompt("", agents.Agent{}, "", agents.UserProfile{}, "  \n"); got != "" {
		t.Fatalf("blank block leaked: %q", got)
	}
}

// The CLI reads its own file; the bridge must not read (or inject) a second copy.
func TestBuildBridgeDoesNotReadInstructionFiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not restrict this user")
	}
	d := instructionDeps(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	if _, err := d.BuildBridge(instructionReq(dir)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "instructions:") {
		t.Fatalf("BuildBridge touched the instruction file: %s", logs.String())
	}
	// Control: the native Build does open it (and logs that it could not).
	logs.Reset()
	if _, err := d.Build(instructionReq(dir)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "instructions:") {
		t.Fatal("control failed: native Build did not try to read the file")
	}
}
