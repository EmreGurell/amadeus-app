package accountauth

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shell(script string) installerBuilder {
	return func(ctx context.Context, _ string) *exec.Cmd { return exec.CommandContext(ctx, "sh", "-c", script) }
}

func TestTheLoginFollowsTheInstallation(t *testing.T) {
	made := filepath.Join(t.TempDir(), "installed")
	jobs := NewJobTable(func(ctx context.Context, _, _ string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", `test -f "$0" && echo https://x.test/login`, made), nil
	}, 10*time.Second)
	jobs.installer = func(ctx context.Context, line string) *exec.Cmd {
		if !strings.Contains(line, "chatgpt.com/codex/install") {
			t.Errorf("ran %q", line)
		}
		return exec.CommandContext(ctx, "sh", "-c", `sleep 0.2; touch "$0"`, made)
	}
	id, err := jobs.StartInstall("a-1", "codex", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if job, _ := jobs.Get(id); !job.Installing || job.Status != StatusRunning {
		t.Fatalf("%+v", job)
	}
	if job := ended(t, jobs, id); job.Status != StatusDone || job.Installing || job.AuthURL == "" {
		t.Fatalf("%+v", job)
	}
}

func TestAFailedInstallationSaysWhyAndNeverLogsIn(t *testing.T) {
	jobs := NewJobTable(func(context.Context, string, string) (*exec.Cmd, error) {
		t.Error("the login was started")
		return nil, os.ErrInvalid
	}, 10*time.Second)
	jobs.installer = shell("echo no network >&2; exit 3")
	id, _ := jobs.StartInstall("a-1", "claude", t.TempDir())
	job := ended(t, jobs, id)
	if job.Status != StatusError || job.ErrorMessage != "no network (exit status 3)" || job.InstallCommand == "" || job.Installing {
		t.Fatalf("%+v", job)
	}
}

func TestAnInstallationCanBeCancelled(t *testing.T) {
	jobs := NewJobTable(func(context.Context, string, string) (*exec.Cmd, error) {
		t.Error("the login was started")
		return nil, os.ErrInvalid
	}, 10*time.Second)
	jobs.installer = shell("exec sleep 5")
	id, _ := jobs.StartInstall("a-1", "claude", t.TempDir())
	if err := jobs.Cancel(id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if job, _ := jobs.Get(id); job.Status != StatusCancelled || job.Installing {
		t.Fatalf("%+v", job)
	}
}

func TestAnOldClaudeIsOfferedTheInstaller(t *testing.T) {
	for version, old := range map[string]bool{"1.0.128": true, "2.0.90": true, "2.1.40": true, "2.1.41": false, "2.2.0": false, "3.0.0": false} {
		bin := t.TempDir()
		script := "#!/bin/sh\n[ \"$1\" = --version ] && echo '" + version + " (Claude Code)'\nexit 0\n"
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		job := finished(t, RealCommand, "claude")
		if job.Outdated != old || (job.InstallCommand != "") != old || (job.Status == StatusError) != old {
			t.Errorf("%s: %+v", version, job)
		}
	}
}
