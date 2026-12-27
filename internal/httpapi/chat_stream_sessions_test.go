package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChatSessionsResumeGrantsAndRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := NewChatStreamSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	body := chatStreamRequest{Brand: "claude", SessionID: "heartbeat-1"}
	rec, err := s.acquire(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.ID, "chat-") || !strings.HasPrefix(rec.WorkDir, s.workspace+string(os.PathSeparator)) {
		t.Fatalf("bad metadata: %+v", rec)
	}
	s.grants(rec, []string{"Write:a.txt"})
	provider := "../../untrusted-provider-id"
	if err = s.bind(rec, provider, "claude-1"); err != nil {
		t.Fatal(err)
	}
	body.CLISessionID = provider
	body.SessionID = "heartbeat-2"
	if _, err = s.acquire(body, nil); !errors.Is(err, errChatConflict) {
		t.Fatalf("active resume: %v", err)
	}
	s.release(rec)
	resumed, err := s.acquire(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resumed != rec || resumed.WorkDir != rec.WorkDir || resumed.AccountID != "claude-1" || len(s.grants(resumed, nil)) != 1 {
		t.Fatalf("resume lost state: %+v", resumed)
	}
	s.release(resumed)
	data, err := os.ReadFile(filepath.Join(s.dir, chatAlias(provider)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "Write") || strings.Contains(string(data), "grants") || strings.Contains(string(data), "active") {
		t.Fatalf("persisted live permission: %s", data)
	}
	info, _ := os.Stat(filepath.Join(s.dir, chatAlias(provider)+".json"))
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	restarted, err := NewChatStreamSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	after, err := restarted.acquire(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if after.ID != rec.ID || after.WorkDir != rec.WorkDir || after.AccountID != rec.AccountID || len(restarted.grants(after, nil)) != 0 {
		t.Fatalf("restart: %+v", after)
	}
	fresh, err := s.acquire(chatStreamRequest{Brand: "claude"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID == rec.ID || fresh.WorkDir == rec.WorkDir || len(s.grants(fresh, nil)) != 0 {
		t.Fatal("new chat inherited scope")
	}
}

func TestChatSessionsCodexAliasResumesInCodexBrandNamespace(t *testing.T) {
	s, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := chatStreamRequest{Brand: "codex"}
	rec, err := s.acquire(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Target != "brand:codex" || rec.Brand != "codex" || !strings.HasPrefix(rec.ID, "chat-") {
		t.Fatalf("Codex chat session = %+v", rec.chatMetadata)
	}
	if err := s.bind(rec, "provider-codex-1", "codex-account"); err != nil {
		t.Fatal(err)
	}
	s.release(rec)
	meta, err := s.chatMetadataForCLI("provider-codex-1")
	if err != nil || meta.Brand != "codex" || meta.Target != "brand:codex" {
		t.Fatalf("Codex CLI metadata = %+v, err=%v", meta, err)
	}
	body.CLISessionID = "provider-codex-1"
	resumed, err := s.acquire(body, nil)
	if err != nil || resumed.ID != rec.ID || resumed.AccountID != "codex-account" {
		t.Fatalf("Codex resume = %+v, err=%v", resumed, err)
	}
	s.release(resumed)
	claude, err := s.acquire(chatStreamRequest{Brand: "claude", CLISessionID: "provider-codex-1"}, nil)
	if err != nil || claude.ID == rec.ID || claude.Brand != "claude" {
		t.Fatalf("brand-scoped alias collision = %+v, err=%v", claude, err)
	}
}

func TestChatSessionsKeepLegacyClaudeAliasAndMetadata(t *testing.T) {
	s, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	providerID := "legacy-provider"
	legacyKey := fmt.Sprintf("%x", sha256.Sum256([]byte("claude\x00"+providerID)))
	if chatAlias(providerID) != legacyKey || chatAlias(providerID, "claude") != legacyKey ||
		chatAlias(providerID, "claude") == chatAlias(providerID, "codex") {
		t.Fatal("Claude alias changed or provider IDs are not brand-scoped")
	}
	workDir := filepath.Join(s.workspace, "legacy")
	if err := os.Mkdir(workDir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(map[string]string{
		"id": "chat-legacy", "target": "brand:claude", "workdir": workDir,
		"provider_id": providerID, "account_id": "claude-legacy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, legacyKey+".json"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.acquire(chatStreamRequest{Brand: "claude", CLISessionID: providerID}, nil)
	if err != nil || resumed.ID != "chat-legacy" || resumed.Brand != "claude" || resumed.AccountID != "claude-legacy" {
		t.Fatalf("legacy Claude resume = %+v, err=%v", resumed, err)
	}
}

func TestChatSessionsRejectChangedScopeAndCanonicalize(t *testing.T) {
	s, _ := NewChatStreamSessions(t.TempDir())
	root := t.TempDir()
	other := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	body := chatStreamRequest{AgentID: "hera", WorkDir: link}
	rec, err := s.acquire(body, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	canonical, _ := filepath.EvalSymlinks(root)
	if rec.WorkDir != canonical {
		t.Fatal(rec.WorkDir)
	}
	if err = s.bind(rec, "provider", "account"); err != nil {
		t.Fatal(err)
	}
	s.release(rec)
	body.CLISessionID = "provider"
	for _, changed := range []chatStreamRequest{{AgentID: "other", WorkDir: root, CLISessionID: "provider"}, {AgentID: "hera", WorkDir: other, CLISessionID: "provider"}} {
		if _, err = s.acquire(changed, nil); !errors.Is(err, errChatConflict) {
			t.Fatalf("changed scope: %v", err)
		}
	}
	if _, err = s.acquire(chatStreamRequest{WorkDir: other}, []string{root}); !errors.Is(err, errWorkdirOutsideRoots) {
		t.Fatal(err)
	}
	resumed, err := s.acquire(body, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	s.release(resumed)
}

func TestChatSessionsAliasCollisionAndCorruption(t *testing.T) {
	s, _ := NewChatStreamSessions(t.TempDir())
	a, _ := s.acquire(chatStreamRequest{}, nil)
	b, _ := s.acquire(chatStreamRequest{}, nil)
	if err := s.bind(a, "same", "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.bind(b, "same", "a"); !errors.Is(err, errChatConflict) {
		t.Fatal(err)
	}
	s.release(a)
	restarted, _ := NewChatStreamSessions(filepath.Dir(s.dir))
	c, _ := restarted.acquire(chatStreamRequest{}, nil)
	if err := restarted.bind(c, "same", "a"); !errors.Is(err, errChatConflict) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, chatAlias("bad")+".json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.acquire(chatStreamRequest{CLISessionID: "bad"}, nil); err == nil {
		t.Fatal("corrupt metadata accepted")
	}
}

func TestChatSessionsBoundedCacheKeepsActive(t *testing.T) {
	s, _ := NewChatStreamSessions(t.TempDir())
	for i := 0; i < maxChatSessions; i++ {
		r, err := s.acquire(chatStreamRequest{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			s.release(r)
		}
	}
	var activeID string
	for k, r := range s.records {
		if r.active {
			activeID = k
		}
	}
	if _, err := s.acquire(chatStreamRequest{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(s.records) != maxChatSessions || s.records[activeID] == nil {
		t.Fatal("cache exceeded bound or evicted active turn")
	}
}

func TestChatSessionsDiskHasOnlyReferences(t *testing.T) {
	s, _ := NewChatStreamSessions(t.TempDir())
	r, _ := s.acquire(chatStreamRequest{AgentID: "hera"}, nil)
	if err := s.bind(r, "p", "a"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(s.dir, chatAlias("p")+".json"))
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		switch k {
		case "id", "brand", "target", "workdir", "account_id", "provider_id", "first_heartbeat_id":
		default:
			t.Fatalf("unexpected metadata %s", k)
		}
	}
}
