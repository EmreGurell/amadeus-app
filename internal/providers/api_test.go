package providers

import (
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/provider/openaicompat/preset"
)

// The api rows are the gateway's presets, written down where the backend and
// the desktop can read them without a gateway: the same brands, the same
// default address, the same answer to "does it need a key" (H3.1c).
func TestAPIRowsAreThePresetTable(t *testing.T) {
	rows := map[string]Provider{}
	for _, p := range List() {
		if p.Kind == KindAPI {
			rows[p.ID] = p
		}
	}
	for _, want := range preset.All() {
		row, ok := rows[want.Name]
		if !ok {
			t.Errorf("preset %s has no catalog row of kind api", want.Name)
			continue
		}
		delete(rows, want.Name)
		if row.BaseURL != want.BaseURL || row.KeyRequired != want.KeyRequired {
			t.Errorf("%s: catalog says %q, key %v; preset says %q, key %v",
				want.Name, row.BaseURL, row.KeyRequired, want.BaseURL, want.KeyRequired)
		}
		if RequiresLogin(row.ID) || !accounts.NativeOnlyBrand(row.ID) || row.Label == "" || row.LogoID == "" {
			t.Errorf("%s: %+v", row.ID, row)
		}
		if row.OnDevice && row.KeyRequired {
			t.Errorf("%s: a server on this machine that needs a key", row.ID)
		}
	}
	for id := range rows {
		t.Errorf("catalog row %s of kind api has no preset", id)
	}
	for _, p := range List() {
		if p.Kind != KindAPI && (p.BaseURL != "" || p.KeyRequired || p.OnDevice || accounts.NativeOnlyBrand(p.ID)) {
			t.Errorf("%s is not of kind api: %+v", p.ID, p)
		}
	}
}
