package modelcatalog

import (
	"encoding/json"
	"testing"
)

func TestCapabilitiesJSONDistinguishesUnknownAndConfirmedEmpty(t *testing.T) {
	for _, tc := range []struct {
		capabilities []string
		present      bool
		count        int
	}{
		{nil, false, 0}, {[]string{}, true, 0}, {[]string{"embedding"}, true, 1},
	} {
		data, err := json.Marshal(Model{ID: "model", Capabilities: tc.capabilities})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if json.Unmarshal(data, &body) != nil {
			t.Fatal("invalid JSON")
		}
		value, present := body["capabilities"]
		if present != tc.present || body["id"] != "model" {
			t.Fatal("capability serialization changed model fields")
		}
		if present {
			if values, ok := value.([]any); !ok || len(values) != tc.count {
				t.Fatal("capability list lost")
			}
		}
	}
}
