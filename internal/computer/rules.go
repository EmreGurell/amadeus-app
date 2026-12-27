package computer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// What the person allowed: the bots that may use the computer at all (none at
// first) and the apps with a standing answer. One file in the managed
// directory, which no tool and no command of a bot reaches; one that cannot be
// read closes everything.

const (
	rulesFile = "rules.json"
	maxRules  = 500
)

// Level is what a bot may do with an app.
type Level string

const (
	Ask     Level = "" // the person is asked, chat by chat
	View    Level = "view"
	Control Level = "control"
	Blocked Level = "blocked"
)

func (l Level) covers(want Level) bool { return l == want || (l == Control && want == View) }

type AppRule struct {
	Bundle string `json:"bundle"`
	Name   string `json:"name"`
	Level  Level  `json:"level"`
}

type Rules struct {
	Apps   []AppRule `json:"apps"`
	Agents []string  `json:"agents"`
}

func (r Rules) level(bundle string) Level {
	for _, a := range r.Apps {
		if strings.EqualFold(a.Bundle, bundle) {
			return a.Level
		}
	}
	return Ask
}

type ruleStore struct {
	dir string
	mu  sync.Mutex
}

// get reads the file each time: it is small, and asked once a step.
func (s *ruleStore) get() (Rules, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read()
}

func (s *ruleStore) read() (Rules, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, rulesFile))
	if errors.Is(err, os.ErrNotExist) {
		return Rules{Apps: []AppRule{}, Agents: []string{}}, nil
	}
	var r Rules
	if err != nil || json.Unmarshal(raw, &r) != nil || r.Apps == nil || r.Agents == nil { // both are always written
		return Rules{}, ErrRules
	}
	for _, a := range r.Apps {
		if a.Bundle == "" || (a.Level != View && a.Level != Control && a.Level != Blocked) {
			return Rules{}, ErrRules
		}
	}
	return r, nil
}

func (s *ruleStore) change(fn func(*Rules) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(&r); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, "."+rulesFile+"-") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.dir, rulesFile))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func (r *Rules) setApp(a AppRule) error {
	r.Apps = slices.DeleteFunc(r.Apps, func(o AppRule) bool { return strings.EqualFold(o.Bundle, a.Bundle) })
	if a.Level == Ask {
		return nil
	}
	if len(r.Apps) >= maxRules {
		return ErrRulesFull
	}
	r.Apps = append(r.Apps, a)
	slices.SortFunc(r.Apps, func(x, y AppRule) int { return strings.Compare(fold(x.Name), fold(y.Name)) })
	return nil
}

func (r *Rules) setAgent(agent string, on bool) error {
	r.Agents = slices.DeleteFunc(r.Agents, func(o string) bool { return o == agent })
	if !on {
		return nil
	}
	if len(r.Agents) >= maxRules {
		return ErrRulesFull
	}
	r.Agents = append(r.Agents, agent)
	return nil
}
