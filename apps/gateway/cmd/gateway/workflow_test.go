package main

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"amadeus/internal/harness/workflow"
)

// The test binary runs the real main() for the workflow-run sub-command.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == workflow.Command {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestWorkflowSwitch(t *testing.T) {
	env := func(v string) func(string) string {
		return func(name string) string {
			if name == workflowEnv {
				return v
			}
			return ""
		}
	}
	if workflowEnabled(false, env("")) || !workflowEnabled(true, env("")) || !workflowEnabled(false, env("1")) {
		t.Fatal("anahtar yanlış")
	}
}

// H7.4a: the sub-command runs before anything of the gateway is loaded, with an
// empty environment, and does nothing when nobody sends it a script.
func TestWorkflowRunSubcommand(t *testing.T) {
	run := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{workflow.Command}, args...)...)
		cmd.Env = []string{}
		cmd.Dir = t.TempDir()
		var stderr strings.Builder
		cmd.Stderr = &stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(in, stdin)
		var first []byte
		if strings.Contains(stdin, `"t":"run"`) {
			buf := make([]byte, 4096)
			n, _ := out.Read(buf)
			first = buf[:n]
		}
		_ = in.Close()
		rest, _ := io.ReadAll(out)
		if err := cmd.Wait(); err != nil {
			t.Fatalf("%v: %s", err, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("günlük yazıldı: %s", stderr.String())
		}
		return string(first) + string(rest)
	}
	if out := run(""); out != "" {
		t.Fatalf("girdisiz: %q", out)
	}
	if out := run(`{"t":"run","script":"return 1"}`+"\n", "fazladan"); out != "" {
		t.Fatalf("argümanla: %q", out)
	}
	if out := run("merhaba\n"); out != "" {
		t.Fatalf("bozuk girdi: %q", out)
	}
	out := run(`{"t":"run","script":"return typeof process + typeof require","tools":[]}` + "\n")
	if !strings.Contains(out, `"result":"undefinedundefined"`) {
		t.Fatalf("koşu: %q", out)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	cmd := exec.Command(os.Args[0], workflow.Command)
	cmd.Env, cmd.Stdin = []string{}, null
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("aygıttan: %v %q", err, out)
	}
}
