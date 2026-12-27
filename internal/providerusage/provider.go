// Package providerusage obtains limits through authenticated CLI processes only.
package providerusage

import (
	"encoding/json"
	"math"
	"strconv"
	"time"
)

type Window struct {
	Kind          string     `json:"kind"`
	PercentUsed   float64    `json:"percent_used"`
	ResetsAt      *time.Time `json:"resets_at"`
	WindowMinutes int        `json:"window_minutes,omitempty"`
	Label         string     `json:"label,omitempty"`
}
type Quota struct {
	ProviderQuotaKnown bool       `json:"provider_quota_known"`
	Windows            []Window   `json:"windows"`
	QuotaState         string     `json:"quota_state"`
	QuotaUpdatedAt     *time.Time `json:"quota_updated_at"`
	Stale              bool       `json:"stale"`
	QuotaMessage       string     `json:"quota_message,omitempty"`
}

func emptyQuota(state string) Quota {
	return Quota{Windows: []Window{}, QuotaState: state, Stale: state != "unsupported"}
}
func resetTime(raw json.RawMessage) *time.Time {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = string(raw)
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && n > 0 && n < 1e15 {
		if n > 1e10 {
			n /= 1000
		}
		t := time.Unix(int64(n), int64((n-math.Trunc(n))*1e9)).UTC()
		return &t
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		t = t.UTC()
		return &t
	}
	return nil
}

func claudeWindows(data json.RawMessage, live bool) []Window {
	// Decode each window on its own: rate_limits also carries non-object
	// siblings (limits, model_scoped lists, member_dashboard_available bool)
	// and an experimental API may add more, which must not void the windows.
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return nil
	}
	out := []Window{}
	for _, key := range []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet"} {
		var raw struct {
			Utilization *float64        `json:"utilization"`
			ResetsAt    json.RawMessage `json:"resets_at"`
			LiveReset   json.RawMessage `json:"resetsAt"`
		}
		if field, ok := fields[key]; !ok || json.Unmarshal(field, &raw) != nil || raw.Utilization == nil {
			continue
		}
		percent := *raw.Utilization
		reset := raw.ResetsAt
		if live {
			percent *= 100
			reset = raw.LiveReset
		}
		if math.IsNaN(percent) || math.IsInf(percent, 0) {
			continue
		}
		kind, label, minutes := "weekly", "", 10080
		switch key {
		case "five_hour":
			kind, minutes = "five_hour", 300
		case "seven_day_opus":
			kind, label = "weekly_model", "Opus"
		case "seven_day_sonnet":
			kind, label = "weekly_model", "Sonnet"
		}
		out = append(out, Window{Kind: kind, Label: label, WindowMinutes: minutes, PercentUsed: math.Max(0, math.Min(100, percent)), ResetsAt: resetTime(reset)})
	}
	return out
}
func codexWindows(data json.RawMessage) []Window {
	var raw struct {
		Primary   *codexWindow `json:"primary"`
		Secondary *codexWindow `json:"secondary"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	out := []Window{}
	for i, w := range []*codexWindow{raw.Primary, raw.Secondary} {
		if w == nil || w.UsedPercent == nil {
			continue
		}
		kind := "primary"
		if i == 1 {
			kind = "secondary"
		}
		out = append(out, Window{Kind: kind, PercentUsed: math.Max(0, math.Min(100, *w.UsedPercent)), ResetsAt: resetTime(w.ResetsAt), WindowMinutes: w.Minutes})
	}
	return out
}

type codexWindow struct {
	UsedPercent *float64        `json:"usedPercent"`
	Minutes     int             `json:"windowDurationMins"`
	ResetsAt    json.RawMessage `json:"resetsAt"`
}
