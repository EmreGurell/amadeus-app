package agents

import (
	"slices"
	"testing"
)

// H5.1f: the permission presets are one table in a fixed order; each is a
// pairing of the chat's approval mode and its plan mode, nothing stored of
// its own. The labels are the mode picker's (approval-mode-picker.tsx).
func TestPermissionPresetsTable(t *testing.T) {
	presets := PermissionPresets()
	var ids []string
	for _, p := range presets {
		ids = append(ids, p.ID)
		if p.Label == "" || p.Description == "" {
			t.Fatalf("%s has no label or description", p.ID)
		}
	}
	if !slices.Equal(ids, []string{"plan", "ask", "auto_risky", "full_auto"}) {
		t.Fatalf("order %v", ids)
	}
	labels := map[string]string{"ask": "Her seferinde sor", "auto_risky": "Benim için onayla", "full_auto": "Tam otomatik", "plan": "Plan"}
	for _, p := range presets {
		if p.Label != labels[p.ID] {
			t.Fatalf("%s label %q", p.ID, p.Label)
		}
		switch p.ID {
		case PermissionPresetPlan:
			if !p.Plan || p.ApprovalMode != "" {
				t.Fatalf("plan preset %+v", p)
			}
		default:
			if p.Plan || string(p.ApprovalMode) != p.ID || !ValidApprovalMode(p.ApprovalMode) {
				t.Fatalf("mode preset %+v", p)
			}
		}
	}
	// A copy: the caller cannot change the table.
	presets[0].Label = "x"
	if PermissionPresets()[0].Label != "Plan" {
		t.Fatal("the table is shared")
	}
}

func TestPermissionPresetLookup(t *testing.T) {
	for _, id := range []string{"plan", "ask", "auto_risky", "full_auto"} {
		if p, ok := PermissionPresetByID(id); !ok || p.ID != id {
			t.Fatalf("%s: %+v %v", id, p, ok)
		}
	}
	for _, id := range []string{"", "Plan", "accept_edits", "bypass"} {
		if _, ok := PermissionPresetByID(id); ok {
			t.Fatalf("%q found", id)
		}
	}
	for _, tc := range []struct {
		mode ApprovalMode
		plan bool
		want string
	}{
		{"", false, ""},
		{"", true, "plan"},
		{ApprovalModeFullAuto, true, "plan"},
		{ApprovalModeAsk, false, "ask"},
		{ApprovalModeAutoRisky, false, "auto_risky"},
		{ApprovalModeFullAuto, false, "full_auto"},
		{"weird", false, ""},
	} {
		if got := PermissionPresetFor(tc.mode, tc.plan); got != tc.want {
			t.Fatalf("%q/%v = %q, want %q", tc.mode, tc.plan, got, tc.want)
		}
	}
}
