package modelcatalog

import (
	"testing"

	"amadeus/internal/namescan"
)

// The live capability sources and the image input answers the native engine
// asks decide nothing on a model, brand or adapter name: the facts are
// modelcaps' table (harness/model_names_test.go, H3.1d), and which adapter has
// which live source is the registry's. How a brand's model list is read
// (catalog.go) is not read here: it is the provider's own way to list.
func TestCapabilitySourcesDecideNothingOnNames(t *testing.T) {
	// Which lists state image input is listers' (catalog.go), next to how
	// each is read; no brand literal is left here.
	allowed := map[string]map[string]string{
		"image_input.go": {
			`ImageInput: call strings.TrimSpace(model)`: "no model named: nothing to look up",
			`ImageInput: compare model`:                 "no model named, or the provider list's own entry for it: equality, no name in it",
		},
	}

	found := namescan.Found{}
	for _, path := range []string{"capability_source.go", "image_input.go"} {
		findings, err := namescan.File(path, false)
		if err != nil {
			t.Fatal(err)
		}
		found.Add(path, findings)
	}
	namescan.Check(t, found, allowed, "modelcaps")
}
