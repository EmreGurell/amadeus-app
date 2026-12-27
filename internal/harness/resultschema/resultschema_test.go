package resultschema

import (
	"fmt"
	"strings"
	"testing"
)

func mustCompile(t *testing.T, raw string) *Schema {
	t.Helper()
	s, err := Compile([]byte(raw))
	if err != nil {
		t.Fatalf("Compile(%s): %v", raw, err)
	}
	return s
}

func TestCompileRejectsUnsupportedAndMalformed(t *testing.T) {
	cases := []struct{ name, schema, want string }{
		{"ref", `{"type":"object","properties":{"a":{"$ref":"#/x"}}}`, "unsupported: $ref"},
		{"oneOf", `{"type":"object","oneOf":[]}`, "unsupported: oneOf"},
		{"anyOf", `{"type":"object","anyOf":[]}`, "unsupported: anyOf"},
		{"allOf", `{"type":"object","allOf":[]}`, "unsupported: allOf"},
		{"pattern", `{"type":"object","properties":{"a":{"type":"string","pattern":"x"}}}`, "unsupported: pattern"},
		{"format", `{"type":"object","properties":{"a":{"type":"string","format":"email"}}}`, "unsupported: format"},
		{"unknown key", `{"type":"object","title":"x"}`, "unsupported: title"},
		{"root not object", `{"type":"array","items":{"type":"string"}}`, "root"},
		{"root without type", `{"properties":{}}`, "root"},
		{"type list", `{"type":["object","null"]}`, "type"},
		{"unknown type", `{"type":"object","properties":{"a":{"type":"date"}}}`, "type"},
		{"additionalProperties schema", `{"type":"object","additionalProperties":{"type":"string"}}`, "additionalProperties"},
		{"items array", `{"type":"object","properties":{"a":{"type":"array","items":[{"type":"string"}]}}}`, "items"},
		{"enum object", `{"type":"object","properties":{"a":{"enum":[{"x":1}]}}}`, "enum"},
		{"enum empty", `{"type":"object","properties":{"a":{"enum":[]}}}`, "enum"},
		{"required not strings", `{"type":"object","required":[1]}`, "required"},
		{"negative minItems", `{"type":"object","properties":{"a":{"type":"array","minItems":-1}}}`, "minItems"},
		{"fractional maxLength", `{"type":"object","properties":{"a":{"type":"string","maxLength":1.5}}}`, "maxLength"},
		{"min greater than max", `{"type":"object","properties":{"a":{"type":"number","minimum":5,"maximum":1}}}`, "minimum"},
		{"not json", `{`, "JSON"},
		{"not an object", `[]`, "object"},
		{"description wrong type", `{"type":"object","description":3}`, "description"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Compile([]byte(c.schema))
			if err == nil {
				t.Fatalf("expected error for %s", c.schema)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

func TestCompileLimits(t *testing.T) {
	big := `{"type":"object","description":"` + strings.Repeat("x", MaxSchemaBytes) + `"}`
	if _, err := Compile([]byte(big)); err == nil || !strings.Contains(err.Error(), "16 KiB") {
		t.Fatalf("size limit: %v", err)
	}
	deep := `{"type":"string"}`
	for i := 0; i < MaxDepth; i++ { // root + MaxDepth levels = MaxDepth+1 deep
		deep = `{"type":"object","properties":{"a":` + deep + `}}`
	}
	if _, err := Compile([]byte(deep)); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("depth limit: %v", err)
	}
	okDeep := `{"type":"string"}`
	for i := 0; i < MaxDepth-1; i++ {
		okDeep = `{"type":"object","properties":{"a":` + okDeep + `}}`
	}
	if _, err := Compile([]byte(okDeep)); err != nil {
		t.Fatalf("depth exactly at the limit must compile: %v", err)
	}
	var props []string
	for i := 0; i <= MaxProperties; i++ {
		props = append(props, fmt.Sprintf(`"p%d":{"type":"string"}`, i))
	}
	many := `{"type":"object","properties":{` + strings.Join(props, ",") + `}}`
	if len(many) > MaxSchemaBytes {
		t.Fatalf("test schema itself is over the size limit: %d", len(many))
	}
	if _, err := Compile([]byte(many)); err == nil || !strings.Contains(err.Error(), "properties") {
		t.Fatalf("property limit: %v", err)
	}
}

func TestNormalizeIsStableAndKeyOrderInsensitive(t *testing.T) {
	a, err := Normalize([]byte(`{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"integer"}},"required":["a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Normalize([]byte(`{ "required":["a"], "properties":{"a":{"type":"integer"},"b":{"type":"string"}}, "type":"object" }`))
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("normalized forms differ:\n%s\n%s", a, b)
	}
	if strings.ContainsAny(a, " \n") {
		t.Fatalf("normalized form must be compact: %q", a)
	}
}

func TestValidate(t *testing.T) {
	schema := mustCompile(t, `{
	  "type":"object",
	  "description":"ignored",
	  "required":["summary","files"],
	  "additionalProperties":false,
	  "properties":{
	    "summary":{"type":"string","minLength":2,"maxLength":10},
	    "score":{"type":"number","minimum":0,"maximum":1},
	    "count":{"type":"integer","minimum":0},
	    "ok":{"type":"boolean"},
	    "nothing":{"type":"null"},
	    "level":{"enum":["low","high",3,true,null]},
	    "files":{"type":"array","minItems":1,"maxItems":3,"items":{
	      "type":"object","required":["name"],"properties":{"name":{"type":"string"},"line":{"type":"integer"}}}}
	  }}`)
	valid := []string{
		`{"summary":"hi","files":[{"name":"a"}]}`,
		`{"summary":"çok iyi","files":[{"name":"a","line":3},{"name":"b"}],"score":0.5,"count":2,"ok":true,"nothing":null,"level":"low"}`,
		`{"summary":"hi","files":[{"name":"a"}],"level":3}`,
		`{"summary":"hi","files":[{"name":"a"}],"level":null}`,
		`{"summary":"hi","files":[{"name":"a"}],"count":2.0}`,
		`{"summary":"hi","files":[{"name":"a"}],"score":1}`,
	}
	for _, in := range valid {
		if errs := schema.Validate([]byte(in)); len(errs) != 0 {
			t.Errorf("%s should be valid, got %v", in, errs)
		}
	}
	invalid := []struct{ in, want string }{
		{`{"files":[{"name":"a"}]}`, `$.summary: required property is missing`},
		{`{"summary":"hi"}`, `$.files: required property is missing`},
		{`{"summary":"h","files":[{"name":"a"}]}`, `$.summary: shorter than minLength 2`},
		{`{"summary":"hello world!","files":[{"name":"a"}]}`, `$.summary: longer than maxLength 10`},
		{`{"summary":5,"files":[{"name":"a"}]}`, `$.summary: expected string, got integer`},
		{`{"summary":"hi","files":[]}`, `$.files: fewer than minItems 1`},
		{`{"summary":"hi","files":[{"name":"a"},{"name":"a"},{"name":"a"},{"name":"a"}]}`, `$.files: more than maxItems 3`},
		{`{"summary":"hi","files":[{"name":"a"},{"name":"b"},{"line":1}]}`, `$.files[2].name: required property is missing`},
		{`{"summary":"hi","files":[{"name":"a","line":1.5}]}`, `$.files[0].line: expected integer, got number`},
		{`{"summary":"hi","files":[{"name":"a"}],"score":1.5}`, `$.score: greater than maximum 1`},
		{`{"summary":"hi","files":[{"name":"a"}],"score":-1}`, `$.score: less than minimum 0`},
		{`{"summary":"hi","files":[{"name":"a"}],"ok":"yes"}`, `$.ok: expected boolean, got string`},
		{`{"summary":"hi","files":[{"name":"a"}],"nothing":1}`, `$.nothing: expected null, got integer`},
		{`{"summary":"hi","files":[{"name":"a"}],"level":"mid"}`, `$.level: not one of the allowed enum values`},
		{`{"summary":"hi","files":[{"name":"a"}],"extra":1}`, `$.extra: additional property is not allowed`},
		{`["x"]`, `$: expected object, got array`},
		{`{"summary":"hi","files":[{"name":"a"}]`, `$: not valid JSON`},
	}
	for _, c := range invalid {
		errs := schema.Validate([]byte(c.in))
		if len(errs) == 0 {
			t.Errorf("%s should be invalid", c.in)
			continue
		}
		found := false
		for _, e := range errs {
			if e == c.want || (strings.HasSuffix(c.want, "not valid JSON") && strings.HasPrefix(e, c.want)) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: want error %q, got %q", c.in, c.want, errs)
		}
	}
}

func TestValidatePathFormatForOddPropertyNames(t *testing.T) {
	schema := mustCompile(t, `{"type":"object","properties":{"a b":{"type":"string"}}}`)
	errs := schema.Validate([]byte(`{"a b":1}`))
	if len(errs) != 1 || errs[0] != `$["a b"]: expected string, got integer` {
		t.Fatalf("got %q", errs)
	}
}

func TestValidateCapsErrorsAndSize(t *testing.T) {
	schema := mustCompile(t, `{"type":"object","properties":{"xs":{"type":"array","items":{"type":"string"}}}}`)
	var items []string
	for i := 0; i < 25; i++ {
		items = append(items, "1")
	}
	errs := schema.Validate([]byte(`{"xs":[` + strings.Join(items, ",") + `]}`))
	if len(errs) != MaxErrors {
		t.Fatalf("want %d errors, got %d: %q", MaxErrors, len(errs), errs)
	}
	huge := `{"xs":["` + strings.Repeat("a", MaxResultBytes) + `"]}`
	errs = schema.Validate([]byte(huge))
	if len(errs) != 1 || !strings.Contains(errs[0], "256 KiB") {
		t.Fatalf("size error: %q", errs)
	}
}

func TestAdditionalPropertiesUnsetIsFree(t *testing.T) {
	schema := mustCompile(t, `{"type":"object","properties":{"a":{"type":"string"}}}`)
	if errs := schema.Validate([]byte(`{"a":"x","b":[1,2]}`)); len(errs) != 0 {
		t.Fatalf("unset additionalProperties must allow extras: %v", errs)
	}
}

// --- exact numbers (H6.1a review 1) ---

func problems(t *testing.T, schema, doc string) []string {
	t.Helper()
	return mustCompile(t, schema).Validate([]byte(doc))
}

func TestNumbersAreCheckedExactlyBeyondFloat64(t *testing.T) {
	const schema = `{"type":"object","properties":{"n":{"type":"integer","maximum":9007199254740992}}}`
	if got := problems(t, schema, `{"n":9007199254740992}`); len(got) != 0 {
		t.Fatalf("the maximum itself is valid: %v", got)
	}
	got := problems(t, schema, `{"n":9007199254740993}`)
	if len(got) != 1 || !strings.Contains(got[0], "greater than maximum 9007199254740992") {
		t.Fatalf("2^53+1 is above 2^53: %v", got)
	}
	const low = `{"type":"object","properties":{"n":{"type":"integer","minimum":9007199254740993}}}`
	if got := problems(t, low, `{"n":9007199254740992}`); len(got) != 1 || !strings.Contains(got[0], "less than minimum 9007199254740993") {
		t.Fatalf("2^53 is below 2^53+1: %v", got)
	}
	if got := problems(t, low, `{"n":9007199254740993}`); len(got) != 0 {
		t.Fatalf("2^53+1 meets minimum 2^53+1: %v", got)
	}
	// Larger than int64, still exact.
	const huge = `{"type":"object","properties":{"n":{"type":"integer","maximum":123456789012345678901234567890}}}`
	if got := problems(t, huge, `{"n":123456789012345678901234567891}`); len(got) != 1 {
		t.Fatalf("beyond int64: %v", got)
	}
}

func TestIntegerFollowsTheJSONSchemaRule(t *testing.T) {
	const schema = `{"type":"object","properties":{"n":{"type":"integer"}}}`
	for _, ok := range []string{`1`, `1.0`, `1.00`, `1e3`, `1E+2`, `10e-1`, `-0`, `0.0`} {
		if got := problems(t, schema, `{"n":`+ok+`}`); len(got) != 0 {
			t.Errorf("%s is an integer: %v", ok, got)
		}
	}
	for _, bad := range []string{`1.5`, `0.1`, `1e-1`, `2.50`} {
		got := problems(t, schema, `{"n":`+bad+`}`)
		if len(got) != 1 || !strings.Contains(got[0], "expected integer, got number") {
			t.Errorf("%s is not an integer: %v", bad, got)
		}
	}
	// Above float64's exact integers: 2^53+1 written with a fraction of zeros.
	if got := problems(t, schema, `{"n":9007199254740993.0}`); len(got) != 0 {
		t.Errorf("an integer value with .0 stays an integer: %v", got)
	}
	if got := problems(t, schema, `{"n":9007199254740993.5}`); len(got) != 1 {
		t.Errorf("a half past 2^53 is not an integer: %v", got)
	}
}

func TestExponentsAreBoundedNotExpanded(t *testing.T) {
	const schema = `{"type":"object","properties":{"n":{"type":"number","maximum":10}}}`
	got := problems(t, schema, `{"n":1e999999999}`)
	if len(got) != 1 {
		t.Fatalf("an absurd exponent must be refused without being expanded: %v", got)
	}
	if got := problems(t, schema, `{"n":1e-999999999}`); len(got) != 1 {
		t.Fatalf("an absurd negative exponent too: %v", got)
	}
	if _, err := Compile([]byte(`{"type":"object","properties":{"n":{"type":"number","maximum":1e999999999}}}`)); err == nil {
		t.Fatal("a bound with an absurd exponent must not compile")
	}
}

func TestEnumNumbersCompareByValue(t *testing.T) {
	const schema = `{"type":"object","properties":{"n":{"enum":[1,2.5,9007199254740993]}}}`
	for _, ok := range []string{`1.0`, `2.50`, `25e-1`, `9007199254740993`} {
		if got := problems(t, schema, `{"n":`+ok+`}`); len(got) != 0 {
			t.Errorf("%s is in the enum: %v", ok, got)
		}
	}
	if got := problems(t, schema, `{"n":9007199254740992}`); len(got) != 1 {
		t.Errorf("2^53 is not 2^53+1: %v", got)
	}
}

// --- duplicate keys ---

func TestDuplicateKeysAreRefused(t *testing.T) {
	_, err := Compile([]byte(`{"type":"object","properties":{"a":{"type":"string"},"a":{"type":"integer"}}}`))
	if err == nil || !strings.Contains(err.Error(), `duplicate key "a"`) || !strings.Contains(err.Error(), "$.properties") {
		t.Fatalf("schema with a repeated property: %v", err)
	}
	if _, err := Compile([]byte(`{"type":"object","type":"object"}`)); err == nil || !strings.Contains(err.Error(), `duplicate key "type"`) {
		t.Fatalf("schema with a repeated keyword: %v", err)
	}
	if _, err := Normalize([]byte(`{"type":"object","type":"object"}`)); err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Fatalf("Normalize must refuse it too: %v", err)
	}
	const schema = `{"type":"object","properties":{"o":{"type":"object"}}}`
	got := problems(t, schema, `{"o":{"x":1,"y":2,"x":3}}`)
	if len(got) != 1 || !strings.Contains(got[0], `$.o: duplicate key "x"`) {
		t.Fatalf("a result with a repeated key: %v", got)
	}
	if got := problems(t, schema, `{"o":{},"o":{}}`); len(got) != 1 || !strings.Contains(got[0], `$: duplicate key "o"`) {
		t.Fatalf("a repeated top-level key: %v", got)
	}
	// Arrays of objects get an indexed path.
	const arr = `{"type":"object","properties":{"l":{"type":"array"}}}`
	if got := problems(t, arr, `{"l":[{},{"k":1,"k":2}]}`); len(got) != 1 || !strings.Contains(got[0], `$.l[1]: duplicate key "k"`) {
		t.Fatalf("a repeated key inside an array element: %v", got)
	}
}

// --- description ---

func TestDescriptionIsBoundedAndPlain(t *testing.T) {
	ok := `{"type":"object","description":"` + strings.Repeat("ö", 500) + `"}`
	if _, err := Compile([]byte(ok)); err != nil {
		t.Fatalf("500 characters is allowed: %v", err)
	}
	long := `{"type":"object","properties":{"a":{"type":"string","description":"` + strings.Repeat("x", 501) + `"}}}`
	if _, err := Compile([]byte(long)); err == nil || !strings.Contains(err.Error(), "$.a") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("501 characters: %v", err)
	}
	for name, desc := range map[string]string{"newline": `a\nb`, "tab": `a\tb`, "nul": `a\u0000b`, "escape": `a\u001bb`, "del": `a\u007fb`, "c1": `a\u0085b`} {
		raw := `{"type":"object","description":"` + desc + `"}`
		if _, err := Compile([]byte(raw)); err == nil || !strings.Contains(err.Error(), "control character") {
			t.Errorf("%s in a description: %v", name, err)
		}
	}
}

func TestEnumNumberOutOfRangeDoesNotCompile(t *testing.T) {
	if _, err := Compile([]byte(`{"type":"object","properties":{"n":{"enum":[1e999999]}}}`)); err == nil {
		t.Fatal("an enum number nobody could ever match must be refused")
	}
}
