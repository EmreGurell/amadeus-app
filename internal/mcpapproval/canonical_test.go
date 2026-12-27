package mcpapproval

import (
	"encoding/json"
	"strings"
	"testing"
)

// H3.6h fix 2: one lossless canonical form for the signature, the audit hash
// and the forwarded call.
func TestCanonicalArgsKeepsNumbersExactly(t *testing.T) {
	for in, want := range map[string]string{
		`{"amount":9007199254740993}`:           `{"amount":9007199254740993}`,
		`{"b":1, "a":1.0}`:                      `{"a":1.0,"b":1}`,
		`{"e":1e400,"f":-2.5E-3}`:               `{"e":1e400,"f":-2.5E-3}`,
		`{"x":0.30000000000000000000000000001}`: `{"x":0.30000000000000000000000000001}`,
		`{"nested":{"z":[1,{"y":2}],"a":null}}`: `{"nested":{"a":null,"z":[1,{"y":2}]}}`,
		``:                                      `{}`,
		"  \n ":                                 `{}`,
		`[1,2]`:                                 `[1,2]`,
	} {
		got, err := CanonicalArgs(json.RawMessage(in))
		if err != nil || string(got) != want {
			t.Fatalf("CanonicalArgs(%q) = %s, %v; want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{`{"a":1,"a":2}`, `{"a":{"b":1,"b":1}}`, `{"a":1} {"b":2}`, `{"a":`, `{"a":1}x`, strings.Repeat("[", 600) + strings.Repeat("]", 600)} {
		if _, err := CanonicalArgs(json.RawMessage(bad)); err == nil {
			t.Fatalf("CanonicalArgs(%.40q) succeeded", bad)
		}
	}
}

func TestCanonicalArgsHashTellsNumbersApart(t *testing.T) {
	h := func(s string) string { return CanonicalArgsHash(json.RawMessage(s)) }
	if h(`{"n":9007199254740993}`) == h(`{"n":9007199254740992}`) {
		t.Fatal("two different large numbers share a hash")
	}
	if h(`{"n":1}`) == h(`{"n":1.0}`) || h(`{"n":1e3}`) == h(`{"n":1000}`) {
		t.Fatal("different number literals share a hash")
	}
	if h(`{"a":1,"b":"x"}`) != h(` {"b":"x","a":1} `) {
		t.Fatal("key order or spacing changed the hash")
	}
	if !strings.HasPrefix(h(`{"a":1,"a":2}`), "raw:") {
		t.Fatal("a duplicate key was hashed as canonical")
	}
	if h(``) != h(`{}`) {
		t.Fatal("empty input is not the empty object")
	}
}
