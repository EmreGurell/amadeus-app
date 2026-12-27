package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/agents"
)

// H4.1c: the gateway's agent API reads and writes memory_isolated, the same
// full round-trip every other policy field takes. A body without it (an
// older backend) means false.
func TestAgentAPIRoundTripsMemoryIsolated(t *testing.T) {
	roster := agents.New()

	create := httptest.NewRecorder()
	handleAgentCreate(create, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(
		`{"id":"gizli","name":"Gizli","persona":"p","task":"t","brand":"claude","memory_isolated":true,"memory_write_policy":"none"}`)), roster)
	if create.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", create.Code, create.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["memory_isolated"] != true || created["memory_write_policy"] != "none" {
		t.Fatalf("create response = %v", created)
	}
	if a, _ := roster.Resolve("gizli"); !a.Memory.Isolated || a.Memory.WritePolicy != agents.MemoryWritePolicyNone {
		t.Fatalf("table Memory = %+v", a.Memory)
	}

	// The cache the gateway writes from the table carries it (omitempty).
	cache := filepath.Join(t.TempDir(), "agents.cache.yaml")
	if err := agents.SaveCache(roster, cache); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(cache); !strings.Contains(string(data), "isolated: true") {
		t.Fatalf("cache:\n%s", data)
	}

	// An older backend's PUT has no memory_isolated: the full replace makes
	// the agent not isolated, and the response says so explicitly.
	update := httptest.NewRecorder()
	handleAgentUpdate(update, httptest.NewRequest(http.MethodPut, "/v1/agents/gizli", strings.NewReader(
		`{"name":"Gizli","persona":"p","task":"t","brand":"claude"}`)), roster, "gizli")
	if update.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", update.Code, update.Body.String())
	}
	var updated map[string]any
	if err := json.Unmarshal(update.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if v, ok := updated["memory_isolated"]; !ok || v != false {
		t.Fatalf("update response memory_isolated = %v (present %v), want an explicit false", v, ok)
	}
	if a, _ := roster.Resolve("gizli"); a.Memory.Isolated {
		t.Fatalf("table still isolated after a PUT without the field")
	}

	// And back on.
	update = httptest.NewRecorder()
	handleAgentUpdate(update, httptest.NewRequest(http.MethodPut, "/v1/agents/gizli", strings.NewReader(
		`{"name":"Gizli","persona":"p","task":"t","brand":"claude","memory_isolated":true}`)), roster, "gizli")
	if update.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", update.Code, update.Body.String())
	}
	if a, _ := roster.Resolve("gizli"); !a.Memory.Isolated {
		t.Fatalf("table not isolated after PUT memory_isolated:true")
	}
	if got := toAgentResponse(mustResolve(t, roster, "gizli"), nil); !got.MemoryIsolated {
		t.Fatalf("list response = %+v", got)
	}
}

// A non-boolean memory_isolated is a bad request, not a silent false.
func TestAgentAPIRefusesANonBooleanMemoryIsolated(t *testing.T) {
	roster := agents.New()
	rec := httptest.NewRecorder()
	handleAgentCreate(rec, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(
		`{"id":"x","name":"X","persona":"p","task":"t","brand":"claude","memory_isolated":"true"}`)), roster)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	if roster.Len() != 0 {
		t.Fatal("agent added despite the bad body")
	}
}

// H4.1c fix 1: Go decodes JSON null into a bool as false, so a full-replace
// PUT carrying "memory_isolated": null would quietly turn isolation off.
// When the field is in the body it is true or false; null and every other
// type are a 400 that leaves the table as it was, on create and on update.
// A body without the field is false (the full-replace contract).
func TestAgentAPIMemoryIsolatedIsTrueOrFalseOnly(t *testing.T) {
	const base = `"name":"Gizli","persona":"p","task":"t","brand":"claude"`
	bad := []string{`null`, `1`, `0`, `"true"`, `"false"`, `{}`, `[]`, `[true]`}

	for _, v := range bad {
		roster := agents.New()
		rec := httptest.NewRecorder()
		handleAgentCreate(rec, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(
			`{"id":"gizli",`+base+`,"memory_isolated":`+v+`}`)), roster)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("create memory_isolated=%s: %d %s", v, rec.Code, rec.Body.String())
		}
		if roster.Len() != 0 {
			t.Errorf("create memory_isolated=%s added the agent", v)
		}
	}

	roster := agents.New()
	create := httptest.NewRecorder()
	handleAgentCreate(create, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(
		`{"id":"gizli",`+base+`,"memory_isolated":true,"memory_write_policy":"none"}`)), roster)
	if create.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", create.Code, create.Body.String())
	}
	before := mustResolve(t, roster, "gizli")
	for _, v := range bad {
		rec := httptest.NewRecorder()
		// Every other field changes too: a refused body changes nothing.
		handleAgentUpdate(rec, httptest.NewRequest(http.MethodPut, "/v1/agents/gizli", strings.NewReader(
			`{"name":"Başka","persona":"q","task":"u","brand":"claude","memory_isolated":`+v+`}`)), roster, "gizli")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("update memory_isolated=%s: %d %s", v, rec.Code, rec.Body.String())
		}
		if after := mustResolve(t, roster, "gizli"); !reflect.DeepEqual(after, before) {
			t.Errorf("update memory_isolated=%s changed the agent:\n%+v\nwas\n%+v", v, after, before)
		}
	}

	for _, tc := range []struct {
		field string
		want  bool
	}{
		{`,"memory_isolated":false`, false},
		{`,"memory_isolated":true`, true},
		{``, false},
		{`,"memory_isolated":true`, true},
		{`,"memory_isolated" : false `, false},
	} {
		rec := httptest.NewRecorder()
		handleAgentUpdate(rec, httptest.NewRequest(http.MethodPut, "/v1/agents/gizli", strings.NewReader(
			`{`+base+tc.field+`}`)), roster, "gizli")
		if rec.Code != http.StatusOK {
			t.Fatalf("update %q = %d: %s", tc.field, rec.Code, rec.Body.String())
		}
		if got := mustResolve(t, roster, "gizli").Memory.Isolated; got != tc.want {
			t.Fatalf("update %q: isolated %v, want %v", tc.field, got, tc.want)
		}
	}

	for _, tc := range []struct {
		id, field string
		want      bool
	}{
		{"acik", `,"memory_isolated":false`, false},
		{"kapali", `,"memory_isolated":true`, true},
		{"yok", ``, false},
	} {
		rec := httptest.NewRecorder()
		handleAgentCreate(rec, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(
			`{"id":"`+tc.id+`",`+base+tc.field+`}`)), roster)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d: %s", tc.id, rec.Code, rec.Body.String())
		}
		if got := mustResolve(t, roster, tc.id).Memory.Isolated; got != tc.want {
			t.Fatalf("create %s: isolated %v, want %v", tc.id, got, tc.want)
		}
	}
}

// H4.1c fix 2: the body ends after the first JSON value. Trailing data
// ("{...} garbage", a second object) is a 400 on create and update, and the
// table and the cache stay as they were; trailing whitespace is fine.
func TestAgentAPIRefusesTrailingBodyData(t *testing.T) {
	const create = `{"id":"gizli","name":"Gizli","persona":"p","task":"t","brand":"claude","memory_isolated":true}`
	const update = `{"name":"Başka","persona":"q","task":"u","brand":"claude","memory_isolated":true}`
	trailers := []string{` garbage`, `{"memory_isolated":false}`, ` {"memory_isolated":false}`, `]`, `,`, `0`}

	for _, tail := range trailers {
		roster := agents.New()
		rec := httptest.NewRecorder()
		handleAgentCreate(rec, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(create+tail)), roster)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("create + %q = %d: %s", tail, rec.Code, rec.Body.String())
		}
		if roster.Len() != 0 {
			t.Errorf("create + %q added the agent", tail)
		}
	}

	roster := agents.New()
	seed := httptest.NewRecorder()
	handleAgentCreate(seed, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(create)), roster)
	if seed.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", seed.Code, seed.Body.String())
	}
	before := mustResolve(t, roster, "gizli")
	cache := filepath.Join(t.TempDir(), "agents.cache.yaml")
	if err := agents.SaveCache(roster, cache); err != nil {
		t.Fatal(err)
	}
	cacheBefore, _ := os.ReadFile(cache)

	for _, tail := range trailers {
		rec := httptest.NewRecorder()
		handleAgentUpdate(rec, httptest.NewRequest(http.MethodPut, "/v1/agents/gizli", strings.NewReader(update+tail)), roster, "gizli")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("update + %q = %d: %s", tail, rec.Code, rec.Body.String())
		}
		after := mustResolve(t, roster, "gizli")
		if !reflect.DeepEqual(after, before) || !after.Memory.Isolated {
			t.Errorf("update + %q changed the agent:\n%+v\nwas\n%+v", tail, after, before)
		}
	}
	if err := agents.SaveCache(roster, cache); err != nil {
		t.Fatal(err)
	}
	if cacheAfter, _ := os.ReadFile(cache); string(cacheAfter) != string(cacheBefore) {
		t.Errorf("cache changed after refused updates:\n%s\nwas\n%s", cacheAfter, cacheBefore)
	}

	// Trailing whitespace of any kind is accepted.
	for _, tail := range []string{"\n", " ", "\r\n", " \t\n "} {
		rec := httptest.NewRecorder()
		handleAgentUpdate(rec, httptest.NewRequest(http.MethodPut, "/v1/agents/gizli", strings.NewReader(update+tail)), roster, "gizli")
		if rec.Code != http.StatusOK {
			t.Fatalf("update + %q = %d: %s", tail, rec.Code, rec.Body.String())
		}
		if !mustResolve(t, roster, "gizli").Memory.Isolated {
			t.Fatalf("update + %q lost isolation", tail)
		}
		fresh := agents.New()
		rec = httptest.NewRecorder()
		handleAgentCreate(rec, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(create+tail)), fresh)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create + %q = %d: %s", tail, rec.Code, rec.Body.String())
		}
	}
}

func mustResolve(t *testing.T, roster *agents.Table, id string) agents.Agent {
	t.Helper()
	a, ok := roster.Resolve(id)
	if !ok {
		t.Fatalf("%s not in the table", id)
	}
	return a
}
