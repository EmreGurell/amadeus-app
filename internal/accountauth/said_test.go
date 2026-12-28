package accountauth

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"amadeus/internal/providers"
)

func finished(t *testing.T, build CommandBuilder, brand string) LoginJob {
	t.Helper()
	jobs := NewJobTable(build, 10*time.Second)
	id, err := jobs.Start("a-1", brand, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ended(t, jobs, id)
}

func ended(t *testing.T, jobs *JobTable, id string) LoginJob {
	t.Helper()
	for range 500 {
		if job, _ := jobs.Get(id); job.Status != StatusRunning {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("login did not end")
	return LoginJob{}
}

func TestAFailedLoginSaysWhatTheCLISaid(t *testing.T) {
	job := finished(t, func(ctx context.Context, _, _ string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", `echo "visit https://x.test/a?state=s3"; printf '\033[31mGit is missing\033[0m' >&2; exit 1`), nil
	}, "claude")
	if job.Status != StatusError || job.ErrorMessage != "Git is missing (exit status 1)" || job.InstallCommand != "" {
		t.Fatalf("%+v", job)
	}
}

func TestAMissingCLINamesItsInstaller(t *testing.T) {
	job := finished(t, func(ctx context.Context, _, _ string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "amadeus-no-such-cli"), nil
	}, "codex")
	if job.Status != StatusError || !strings.Contains(job.InstallCommand, "chatgpt.com/codex/install") {
		t.Fatalf("%+v", job)
	}
	for _, p := range providers.List() {
		if p.Kind == providers.KindCloudCLI && (installCommand(p.ID, "windows") == "" || installCommand(p.ID, "darwin") == "") {
			t.Errorf("%s has no installer", p.ID)
		}
	}
}
