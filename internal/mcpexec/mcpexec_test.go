package mcpexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/bridgeauth"
)

const (
	testEnvName     = "AMADEUS_MCPEXEC_TEST_VALUE"
	testRunName     = "AMADEUS_MCPEXEC_TEST_RUNNER"
	testFileName    = "AMADEUS_MCPEXEC_TEST_FILE"
	testTargetName  = "AMADEUS_MCPEXEC_TEST_TARGET"
	testPathTarget  = "AMADEUS_MCPEXEC_TEST_PATH_TARGET"
	pathOnlyCommand = "amadeus-mcpexec-path-only-test-command"
)

func TestWriteEnvFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteEnvFile(dir, map[string]string{testEnvName: "private-test-value"})
	if err != nil {
		t.Fatalf("write environment file: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat environment file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("environment file mode = %o, want 600", info.Mode().Perm())
	}
}

func TestExecShimPassesServerEnvironmentWithoutChangingParent(t *testing.T) {
	if os.Getenv(testRunName) == "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal("resolve test executable")
		}
		if err := Run([]string{"--env-file", os.Getenv(testFileName), "--", executable, "-test.run=^TestExecShimTarget$"}); err != nil {
			t.Fatal("run MCP exec shim")
		}
		t.Fatal("MCP exec shim unexpectedly returned")
	}

	parentValue, hadParentValue := os.LookupEnv(testEnvName)
	dir := t.TempDir()
	path, err := WriteEnvFile(dir, map[string]string{testEnvName: "server-only-test-value"})
	if err != nil {
		t.Fatalf("write environment file: %v", err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	cmd := exec.Command(executable, "-test.run=^TestExecShimPassesServerEnvironmentWithoutChangingParent$")
	cmd.Env = append(os.Environ(), testRunName+"=1", testFileName+"="+path, testTargetName+"=1", testEnvName+"=parent-test-value")
	if _, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("MCP exec child failed")
	}
	got, hasValue := os.LookupEnv(testEnvName)
	if hasValue != hadParentValue || got != parentValue {
		t.Fatal("MCP exec shim changed the parent environment")
	}
}

func TestExecShimResolvesCommandFromServerPATH(t *testing.T) {
	if os.Getenv(testRunName) == "1" {
		if err := Run([]string{"--env-file", os.Getenv(testFileName), "--", pathOnlyCommand, "-test.run=^TestExecShimPathTarget$"}); err != nil {
			t.Fatal("run MCP exec shim with server PATH")
		}
		t.Fatal("MCP exec shim unexpectedly returned")
	}

	serverPath := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	if err := os.Symlink(executable, filepath.Join(serverPath, pathOnlyCommand)); err != nil {
		t.Fatalf("create server-only command: %v", err)
	}
	envFile, err := WriteEnvFile(t.TempDir(), map[string]string{
		"PATH":      serverPath,
		testEnvName: "server-only-path-test-value",
	})
	if err != nil {
		t.Fatalf("write environment file: %v", err)
	}

	cmd := exec.Command(executable, "-test.run=^TestExecShimResolvesCommandFromServerPATH$")
	cmd.Env = append(os.Environ(), testRunName+"=1", testFileName+"="+envFile, testPathTarget+"=1")
	if _, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("MCP exec child could not resolve command from server PATH")
	}
}

func TestExecShimTarget(t *testing.T) {
	if os.Getenv(testTargetName) != "1" {
		return
	}
	if os.Getenv(testEnvName) != "server-only-test-value" {
		t.Fatal("server process did not receive its assigned environment")
	}
}

func TestExecShimPathTarget(t *testing.T) {
	if os.Getenv(testPathTarget) != "1" {
		return
	}
	if os.Getenv(testEnvName) != "server-only-path-test-value" {
		t.Fatal("server process did not receive its assigned environment")
	}
}

func TestTempDirAndEnvFileStayUnderBridgeDirectory(t *testing.T) {
	dir, err := TempDir()
	if err != nil {
		t.Fatalf("create bridge temp directory: %v", err)
	}
	defer os.RemoveAll(dir)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat bridge temp directory: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("bridge temp directory mode = %o, want 700", info.Mode().Perm())
	}
	path, err := WriteEnvFile(dir, map[string]string{testEnvName: "private-test-value"})
	if err != nil {
		t.Fatalf("write environment file: %v", err)
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || filepath.Dir(rel) != "." {
		t.Fatal("environment file is outside the bridge temp directory")
	}
}

func TestInheritedEnvironmentDropsTheGatewaysSecrets(t *testing.T) {
	in := []string{"PATH=/bin", bridgeauth.EnvName + "=tok", "AMADEUS_GATEWAY_TOKEN=g", "AMADEUS_NEW_API_KEY=k", "AMADEUS_SECRETS_DIR=/s", "OPENAI_API_KEY=user"}
	got := strings.Join(inheritedEnvironment(in), "|")
	if got != "PATH=/bin|AMADEUS_SECRETS_DIR=/s|OPENAI_API_KEY=user" {
		t.Fatalf("env = %s", got)
	}
}

func TestExecShimDoesNotPassTheBridgeTokenToTheServer(t *testing.T) {
	if os.Getenv(testRunName) == "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal("resolve test executable")
		}
		if err := Run([]string{"--env-file", os.Getenv(testFileName), "--", executable, "-test.run=^TestExecShimTokenTarget$"}); err != nil {
			t.Fatal("run MCP exec shim")
		}
		t.Fatal("MCP exec shim unexpectedly returned")
	}
	path, err := WriteEnvFile(t.TempDir(), map[string]string{testEnvName: "x"})
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestExecShimDoesNotPassTheBridgeTokenToTheServer$")
	cmd.Env = append(os.Environ(), testRunName+"=1", testFileName+"="+path, testTargetName+"=1", bridgeauth.EnvName+"=bridge-secret")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("MCP server saw the bridge token or failed: %s", out)
	}
}

func TestExecShimTokenTarget(t *testing.T) {
	if os.Getenv(testTargetName) != "1" {
		return
	}
	if _, ok := os.LookupEnv(bridgeauth.EnvName); ok {
		t.Fatal("server process inherited the bridge token")
	}
}
