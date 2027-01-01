package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeSandboxSettings struct {
	view    SandboxSettingView
	applied []string
	refuse  string
}

func (f *fakeSandboxSettings) View() SandboxSettingView { return f.view }

func (f *fakeSandboxSettings) Apply(mode, who string) (SandboxSettingView, error) {
	if f.refuse != "" {
		return f.view, &SandboxSettingRefusal{Message: f.refuse}
	}
	f.applied = append(f.applied, mode+"/"+who)
	f.view.Mode, f.view.Source = mode, "setting"
	return f.view, nil
}

func (f *fakeSandboxSettings) ApplyNetwork(network, who string) (SandboxSettingView, error) {
	f.applied = append(f.applied, network+"/"+who)
	f.view.Network = network
	return f.view, nil
}

func (f *fakeSandboxSettings) ApplySite(site string, allowed bool, who string) (SandboxSettingView, error) {
	f.applied = append(f.applied, fmt.Sprintf("%s %t/%s", site, allowed, who))
	return f.view, nil
}

func sandboxHandler(t *testing.T, s SandboxSettings) http.Handler {
	t.Helper()
	return cliUpdatesHandler(t, "", WithBashSandboxSettings(s))
}

func sandboxRequest(t *testing.T, h http.Handler, method, body string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/v1/harness/sandbox", strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSandboxSettingGetReportsTheView(t *testing.T) {
	f := &fakeSandboxSettings{view: SandboxSettingView{Mode: "off", Available: false, UnavailableReason: "nope", Platform: "linux", Keychain: "deny", Source: "default"}}
	rec := sandboxRequest(t, sandboxHandler(t, f), http.MethodGet, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"mode": "off", "available": false, "unavailable_reason": "nope", "platform": "linux", "keychain": "deny", "source": "default"} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
}

func TestSandboxSettingPutAppliesAndReturnsTheNewView(t *testing.T) {
	f := &fakeSandboxSettings{view: SandboxSettingView{Mode: "off", Available: true, Source: "default"}}
	rec := sandboxRequest(t, sandboxHandler(t, f), http.MethodPut, `{"mode":"auto"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mode":"auto"`) || !strings.Contains(rec.Body.String(), `"source":"setting"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(f.applied) != 1 || f.applied[0] != "auto/owner" {
		t.Fatalf("applied %v", f.applied)
	}
}

func TestSandboxSettingPutChangesOneThingAboutTheInternet(t *testing.T) {
	f := &fakeSandboxSettings{}
	h := sandboxHandler(t, f)
	for _, body := range []string{`{"network":"sites"}`, `{"site":"a.com","allowed":true}`, `{"site":"a.com","allowed":false}`} {
		if rec := sandboxRequest(t, h, http.MethodPut, body, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if got := strings.Join(f.applied, ", "); got != "sites/owner, a.com true/owner, a.com false/owner" {
		t.Fatalf("applied %s", got)
	}
}

func TestSandboxSettingPutRefusalIs409WithThePlainReason(t *testing.T) {
	f := &fakeSandboxSettings{refuse: "Bu bilgisayarda kafes kurulamıyor"}
	rec := sandboxRequest(t, sandboxHandler(t, f), http.MethodPut, `{"mode":"strict"}`, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "kafes kurulamıyor") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSandboxSettingIsOwnerOnlyAPairedDeviceCannotChangeIt(t *testing.T) {
	f := &fakeSandboxSettings{}
	h := sandboxHandler(t, f)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		rec := sandboxRequest(t, h, method, `{"mode":"off"}`, map[string]string{deviceIDHeader: "phone-1"})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s with a device id: %d %s", method, rec.Code, rec.Body)
		}
	}
	if rec := sandboxRequest(t, h, http.MethodPut, `{"mode":"off"}`, map[string]string{deviceIDHeader: "bad id!"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed device id: %d", rec.Code)
	}
	if len(f.applied) != 0 {
		t.Fatalf("a device changed the setting: %v", f.applied)
	}
}

func TestSandboxSettingPutRejectsBadBodiesAndMethods(t *testing.T) {
	f := &fakeSandboxSettings{}
	h := sandboxHandler(t, f)
	for _, body := range []string{``, `nope`, `{}`, `{"mode":""}`, `{"mode":"sometimes"}`, `{"mode":"auto","extra":1}`,
		`{"network":"closed"}`, `{"mode":"auto"} x`, `{"site":"a.com"}`, `{"allowed":true}`, `{"mode":"auto","network":"sites"}`,
		`{"mode":"auto","allowed":true}`, `{"network":"open","site":"a.com","allowed":true}`} {
		if rec := sandboxRequest(t, h, http.MethodPut, body, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: %d, want 400", body, rec.Code)
		}
	}
	if rec := sandboxRequest(t, h, http.MethodDelete, "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", rec.Code)
	}
	if len(f.applied) != 0 {
		t.Fatalf("applied %v", f.applied)
	}
}

func TestSandboxSettingEndpointIsAbsentWithoutIt(t *testing.T) {
	rec := sandboxRequest(t, cliUpdatesHandler(t, ""), http.MethodGet, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("no settings wired: %d, want 404 (an old gateway answers the same)", rec.Code)
	}
}
