package accounts

import (
	"testing"

	"amadeus/internal/namescan"
)

// Which model a native turn uses decides nothing on a model or brand name
// (harness/model_names_test.go, H3.1d): NativeOnlyBrand is a kind condition
// (the preset table).
func TestNativeModelDecidesNothingOnNames(t *testing.T) {
	const (
		presetFile = "../harness/provider/openaicompat/preset/preset.go"
		lookup     = "a row is found by its own name, whatever it is: an identity check"
	)
	allowed := map[string]map[string]string{
		"accounts.go": {
			`NativeModel: call strings.EqualFold(a.Brand)`: "the agent is of this account's brand: an identity check, no name in it",
		},
		presetFile: {
			// The lookup itself: the asked brand against each row's name.
			`Named: call strings.EqualFold(p.Name)`: lookup,
			`Named: call strings.EqualFold(name)`:   lookup,
		},
	}

	// NativeModel and every same-package helper it calls (NativeOnlyBrand is its
	// only one): a name branch added to the helper decides the model as much as
	// one in NativeModel.
	findings, err := namescan.File("accounts.go", false, "NativeModel", "NativeOnlyBrand")
	if err != nil {
		t.Fatal(err)
	}
	found := namescan.Found{}
	found.Add("accounts.go", findings)

	// NativeOnlyBrand asks the preset table. The lookup itself (Named) must not
	// carry a name either: the names live in the table's data rows, which the
	// literal scan is not meant to read (a row is a fact, not a condition).
	// Here the brand is called name and the row's p.Name: read them as a
	// brand, so a name == "<brand>" or p.Name == "<brand>" branch is found.
	named, err := namescan.FileHolding(presetFile, false, []string{"name", "p.Name"}, "Named")
	if err != nil {
		t.Fatal(err)
	}
	found.Add(presetFile, named)

	namescan.Check(t, found, allowed, "modelcaps")
}
