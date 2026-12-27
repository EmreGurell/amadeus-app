package agyacp

import "strings"

// Session is the part of session/new's and session/resume's answer used here.
type Session struct {
	SessionID string `json:"sessionId"`
	Models    struct {
		AvailableModels []struct {
			ModelID string `json:"modelId"`
			Name    string `json:"name"`
		} `json:"availableModels"`
	} `json:"models"`
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// ConfigOption is one of the session's settings ("model", "thought_level").
type ConfigOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

func (s Session) option(id string) (ConfigOption, bool) {
	for _, o := range s.ConfigOptions {
		if o.ID == id {
			return o, true
		}
	}
	return ConfigOption{}, false
}

// Efforts are the thinking levels Amadeus passes on, lowest first.
var Efforts = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// Model is one model of the account.
type Model struct {
	ID, Label     string
	Efforts       []string
	DefaultEffort string
}

// ModelList is the session's model families with the levels each has. The
// models list names every pair as "<family>-<level>"; a family without such an
// entry has no level to choose.
func (s Session) ModelList() []Model {
	option, ok := s.option("model")
	if !ok {
		return nil
	}
	pairs := map[string]bool{}
	for _, m := range s.Models.AvailableModels {
		pairs[m.ModelID] = true
	}
	level, _ := s.option("thought_level")
	var out []Model
	for _, o := range option.Options {
		if o.Value == "" {
			continue
		}
		m := Model{ID: o.Value, Label: strings.TrimSpace(o.Name)}
		if m.Label == "" {
			m.Label = o.Value
		}
		for _, effort := range Efforts {
			if pairs[o.Value+"-"+effort] {
				m.Efforts = append(m.Efforts, effort)
				if o.Value == option.CurrentValue && level.CurrentValue == effort {
					m.DefaultEffort = effort
				}
			}
		}
		out = append(out, m)
	}
	return out
}
