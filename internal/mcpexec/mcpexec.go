// Package mcpexec provides the gateway's private stdio MCP command shim.
package mcpexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"amadeus/internal/envfilter"
	"amadeus/internal/gwtemp"
)

const shimCommand = "mcp-exec"

// ShimArgs builds the hidden gateway subcommand arguments for one MCP server.
func ShimArgs(envFile, command string, args []string) []string {
	out := []string{shimCommand, "--env-file", envFile, "--", command}
	return append(out, args...)
}

// WriteEnvFile writes one MCP server's environment to a private file in dir.
func WriteEnvFile(dir string, values map[string]string) (string, error) {
	for name, value := range values {
		if !validEnvName(name) || strings.ContainsRune(value, '\x00') || !utf8.ValidString(value) {
			return "", errors.New("mcpexec: invalid environment entry")
		}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("mcpexec: encode environment file: %w", err)
	}
	file, err := os.CreateTemp(dir, "mcp-env-*.json")
	if err != nil {
		return "", fmt.Errorf("mcpexec: create environment file: %w", err)
	}
	path := file.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		cleanup()
		return "", fmt.Errorf("mcpexec: protect environment file: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		cleanup()
		return "", fmt.Errorf("mcpexec: write environment file: %w", err)
	}
	if err := file.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("mcpexec: close environment file: %w", err)
	}
	return path, nil
}

// Run loads one environment file and replaces this process with the server.
func Run(args []string) error {
	envFile, commandArgs, err := parseArgs(args)
	if err != nil {
		return err
	}
	values, err := readEnvFile(envFile)
	if err != nil {
		return err
	}
	env := mergedEnvironment(inheritedEnvironment(os.Environ()), values)
	command, err := lookPathInEnv(commandArgs[0], env)
	if err != nil {
		return fmt.Errorf("mcpexec: locate MCP command: %w", err)
	}
	if err := replaceProcess(command, commandArgs, env); err != nil {
		return fmt.Errorf("mcpexec: execute MCP command: %w", err)
	}
	return nil
}

func lookPathInEnv(file string, env []string) (string, error) {
	if filepath.IsAbs(file) || strings.ContainsRune(file, os.PathSeparator) {
		return exec.LookPath(file)
	}

	pathValue := ""
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if ok && (name == "PATH" || runtime.GOOS == "windows" && strings.EqualFold(name, "PATH")) {
			pathValue = value
			break
		}
	}
	for _, dir := range filepath.SplitList(pathValue) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, file)
		if !filepath.IsAbs(candidate) && !strings.ContainsRune(candidate, os.PathSeparator) {
			candidate = "." + string(os.PathSeparator) + candidate
		}
		resolved, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		if !filepath.IsAbs(resolved) {
			return "", &exec.Error{Name: file, Err: exec.ErrDot}
		}
		return resolved, nil
	}
	return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
}

func parseArgs(args []string) (string, []string, error) {
	if len(args) < 4 || args[0] != "--env-file" || args[1] == "" || args[2] != "--" || args[3] == "" {
		return "", nil, errors.New("mcpexec: usage: mcp-exec --env-file <path> -- <command> [args...]")
	}
	return args[1], args[3:], nil
}

func readEnvFile(path string) (map[string]string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("mcpexec: inspect environment file: %w", err)
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		return nil, errors.New("mcpexec: environment file must be a regular 0600 file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("mcpexec: read environment file: %w", err)
	}
	values := map[string]string{}
	if err := json.Unmarshal(data, &values); err != nil {
		return nil, fmt.Errorf("mcpexec: decode environment file: %w", err)
	}
	for name, value := range values {
		if !validEnvName(name) || strings.ContainsRune(value, '\x00') || !utf8.ValidString(value) {
			return nil, errors.New("mcpexec: invalid environment entry")
		}
	}
	return values, nil
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_' || (i > 0 && r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// inheritedEnvironment is what the server may take over from this process:
// everything except the gateway's own secrets (envfilter.IsSecretName), which
// include the bridge token Codex holds for itself. Values the server was
// explicitly assigned (the env file) are added afterwards and are not filtered.
func inheritedEnvironment(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !envfilter.IsSecretName(name) {
			out = append(out, entry)
		}
	}
	return out
}

func mergedEnvironment(base []string, additions map[string]string) []string {
	values := make(map[string]string, len(base)+len(additions))
	for _, entry := range base {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			values[name] = value
		}
	}
	for name, value := range additions {
		values[name] = value
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	env := make([]string, 0, len(names))
	for _, name := range names {
		env = append(env, name+"="+values[name])
	}
	return env
}

// TempDir creates a private bridge-owned directory for one turn's env files.
func TempDir() (string, error) {
	parent, err := gwtemp.Dir()
	if err != nil {
		return "", fmt.Errorf("mcpexec: create bridge temp directory: %w", err)
	}
	dir, err := os.MkdirTemp(parent, "amadeus-codex-mcp-*")
	if err != nil {
		return "", fmt.Errorf("mcpexec: create bridge temp directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("mcpexec: protect bridge temp directory: %w", err)
	}
	return filepath.Clean(dir), nil
}
