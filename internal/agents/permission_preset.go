package agents

// PermissionPreset is one choice of the chat's single permission preset
// (H5.1f), which takes the place of the chat's approval mode picker. It stores
// nothing of its own: a preset is a pairing of the chat's recorded approval
// mode and its plan mode (the gateway's session plan mark).
//
//   - Plan: the plan lock closes and the approval mode stays what it is; once
//     a plan is approved the chat goes on in that mode.
//   - The others set the approval mode and take the chat out of plan mode.
type PermissionPreset struct {
	ID          string `json:"id"`
	Label       string `json:"label_tr"`
	Description string `json:"description_tr"`
	// ApprovalMode is the mode the preset sets; empty for Plan, which keeps
	// the chat's own.
	ApprovalMode ApprovalMode `json:"approval_mode"`
	Plan         bool         `json:"plan"`
}

// PermissionPresetPlan is the plan preset's id.
const PermissionPresetPlan = "plan"

// permissionPresets is the one table, in the order a picker lists it. The
// mode presets' labels are the mode picker's own.
var permissionPresets = []PermissionPreset{
	{ID: PermissionPresetPlan, Label: "Plan",
		Description: "Salt okunur keşif: yalnız okuma araçları ve salt okunur komutlar çalışır; model planını onayına sunar, onaylayana kadar hiçbir şey değişmez. Onay modu korunur.",
		Plan:        true},
	{ID: string(ApprovalModeAsk), Label: "Her seferinde sor",
		Description:  "Her dosya yazımı ve komut için onay kartı açılır.",
		ApprovalMode: ApprovalModeAsk},
	{ID: string(ApprovalModeAutoRisky), Label: "Benim için onayla",
		Description:  "Dosya düzenlemeleri ve riskli olmayan komutlar sormadan geçer; riskli olanlar sorulur.",
		ApprovalMode: ApprovalModeAutoRisky},
	{ID: string(ApprovalModeFullAuto), Label: "Tam otomatik",
		Description:  "Kara liste ve korunan yollar dışında her şey sormadan geçer.",
		ApprovalMode: ApprovalModeFullAuto},
}

// PermissionPresets is the table, a copy, in its fixed order.
func PermissionPresets() []PermissionPreset {
	return append([]PermissionPreset(nil), permissionPresets...)
}

// PermissionPresetByID finds a preset by its exact id.
func PermissionPresetByID(id string) (PermissionPreset, bool) {
	for _, p := range permissionPresets {
		if p.ID == id {
			return p, true
		}
	}
	return PermissionPreset{}, false
}

// PermissionPresetFor is the preset a chat is on: Plan while it is in plan
// mode, else the preset of its recorded approval mode; "" when no mode is
// recorded (the agent's own default applies) or it is not one of them.
func PermissionPresetFor(mode ApprovalMode, plan bool) string {
	if plan {
		return PermissionPresetPlan
	}
	for _, p := range permissionPresets {
		if !p.Plan && p.ApprovalMode == mode && mode != "" {
			return p.ID
		}
	}
	return ""
}
