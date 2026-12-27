package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/memory/approval"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/memory/vaultsync"
	"amadeus/internal/vaultconfig"
)

type fakeMemorySyncer struct {
	err            error
	status         vaultsync.Status
	calls          chan context.Context
	readyClonePath string
}

func (f *fakeMemorySyncer) SyncNow(ctx context.Context) error {
	if f.calls != nil {
		f.calls <- ctx
	}
	return f.err
}

func (f *fakeMemorySyncer) Status() vaultsync.Status { return f.status }

func (f *fakeMemorySyncer) WithReadyClone(ctx context.Context, fn func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.readyClonePath == "" {
		return vaultsync.ErrCloneNotReady
	}
	return fn(f.readyClonePath)
}

func configureTestReadyVaultClone(t *testing.T, mem *MemoryDeps) {
	t.Helper()
	const repoURL = "https://github.com/test/vault.git"
	const token = "test-vault-token"
	store := testVaultStore(t)
	if err := store.Save(vaultconfig.Config{RepoURL: repoURL, OAuthToken: token}); err != nil {
		t.Fatalf("save test vault config: %v", err)
	}
	tokenHash := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	if err := os.WriteFile(mem.VaultClonePath+".active-repo", []byte(repoURL), 0o600); err != nil {
		t.Fatalf("write test active repo marker: %v", err)
	}
	if err := os.WriteFile(mem.VaultClonePath+".active-token-hash", []byte(tokenHash), 0o600); err != nil {
		t.Fatalf("write test token marker: %v", err)
	}
	mem.Syncer = vaultsync.New(mem.VaultClonePath, store, time.Hour)
}

func TestVaultRepoLSRemoteUsesTokenAndDisablesPrompts(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "git-args.txt")
	installHTTPFakeGit(t, `printf '%s\n' "$GIT_TERMINAL_PROMPT" > "$VALIDATOR_CAPTURE"; printf '%s\n' "$@" >> "$VALIDATOR_CAPTURE"`)
	t.Setenv("VALIDATOR_CAPTURE", capture)
	if err := runVaultRepoLSRemote(context.Background(), "https://github.com/a/v.git", "vault-test-token"); err != nil {
		t.Fatalf("runVaultRepoLSRemote: %v", err)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read git arguments: %v", err)
	}
	text := string(got)
	if !strings.Contains(text, "0\n") || !strings.Contains(text, "https://vault-test-token@github.com/a/v.git") || !strings.Contains(text, "HEAD") {
		t.Fatalf("git validation arguments = %q", text)
	}
}

type httpRoundTripFunc func(*http.Request) (*http.Response, error)

func (f httpRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestVaultRepoValidatorChecksGitHubPushPermission(t *testing.T) {
	const token = "github-test-token"
	permissionBody := `{"permissions":{"push":false}}`
	client := &http.Client{Transport: httpRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.String() != "https://api.github.com/repos/a/v" {
			t.Fatalf("GitHub permission request = %s %s", request.Method, request.URL)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer "+token {
			t.Fatalf("Authorization = %q, want Bearer token", got)
		}
		if _, ok := request.Context().Deadline(); !ok {
			t.Fatal("GitHub permission request has no timeout")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(permissionBody))}, nil
	})}
	gitCheck := func(ctx context.Context, repoURL, gotToken string) error {
		if repoURL != "https://github.com/a/v.git" || gotToken != token {
			t.Fatalf("git check received repo/token = %q/%q", repoURL, gotToken)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("git access check has no timeout")
		}
		return nil
	}

	err := validateVaultRepoAccessWith(context.Background(), "https://github.com/a/v.git", token, gitCheck, client)
	if !errors.Is(err, errVaultRepoPushAccessDenied) || strings.Contains(fmt.Sprint(err), token) {
		t.Fatalf("validation error = %v, want redacted push denial", err)
	}
	permissionBody = `{"permissions":{"push":true}}`
	if err := validateVaultRepoAccessWith(context.Background(), "https://github.com/a/v.git", token, gitCheck, client); err != nil {
		t.Fatalf("validation with push permission: %v", err)
	}
}

func TestVaultRepoValidatorSkipsGitHubAPIForOtherHosts(t *testing.T) {
	checkRepoCalled := false
	client := &http.Client{Transport: httpRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("non-GitHub repository unexpectedly called the GitHub API")
		return nil, nil
	})}
	err := validateVaultRepoAccessWith(context.Background(), "https://gitlab.example.com/team/vault.git", "token", func(context.Context, string, string) error {
		checkRepoCalled = true
		return nil
	}, client)
	if err != nil || !checkRepoCalled {
		t.Fatalf("validation error/called = %v/%t, want ls-remote success without GitHub API", err, checkRepoCalled)
	}
}

func TestVaultConfigRejectedByValidatorIsNotSaved(t *testing.T) {
	store := testVaultStore(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(func(context.Context, string, string) error { return errors.New("upstream exposed a test token") }))
	const token = "secret-token-must-not-echo"
	body, _ := json.Marshal(vaultConfigRequest{RepoURL: "https://github.com/a/v.git", OAuthToken: token})
	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault", string(body), nil)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), token) {
		t.Fatalf("status/body = %d %q, want redacted 400", rec.Code, rec.Body.String())
	}
	cfg, err := store.Load()
	if err != nil || cfg != nil {
		t.Fatalf("config after rejected access = %+v, %v; want no saved config", cfg, err)
	}
}

func TestVaultConfigRejectsGitHubTokenWithoutPushPermission(t *testing.T) {
	store := testVaultStore(t)
	mem := testMemDeps(t)
	const token = "token-without-push"
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(func(context.Context, string, string) error { return errVaultRepoPushAccessDenied }))
	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault", `{"repo_url":"https://github.com/a/v.git","oauth_token":"`+token+`"}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "token bu depoya yazamıyor") || strings.Contains(rec.Body.String(), token) {
		t.Fatalf("status/body = %d %q, want safe write-permission rejection", rec.Code, rec.Body.String())
	}
	if cfg, err := store.Load(); err != nil || cfg != nil {
		t.Fatalf("config after push-denied validation = %+v, %v; want no saved config", cfg, err)
	}
}

func TestVaultConfigMarksNonGitHubWriteAccessUnverified(t *testing.T) {
	store := testVaultStore(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(allowVaultRepoValidation))
	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault", `{"repo_url":"https://gitlab.example.com/team/vault.git","oauth_token":"token"}`, nil)
	var response map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK || response["status"] != "saved" || response["write_access"] != "unverified" {
		t.Fatalf("status/body = %d %q, want saved with unverified write access", rec.Code, rec.Body.String())
	}
}

func TestVaultConfigRejectsCredentialsInRepoURL(t *testing.T) {
	store := testVaultStore(t)
	validatorCalled := false
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(func(context.Context, string, string) error { validatorCalled = true; return nil }))
	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault", `{"repo_url":"https://url-secret@github.com/a/v.git","oauth_token":"token"}`, nil)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "url-secret") || validatorCalled {
		t.Fatalf("status/body/validator = %d %q %t", rec.Code, rec.Body.String(), validatorCalled)
	}
	if cfg, err := store.Load(); err != nil || cfg != nil {
		t.Fatalf("config after rejecting credential URL = %+v, %v", cfg, err)
	}
}

func TestVaultConfigSaveStartsBackgroundSync(t *testing.T) {
	store := testVaultStore(t)
	syncer := &fakeMemorySyncer{calls: make(chan context.Context, 1)}
	mem := testMemDeps(t)
	mem.Syncer = syncer
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(allowVaultRepoValidation))
	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault", `{"repo_url":"https://github.com/a/v.git","oauth_token":"token"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"write_access":"verified"`) {
		t.Fatalf("status/body = %d %s, want saved with verified write access", rec.Code, rec.Body.String())
	}
	select {
	case ctx := <-syncer.calls:
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("background sync context has no deadline")
		}
	case <-time.After(time.Second):
		t.Fatal("background sync was not triggered after saving config")
	}
}

func TestVaultSyncNowRequiresConfigAndReturnsStatus(t *testing.T) {
	store := testVaultStore(t)
	syncer := &fakeMemorySyncer{status: vaultsync.Status{LastError: ""}, calls: make(chan context.Context, 1)}
	mem := testMemDeps(t)
	mem.Syncer = syncer
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	wrongMethod := doRequest(t, h, http.MethodGet, "/v1/vault/sync", "", nil)
	if wrongMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method status = %d, want 405", wrongMethod.Code)
	}
	unconfigured := doRequest(t, h, http.MethodPost, "/v1/vault/sync", `{}`, nil)
	if unconfigured.Code != http.StatusConflict || !strings.Contains(unconfigured.Body.String(), "vault not configured") {
		t.Fatalf("unconfigured status/body = %d %q", unconfigured.Code, unconfigured.Body.String())
	}
	if err := store.Save(vaultconfig.Config{RepoURL: "https://github.com/a/v.git", OAuthToken: "test-token"}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	response := doRequest(t, h, http.MethodPost, "/v1/vault/sync", `{}`, nil)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status"`) {
		t.Fatalf("configured status/body = %d %q", response.Code, response.Body.String())
	}
	select {
	case ctx := <-syncer.calls:
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("manual sync context has no deadline")
		}
	default:
		t.Fatal("manual sync did not call SyncNow")
	}
}

func TestVaultSyncNowRedactsTokenFromFailure(t *testing.T) {
	store := testVaultStore(t)
	const token = "secret-token-for-sync"
	if err := store.Save(vaultconfig.Config{RepoURL: "https://github.com/a/v.git", OAuthToken: token}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	mem := testMemDeps(t)
	mem.Syncer = &fakeMemorySyncer{err: errors.New("remote URL https://" + token + "@github.com/a/v.git failed")}
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/vault/sync", `{}`, nil)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), token) {
		t.Fatalf("status/body = %d %q, want redacted 502", rec.Code, rec.Body.String())
	}
}

func TestVaultSyncNowReturnsGatewayTimeoutWhenLockWaitIsCanceled(t *testing.T) {
	store := testVaultStore(t)
	if err := store.Save(vaultconfig.Config{RepoURL: "https://github.com/a/v.git", OAuthToken: "test-token"}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	mem := testMemDeps(t)
	mem.Syncer = &fakeMemorySyncer{err: errors.Join(vaultsync.ErrSyncLockWaitCanceled, context.DeadlineExceeded)}
	h := NewHandler(testRouter(t, &fakeExecutor{}), store, "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/vault/sync", `{}`, nil)
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "senkronizasyonu zaten sürüyor") || strings.Contains(rec.Body.String(), "test-token") {
		t.Fatalf("status/body = %d %q, want a safe sync-in-progress 504", rec.Code, rec.Body.String())
	}
}

func TestVaultSyncStatusAddsCloneAndAttemptDetails(t *testing.T) {
	clonePath := testGitRepo(t)
	const repoURL = "https://github.com/a/v.git"
	if err := os.WriteFile(clonePath+".active-repo", []byte(repoURL), 0o600); err != nil {
		t.Fatalf("write repo marker: %v", err)
	}
	attempt := time.Now().Add(-time.Minute)
	success := time.Now().Add(-30 * time.Second)
	mem := testMemDeps(t)
	mem.VaultClonePath = clonePath
	mem.Syncer = &fakeMemorySyncer{status: vaultsync.Status{LastAttemptAt: &attempt, LastSuccessAt: &success, LastError: "", InProgress: true}}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodGet, "/v1/vault/sync-status", "", nil)
	var got vaultSyncStatusResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("status/body = %d %s", rec.Code, rec.Body.String())
	}
	absolutePath, _ := filepath.Abs(clonePath)
	if got.LastSyncedAt == nil || got.LastCommitAt == nil || !got.LastSyncedAt.Equal(*got.LastCommitAt) || got.LastAttemptAt == nil || got.LastSuccessAt == nil || got.LastError != "" || !got.InProgress || got.RepoURL != repoURL || got.Branch == "" || got.ClonePath != absolutePath {
		t.Fatalf("extended sync status = %+v", got)
	}
}

func TestMemoryApprovalRejectsCloneWithStaleMarkers(t *testing.T) {
	tests := []struct {
		name     string
		kind     approval.Kind
		marker   string
		value    string
		proposal string
	}{
		{name: "vault write stale repository", kind: approval.KindVaultWrite, marker: ".active-repo", value: "https://github.com/old/vault.git", proposal: "new note"},
		{name: "vault write stale token", kind: approval.KindVaultWrite, marker: ".active-token-hash", value: "old-token-hash", proposal: "new note"},
		{name: "task completion stale repository", kind: approval.KindVaultTaskComplete, marker: ".active-repo", value: "https://github.com/old/vault.git", proposal: `{"path":"Boards/Engineering.md","original_line":"- [ ] marker test","completed_line":"- [x] marker test"}`},
		{name: "task completion stale token", kind: approval.KindVaultTaskComplete, marker: ".active-token-hash", value: "old-token-hash", proposal: `{"path":"Boards/Engineering.md","original_line":"- [ ] marker test","completed_line":"- [x] marker test"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const board = "- [ ] marker test\n"
			mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": board})
			id, err := mem.Queue.Propose(tc.kind, tc.proposal)
			if err != nil {
				t.Fatalf("propose: %v", err)
			}
			if err := os.WriteFile(mem.VaultClonePath+tc.marker, []byte(tc.value), 0o600); err != nil {
				t.Fatalf("write stale marker: %v", err)
			}

			h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
			rec := doRequest(t, h, http.MethodPost, "/v1/memory/approve", `{"id":"`+id+`"}`, nil)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), vaultCloneNotReadyMessage) {
				t.Fatalf("approval status/body = %d %q, want stale-clone conflict", rec.Code, rec.Body.String())
			}
			proposal, err := mem.Queue.Get(id)
			if err != nil || proposal.Status != approval.StatusPending {
				t.Fatalf("proposal after conflict = %+v, %v; want pending", proposal, err)
			}
			if tc.kind == approval.KindVaultWrite {
				if _, err := os.Stat(filepath.Join(mem.VaultClonePath, "Dev Logs")); !os.IsNotExist(err) {
					t.Fatalf("vault-write created a path despite stale marker: %v", err)
				}
			} else {
				got, err := os.ReadFile(filepath.Join(mem.VaultClonePath, "Boards/Engineering.md"))
				if err != nil || string(got) != board {
					t.Fatalf("task file after stale-marker conflict = %q, %v; want unchanged", got, err)
				}
			}
		})
	}
}

func TestMemoryPendingAddsTargetPathAndTaskPreview(t *testing.T) {
	mem := testMemDeps(t)
	writeID, err := mem.Queue.Propose(approval.KindVaultWrite, "note body")
	if err != nil {
		t.Fatalf("propose vault write: %v", err)
	}
	taskID, err := mem.Queue.Propose(approval.KindVaultTaskComplete, `{"path":"Boards/Engineering.md","original_line":"- [ ] Ship","completed_line":"- [x] Ship"}`)
	if err != nil {
		t.Fatalf("propose task completion: %v", err)
	}
	badID, err := mem.Queue.Propose(approval.KindVaultTaskComplete, `not-json`)
	if err != nil {
		t.Fatalf("propose malformed task: %v", err)
	}
	partialID, err := mem.Queue.Propose(approval.KindVaultTaskComplete, `{"path":"Boards/Other.md"}`)
	if err != nil {
		t.Fatalf("propose partial task: %v", err)
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodGet, "/v1/memory/pending", "", nil)
	var got []struct {
		ID              string            `json:"id"`
		ProposedContent string            `json:"proposed_content"`
		TargetPath      string            `json:"target_path"`
		Task            *vaultTaskPreview `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode pending list: %v", err)
	}
	byID := make(map[string]struct {
		ID              string            `json:"id"`
		ProposedContent string            `json:"proposed_content"`
		TargetPath      string            `json:"target_path"`
		Task            *vaultTaskPreview `json:"task"`
	})
	for _, proposal := range got {
		byID[proposal.ID] = proposal
	}
	write, ok := byID[writeID]
	queuedWrite, _ := mem.Queue.Get(writeID)
	if !ok || write.TargetPath != vaultWriteProposalPath(queuedWrite.CreatedAt) || write.ProposedContent != "note body" || write.Task != nil {
		t.Fatalf("vault-write preview = %+v", write)
	}
	task := byID[taskID]
	if task.TargetPath != "Boards/Engineering.md" || task.Task == nil || task.Task.OriginalLine != "- [ ] Ship" || task.Task.CompletedLine != "- [x] Ship" {
		t.Fatalf("task preview = %+v", task)
	}
	bad := byID[badID]
	if bad.TargetPath != "" || bad.Task != nil || bad.ProposedContent != "not-json" {
		t.Fatalf("malformed task preview = %+v", bad)
	}
	partial := byID[partialID]
	if partial.TargetPath != "Boards/Other.md" || partial.Task != nil {
		t.Fatalf("partial task preview = %+v", partial)
	}
}

func installHTTPFakeGit(t *testing.T, script string) {
	t.Helper()
	binDir := t.TempDir()
	path := filepath.Join(binDir, "git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestVaultScopesEndpointListsSortedDirectoriesFromCloneFallback(t *testing.T) {
	mem := testMemDeps(t)
	for _, name := range []string{"Projects", "Daily", ".hidden", "_trash"} {
		if err := os.MkdirAll(filepath.Join(mem.VaultClonePath, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(mem.VaultClonePath, "root.md"), []byte("ignored"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "scope-test", mem, nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	path := "/v1/vault/scopes"
	if got := doRequest(t, h, http.MethodGet, path, "", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET = %d, want %d", got.Code, http.StatusUnauthorized)
	}
	headers := map[string]string{"Authorization": "Bearer scope-test"}
	if got := doRequest(t, h, http.MethodPost, path, "", headers); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want %d", got.Code, http.StatusMethodNotAllowed)
	}
	got := doRequest(t, h, http.MethodGet, path, "", headers)
	if got.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", got.Code, got.Body.String())
	}
	var response vaultScopesResponse
	if err := json.Unmarshal(got.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode scopes: %v", err)
	}
	if strings.Join(response.Scopes, ",") != "Daily,Projects" {
		t.Fatalf("scopes = %v, want [Daily Projects]", response.Scopes)
	}
}

func TestVaultTopLevelScopesOmitsExcludedPaths(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"Projects", "Excluded", ".hidden", "_trash"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	scopes, err := vaultTopLevelScopes(root, []string{"Excluded/"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(scopes, ",") != "Projects" {
		t.Fatalf("scopes = %v, want [Projects]", scopes)
	}
}

func TestVaultBrowseAndResolveShareConfiguredReaderAndAuth(t *testing.T) {
	root := t.TempDir()
	writeVaultTestNote(t, root, "Projects/İstanbul.md", "# İstanbul\nşehir notu")
	writeVaultTestNote(t, root, "Projects/Group/plan.md", "# Plan\nçalışma")
	writeVaultTestNote(t, root, "Excluded/secret.md", "must not be selected")
	writeVaultTestNote(t, root, ".hidden/private.md", "hidden")
	writeVaultTestNote(t, root, "_trash/old.md", "trash")
	outside := t.TempDir()
	writeVaultTestNote(t, outside, "escape.md", "outside clone")
	if err := os.Symlink(outside, filepath.Join(root, "Projects", "outside-link")); err != nil {
		t.Fatal(err)
	}

	mem := testMemDeps(t)
	mem.VaultClonePath = t.TempDir()
	mem.VaultReader = vaultread.New(root, []string{"Excluded/"})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "browse-token", mem, nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	headers := map[string]string{"Authorization": "Bearer browse-token"}

	if got := doRequest(t, h, http.MethodGet, "/v1/vault/browse", "", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated browse = %d, want %d", got.Code, http.StatusUnauthorized)
	}
	var browse vaultBrowseResponse
	got := doRequest(t, h, http.MethodGet, "/v1/vault/browse?path=Projects", "", headers)
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &browse) != nil {
		t.Fatalf("browse status/body = %d %s", got.Code, got.Body.String())
	}
	if len(browse.Entries) != 2 || browse.Entries[0].Path != "Projects/Group" || browse.Entries[0].Notes != 1 || browse.Entries[1].Path != "Projects/İstanbul.md" {
		t.Fatalf("browse entries = %+v", browse.Entries)
	}
	got = doRequest(t, h, http.MethodGet, "/v1/vault/browse?q=istanbul", "", headers)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "İstanbul.md") {
		t.Fatalf("Turkish folded search status/body = %d %s", got.Code, got.Body.String())
	}

	var resolved vaultResolveResponse
	got = doRequest(t, h, http.MethodGet, "/v1/vault/resolve?ref=Projects/Group", "", headers)
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &resolved) != nil || resolved.Type != "folder" || resolved.Notes != 1 {
		t.Fatalf("resolve folder status/body = %d %s", got.Code, got.Body.String())
	}
	got = doRequest(t, h, http.MethodGet, "/v1/vault/resolve?ref=Projects/İstanbul.md", "", headers)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"type":"note"`) {
		t.Fatalf("resolve note status/body = %d %s", got.Code, got.Body.String())
	}
	for _, ref := range []string{"../outside/escape.md", "Excluded/secret.md", "Projects/outside-link/escape.md"} {
		got = doRequest(t, h, http.MethodGet, "/v1/vault/resolve?ref="+url.QueryEscape(ref), "", headers)
		if got.Code != http.StatusBadRequest {
			t.Errorf("resolve %q = %d %s, want 400", ref, got.Code, got.Body.String())
		}
	}
	got = doRequest(t, h, http.MethodGet, "/v1/vault/resolve?ref=Missing", "", headers)
	if got.Code != http.StatusNotFound {
		t.Fatalf("missing resolve = %d %s, want 404", got.Code, got.Body.String())
	}
	got = doRequest(t, h, http.MethodGet, "/v1/vault/browse?path=..", "", headers)
	if got.Code != http.StatusBadRequest {
		t.Fatalf("browse traversal = %d %s, want 400", got.Code, got.Body.String())
	}

	engineRoot := t.TempDir()
	writeVaultTestNote(t, engineRoot, "EngineOnly.md", "from engine reader")
	engineDeps := &HarnessDeps{Engine: &engine.Deps{VaultReader: vaultread.New(engineRoot, nil)}}
	engineHandler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "browse-token", mem, nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), engineDeps)
	got = doRequest(t, engineHandler, http.MethodGet, "/v1/vault/resolve?ref=EngineOnly.md", "", headers)
	if got.Code != http.StatusOK {
		t.Fatalf("engine reader precedence = %d %s, want 200", got.Code, got.Body.String())
	}
	got = doRequest(t, engineHandler, http.MethodGet, "/v1/vault/resolve?ref=Projects/Group", "", headers)
	if got.Code != http.StatusNotFound {
		t.Fatalf("engine reader fallback precedence = %d %s, want 404", got.Code, got.Body.String())
	}
}

func TestVaultBrowseAndResolveReturnUnavailableWithoutReader(t *testing.T) {
	mem := &MemoryDeps{}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	for _, route := range []string{"/v1/vault/browse", "/v1/vault/resolve?ref=Projects"} {
		got := doRequest(t, h, http.MethodGet, route, "", nil)
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "Vault yapılandırılmadı") {
			t.Errorf("GET %s = %d %s, want configured vault 503", route, got.Code, got.Body.String())
		}
	}
}

func TestNativeVaultToolsEnforceMemoryReadScopes(t *testing.T) {
	root := t.TempDir()
	writeVaultTestNote(t, root, "Projects/allowed.md", "scope needle")
	writeVaultTestNote(t, root, "Daily/blocked.md", "scope needle")
	reader := vaultread.New(root, nil)

	read := tools.NewVaultReadWithScopes(reader, []string{"Projects", "Missing"})
	allowed := read.Execute(context.Background(), json.RawMessage(`{"path":"Projects/allowed.md"}`))
	if allowed.IsError {
		t.Fatalf("allowed read failed: %+v", allowed)
	}
	blocked := read.Execute(context.Background(), json.RawMessage(`{"path":"Daily/blocked.md"}`))
	if !blocked.IsError {
		t.Fatalf("disallowed read succeeded: %+v", blocked)
	}

	search := tools.NewVaultSearchWithScopes(reader, []string{"Projects"})
	result := search.Execute(context.Background(), json.RawMessage(`{"query":"scope needle"}`))
	if result.IsError || !strings.Contains(result.Output, "Projects/allowed.md") || strings.Contains(result.Output, "Daily/blocked.md") {
		t.Fatalf("scoped search result = %+v", result)
	}
}

func TestNativeVaultToolsTreatUnknownScopesAsAll(t *testing.T) {
	root := t.TempDir()
	writeVaultTestNote(t, root, "Daily/available.md", "scope needle")
	read := tools.NewVaultReadWithScopes(vaultread.New(root, nil), []string{"Missing"})
	result := read.Execute(context.Background(), json.RawMessage(`{"path":"Daily/available.md"}`))
	if result.IsError {
		t.Fatalf("unknown scope should default to all folders: %+v", result)
	}
}

func TestMCPBridgeDoesNotRegisterNativeVaultTools(t *testing.T) {
	root := t.TempDir()
	deps := &engine.Deps{VaultReader: vaultread.New(root, nil)}
	bridge, err := deps.BuildBridge(engine.Request{WorkDir: root})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MemorySearch", "MemoryRead"} {
		if _, ok := bridge.Registry.Get(name); ok {
			t.Errorf("MCP bridge registered native tool %s", name)
		}
	}
}

func writeVaultTestNote(t *testing.T, root, relativePath, content string) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
