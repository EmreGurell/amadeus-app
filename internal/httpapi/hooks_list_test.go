package httpapi

// H8.1c: GET /v1/harness/hooks lists what hooks.json loads, without running it.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hooksListRequest(t *testing.T, h http.Handler, method string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/v1/harness/hooks", nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// hooksListFixture puts HOME on a temporary directory and writes body (unless
// empty) to the hook file under it.
func hooksListFixture(t *testing.T, body string) (http.Handler, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "state", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return cliUpdatesHandler(t, "", WithHooksFile(path)), home
}

func hooksListGet(t *testing.T, h http.Handler) (HooksListView, string) {
	t.Helper()
	rec := hooksListRequest(t, h, http.MethodGet, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got HooksListView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got, rec.Body.String()
}

func TestHooksListWithoutAFile(t *testing.T) {
	h, _ := hooksListFixture(t, "")
	got, body := hooksListGet(t, h)
	if got.Exists || got.Error != "" || got.Path != "~/state/hooks.json" {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{`"hooks":[]`, `"invalid":[]`, `"unsupported":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in %s", want, body)
		}
	}
}

func TestHooksListValidFileNeverRunsAHook(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	long := "touch " + mark + " # token=sahte-sir-degeri " + strings.Repeat("ş", 300)
	h, _ := hooksListFixture(t, `{"hooks":{
		"PreToolUse":[{"matcher":"Bash|Write","hooks":[{"type":"command","name":"guard","command":"`+long+`","onFailure":"block"}]}],
		"PostToolUse":[{"hooks":[{"type":"command","command":"touch `+mark+`","timeout":5,"onFailure":"block"}]}]}}`)
	got, body := hooksListGet(t, h)
	if !got.Exists || got.Error != "" || len(got.Hooks) != 2 {
		t.Fatalf("%+v", got)
	}
	pre, post := got.Hooks[0], got.Hooks[1]
	if pre.Name != "guard" || pre.Event != "PreToolUse" || pre.Matcher != "Bash|Write" || pre.TimeoutSeconds != 30 || pre.OnFailure != "block" {
		t.Errorf("pre %+v", pre)
	}
	if strings.Contains(body, "sahte-sir-degeri") || !strings.Contains(pre.Command, "[gizlendi]") {
		t.Errorf("command not masked: %s", pre.Command)
	}
	if r := []rune(pre.Command); len(r) != 201 || r[200] != '…' {
		t.Errorf("command has %d runes: %s", len(r), pre.Command)
	}
	if post.Name != "PostToolUse#1" || post.Matcher != "*" || post.TimeoutSeconds != 5 || post.OnFailure != "" || post.Command != "touch "+mark {
		t.Errorf("post %+v", post)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("listing ran a hook")
	}
}

func TestHooksListPartlyBrokenFile(t *testing.T) {
	h, _ := hooksListFixture(t, `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":""},{"type":"command","command":"true"}]}],"Notification":[]}}`)
	got, _ := hooksListGet(t, h)
	if len(got.Hooks) != 1 || len(got.Invalid) != 1 || !strings.Contains(got.Invalid[0], "command boş") {
		t.Fatalf("%+v", got)
	}
	if len(got.Unsupported) != 1 || got.Unsupported[0] != "Notification" || got.Error != "" {
		t.Fatalf("%+v", got)
	}
}

func TestHooksListUnreadableFile(t *testing.T) {
	h, home := hooksListFixture(t, `{broken`)
	got, body := hooksListGet(t, h)
	if !got.Exists || !strings.Contains(got.Error, "JSON") || len(got.Hooks) != 0 {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(body, home) {
		t.Errorf("home directory in %s", body)
	}
}

func TestHooksListIsOwnerOnlyAndReadOnly(t *testing.T) {
	h, _ := hooksListFixture(t, "")
	if rec := hooksListRequest(t, h, http.MethodGet, map[string]string{deviceIDHeader: "phone-1"}); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "owner_only") {
		t.Fatalf("device: %d %s", rec.Code, rec.Body)
	}
	if rec := hooksListRequest(t, h, http.MethodGet, map[string]string{deviceIDHeader: "bad id!"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed device id: %d", rec.Code)
	}
	for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodDelete} {
		if rec := hooksListRequest(t, h, method, nil); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", method, rec.Code)
		}
	}
	guarded := cliUpdatesHandler(t, "test-token", WithHooksFile(filepath.Join(t.TempDir(), "hooks.json")))
	if rec := hooksListRequest(t, guarded, http.MethodGet, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
}

func TestHooksListEndpointIsAbsentWithoutIt(t *testing.T) {
	for _, h := range []http.Handler{cliUpdatesHandler(t, ""), cliUpdatesHandler(t, "", WithHooksFile(""))} {
		if rec := hooksListRequest(t, h, http.MethodGet, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("no hook file wired: %d, want 404", rec.Code)
		}
	}
}
