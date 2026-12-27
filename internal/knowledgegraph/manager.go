// Package knowledgegraph owns the lifecycle of a Graphify index bound to one
// task workspace. The graph is derived state: source files stay authoritative.
package knowledgegraph

import (
	"amadeus/internal/envfilter"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultTimeout = 5 * time.Minute
	queryTimeout   = 30 * time.Second
	graphRelative  = "graphify-out/graph.json"
	freshRelative  = "graphify-out/amadeus-freshness.json"
)

type commandRunner func(context.Context, string, string, ...string) ([]byte, error)

// Manager creates and incrementally refreshes Graphify's code-only index.
// Command must be an administrator-owned absolute executable path; prompts and
// agents never choose it.
type Manager struct {
	Command string
	Timeout time.Duration
	run     commandRunner
	now     func() time.Time
}

// Freshness records what source state the derived graph last observed.
type Freshness struct {
	Schema    string    `json:"schema"`
	Version   int       `json:"version"`
	IndexedAt time.Time `json:"indexed_at"`
	Mode      string    `json:"mode"`
	GitHead   string    `json:"git_head,omitempty"`
	Dirty     bool      `json:"dirty"`
	GraphPath string    `json:"graph_path"`
}

// Query describes a bounded, read-only traversal. Workdir and graph path are
// deliberately absent: the caller binds both to the active session.
type Query struct {
	Question string
	Contexts []string
	Budget   int
	DFS      bool
}

func New(command string) (*Manager, error) {
	command = strings.TrimSpace(command)
	if command == "" || !filepath.IsAbs(command) {
		return nil, fmt.Errorf("knowledgegraph: graphify command must be an absolute path")
	}
	return &Manager{Command: command, Timeout: defaultTimeout, run: runCommand, now: time.Now}, nil
}

// Refresh builds the first code-only graph or performs Graphify's modelsiz
// incremental update when a graph already exists.
func (m *Manager) Refresh(ctx context.Context, workDir string) (Freshness, error) {
	root, err := workspaceRoot(workDir)
	if err != nil {
		return Freshness{}, err
	}
	timeout := m.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	mode := "incremental"
	args := []string{"update", root, "--no-cluster"}
	if _, statErr := os.Stat(filepath.Join(root, graphRelative)); os.IsNotExist(statErr) {
		mode = "initial"
		args = []string{"extract", root, "--code-only", "--no-cluster"}
	} else if statErr != nil {
		return Freshness{}, fmt.Errorf("knowledgegraph: graph state: %w", statErr)
	}

	runner := m.run
	if runner == nil {
		runner = runCommand
	}
	out, err := runner(runCtx, root, m.Command, args...)
	if err != nil {
		if runCtx.Err() != nil {
			return Freshness{}, fmt.Errorf("knowledgegraph: %s refresh timed out: %w", mode, runCtx.Err())
		}
		return Freshness{}, fmt.Errorf("knowledgegraph: %s refresh failed: %w: %s", mode, err, strings.TrimSpace(string(out)))
	}
	if _, err = os.Stat(filepath.Join(root, graphRelative)); err != nil {
		return Freshness{}, fmt.Errorf("knowledgegraph: refresh produced no graph: %w", err)
	}

	fresh := Freshness{
		Schema: "amadeus/graphify-freshness", Version: 1,
		IndexedAt: m.clock().UTC(), Mode: mode, GraphPath: graphRelative,
	}
	fresh.GitHead, fresh.Dirty = gitState(ctx, root)
	if err = writeFreshness(root, fresh); err != nil {
		return Freshness{}, err
	}
	return fresh, nil
}

// Query searches only workDir's graph. Agents cannot override --graph or pass
// Graphify's broader project_path selector through this boundary.
func (m *Manager) Query(ctx context.Context, workDir string, query Query) (string, error) {
	root, err := workspaceRoot(workDir)
	if err != nil {
		return "", err
	}
	question := strings.TrimSpace(query.Question)
	if question == "" {
		return "", fmt.Errorf("knowledgegraph: question is required")
	}
	if query.Budget == 0 {
		query.Budget = 800
	}
	if query.Budget < 100 || query.Budget > 4000 {
		return "", fmt.Errorf("knowledgegraph: budget must be between 100 and 4000")
	}
	graphPath := filepath.Join(root, graphRelative)
	if _, err = os.Stat(graphPath); err != nil {
		return "", fmt.Errorf("knowledgegraph: graph is unavailable: %w", err)
	}
	args := []string{"query", question, "--graph", graphPath, "--budget", fmt.Sprintf("%d", query.Budget)}
	if query.DFS {
		args = append(args, "--dfs")
	}
	for _, value := range query.Contexts {
		value = strings.TrimSpace(value)
		if value != "" {
			args = append(args, "--context", value)
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	runner := m.run
	if runner == nil {
		runner = runCommand
	}
	out, err := runner(runCtx, root, m.Command, args...)
	if err != nil {
		if runCtx.Err() != nil {
			return "", fmt.Errorf("knowledgegraph: query timed out: %w", runCtx.Err())
		}
		return "", fmt.Errorf("knowledgegraph: query failed: %w: %s", err, truncate(string(out), 4096))
	}
	return string(out), nil
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func workspaceRoot(workDir string) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "", fmt.Errorf("knowledgegraph: workdir is required")
	}
	root, err := filepath.Abs(workDir)
	if err != nil {
		return "", fmt.Errorf("knowledgegraph: resolve workdir: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("knowledgegraph: resolve workdir symlinks: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("knowledgegraph: workdir is not a directory: %s", root)
	}
	return root, nil
}

func writeFreshness(root string, fresh Freshness) error {
	data, err := json.MarshalIndent(fresh, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(root, freshRelative)
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("knowledgegraph: create output dir: %w", err)
	}
	tmp := path + ".new"
	if err = os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("knowledgegraph: write freshness: %w", err)
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("knowledgegraph: publish freshness: %w", err)
	}
	return nil
}

func gitState(ctx context.Context, root string) (string, bool) {
	head, err := runCommand(ctx, root, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", false
	}
	status, err := runCommand(ctx, root, "git", "status", "--porcelain", "--untracked-files=all")
	return strings.TrimSpace(string(head)), err == nil && len(bytes.TrimSpace(status)) > 0
}

func runCommand(ctx context.Context, dir, command string, args ...string) ([]byte, error) {
	cmd := envfilter.CommandContext(ctx, command, args...)
	cmd.Dir = dir
	cmd.Env = append(envfilter.HelperEnviron(), "GRAPHIFY_QUERY_LOG_DISABLE=1")
	return cmd.CombinedOutput()
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "..."
}
