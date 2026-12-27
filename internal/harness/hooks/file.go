// Package hooks runs the user's own commands before (H8.1a) and after (H8.1b) a
// tool call. A hook before a call can only narrow what it may do: it blocks, or
// it has no say. A hook after it can only tell the model something more.
//
// The definitions are one user-level file, hooks.json, next to rules.json in
// the harness state directory, in a subset of Claude Code's shape. Nothing is
// read from a repository or from another tool's settings.
package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// FileName is the hook file's name in the harness state directory.
const FileName = "hooks.json"

// The events that run.
const (
	EventPreToolUse  = "PreToolUse"
	EventPostToolUse = "PostToolUse"
	// EventStop (H8.1d) runs when a main chat turn ends; it takes no matcher.
	EventStop = "Stop"
)

const (
	maxFileSize    = 1 << 20
	defaultTimeout = 30 * time.Second
	postTimeout    = time.Minute
	stopTimeout    = 2 * time.Minute
	maxTimeout     = 10 * time.Minute
)

// Hook is one loaded command.
type Hook struct {
	Name    string
	Event   string
	Matcher string // as written
	Command string
	Timeout time.Duration
	// BlockOnFailure blocks the call when the hook cannot give an answer. Never
	// set after a call: there is nothing left to block.
	BlockOnFailure bool

	re *regexp.Regexp // nil: every tool
}

func (h Hook) matches(tool string) bool { return h.re == nil || h.re.MatchString(tool) }

// File is what Read found: the hooks that load, the entries that do not (with
// why) and the event names this build does not run, sorted.
type File struct {
	Hooks       []Hook
	Invalid     []string
	Unsupported []string
}

var (
	errNotRegular = errors.New("normal dosya değil")
	errTooLarge   = fmt.Errorf("%d bayttan büyük", maxFileSize)
)

// Read reads and checks the hook file at path without running anything. A
// missing file is fs.ErrNotExist. The error never carries the path.
func Read(path string) (File, error) {
	data, err := readFile(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return File{}, err
	}
	return parse(data)
}

// readFile refuses what could block a read (a FIFO, a device) or is too large.
func readFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err == nil && len(data) > maxFileSize {
		err = errTooLarge
	}
	return data, err
}

func parse(data []byte) (File, error) {
	var top struct {
		Hooks map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return File{}, fmt.Errorf("JSON okunamadı: %v", err)
	}
	var out File
	for event := range top.Hooks {
		if event != EventPreToolUse && event != EventPostToolUse && event != EventStop {
			out.Unsupported = append(out.Unsupported, event)
		}
	}
	slices.Sort(out.Unsupported)
	for _, event := range []string{EventPreToolUse, EventPostToolUse, EventStop} {
		if raw, ok := top.Hooks[event]; ok {
			parseEvent(&out, event, raw)
		}
	}
	return out, nil
}

// parseEvent adds one event's groups to out.
func parseEvent(out *File, event string, raw json.RawMessage) {
	var groups []json.RawMessage
	if err := json.Unmarshal(raw, &groups); err != nil {
		out.Invalid = append(out.Invalid, event+" bir dizi değil")
		return
	}
	seq := 0 // counts every hook of the event, loaded or not
	for i, rawGroup := range groups {
		var group struct {
			Matcher string            `json:"matcher"`
			Hooks   []json.RawMessage `json:"hooks"`
		}
		var err error
		if event == EventStop {
			// The matcher is not even read.
			var stop struct {
				Hooks []json.RawMessage `json:"hooks"`
			}
			err = json.Unmarshal(rawGroup, &stop)
			group.Hooks = stop.Hooks
		} else {
			err = json.Unmarshal(rawGroup, &group)
		}
		if err != nil {
			out.Invalid = append(out.Invalid, fmt.Sprintf("%s grubu %d: biçim geçersiz", event, i+1))
			continue
		}
		re, err := compileMatcher(group.Matcher)
		for _, rawHook := range group.Hooks {
			seq++
			label := fmt.Sprintf("%s#%d", event, seq)
			h, why := parseHook(rawHook, event, label)
			if why == "" && err != nil {
				why = fmt.Sprintf("matcher derlenemedi: %v", err)
			}
			if why != "" {
				out.Invalid = append(out.Invalid, fmt.Sprintf("%q yüklenmedi: %s", h.Name, why))
				continue
			}
			h.Matcher, h.re = group.Matcher, re
			out.Hooks = append(out.Hooks, h)
		}
	}
}

// compileMatcher anchors the expression to the whole tool name.
func compileMatcher(m string) (*regexp.Regexp, error) {
	if m == "" || m == "*" {
		return nil, nil
	}
	// Checked bare first: "a)|(b" is only valid inside the anchors.
	if _, err := regexp.Compile(m); err != nil {
		return nil, err
	}
	return regexp.Compile("^(?:" + m + ")$")
}

// maxName is the longest hook name kept.
const maxName = 60

func parseHook(raw json.RawMessage, event, label string) (Hook, string) {
	h := Hook{Name: label, Event: event, Timeout: defaultTimeout}
	switch event {
	case EventPostToolUse:
		h.Timeout = postTimeout
	case EventStop:
		h.Timeout = stopTimeout
	}
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		return h, "biçim geçersiz"
	}
	if name, _ := in["name"].(string); strings.TrimSpace(name) != "" {
		// Cut: the name is shown in the chat and to the model.
		if r := []rune(strings.TrimSpace(name)); len(r) > maxName {
			name = string(r[:maxName])
		}
		h.Name = strings.TrimSpace(name)
	}
	if kind, _ := in["type"].(string); kind != "command" {
		return h, `type "command" olmalı`
	}
	if h.Command, _ = in["command"].(string); strings.TrimSpace(h.Command) == "" {
		return h, "command boş"
	}
	if v, ok := in["timeout"]; ok && v != nil {
		seconds, ok := v.(float64)
		if !ok {
			return h, "timeout saniye olarak bir sayı olmalı"
		}
		switch {
		case seconds >= maxTimeout.Seconds():
			h.Timeout = maxTimeout
		case seconds > 0:
			h.Timeout = time.Duration(seconds * float64(time.Second))
		}
	}
	h.BlockOnFailure = event == EventPreToolUse && in["onFailure"] == "block"
	return h, ""
}
