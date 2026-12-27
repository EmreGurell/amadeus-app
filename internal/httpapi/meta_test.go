package httpapi

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"amadeus/internal/router"
)

func metaTestHandler(t *testing.T, token string, opts ...HandlerOption) http.Handler {
	t.Helper()
	r := testRouter(t, &fakeExecutor{result: router.Result{}})
	return NewHandler(r, testVaultStore(t), token, testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil, append([]HandlerOption{WithGatewayVersion("abc1234")}, opts...)...)
}

func TestMetaStorageBlockedFollowsTheStateAndIsAbsentWithoutTheOption(t *testing.T) {
	blocked := false
	h := metaTestHandler(t, "secret-token", WithStorageBlocked(func() bool { return blocked }))
	field := func(h http.Handler) (any, bool) {
		rec := doRequest(t, h, http.MethodGet, MetaPath, "", nil)
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		v, ok := raw["storage_blocked"]
		return v, ok
	}
	if _, ok := field(h); ok {
		t.Fatal("storage_blocked must be omitted while false")
	}
	blocked = true
	if v, ok := field(h); !ok || v != true {
		t.Fatalf("storage_blocked = %v, %v; want true", v, ok)
	}
	blocked = false
	if _, ok := field(h); ok {
		t.Fatal("storage_blocked must disappear when access returns")
	}
	if _, ok := field(metaTestHandler(t, "secret-token")); ok {
		t.Fatal("without the option the field must not exist")
	}
}

func TestMetaIsPublicAndMinimal(t *testing.T) {
	h := metaTestHandler(t, "secret-token")

	rec := doRequest(t, h, http.MethodGet, MetaPath, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 without credentials; body=%s", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 4 {
		t.Fatalf("meta must expose exactly 4 fields, got %v", raw)
	}
	var got metaResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.APIVersion != APIVersion || got.MinClientAPI != MinClientAPI || got.GatewayVersion != "abc1234" {
		t.Fatalf("got %+v", got)
	}
	if !sort.StringsAreSorted(got.Capabilities) || len(got.Capabilities) == 0 {
		t.Fatalf("capabilities = %v", got.Capabilities)
	}
	for _, c := range []string{"chat.stream", "rooms", "skills", "memory"} {
		found := false
		for _, g := range got.Capabilities {
			found = found || g == c
		}
		if !found {
			t.Fatalf("capability %q missing in %v", c, got.Capabilities)
		}
	}
}

func TestMetaRejectsNonGetAndOthersStayAuthenticated(t *testing.T) {
	h := metaTestHandler(t, "secret-token")
	if rec := doRequest(t, h, http.MethodPost, MetaPath, "{}", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
	rec := doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("other routes status = %d, want 401", rec.Code)
	}
	if strings.Contains(doRequest(t, h, http.MethodGet, MetaPath, "", nil).Body.String(), "secret-token") {
		t.Fatal("token leaked")
	}
}
