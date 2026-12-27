package envfilter

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func names(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		out = append(out, strings.SplitN(e, "=", 2)[0])
	}
	sort.Strings(out)
	return out
}

func TestBaseKeepsTheCLIAllowlistByteForByte(t *testing.T) {
	// cliexec builds its child environment from this list; changing it changes
	// what claude/codex processes see, so the content and order are pinned.
	want := []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TEMP", "TZ", "LANG", "LC_ALL", "LC_CTYPE", "TERM"}
	if !reflect.DeepEqual(BaseNames(), want) {
		t.Fatalf("BaseNames() = %v, want %v", BaseNames(), want)
	}
	got := BaseNames()
	got[0] = "MUTATED"
	if BaseNames()[0] != "PATH" {
		t.Fatal("BaseNames must return a copy")
	}
}

func TestIsSecretName(t *testing.T) {
	secret := []string{
		"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TASKS_TOKEN", "AMADEUS_CENTER_TOKEN", "AMADEUS_TOKEN",
		"AMADEUS_REVIEWER_TOKEN", "AMADEUS_BACKEND_TOKEN", "AMADEUS_FOO_SECRET", "AMADEUS_X_PASSWORD",
		"AMADEUS_APNS_KEY_PATH", "AMADEUS_LOCAL_OWNER_KEY_PATH", "AMADEUS_OAUTH_GITHUB_CLIENT_SECRET",
	}
	for _, n := range secret {
		if !IsSecretName(n) {
			t.Errorf("IsSecretName(%q) = false, want true", n)
		}
	}
	plain := []string{
		"PATH", "HOME", "OPENAI_API_KEY", "GITHUB_TOKEN", "AMADEUS_SESSION_ID", "AMADEUS_HOME",
		"AMADEUS_SECRETS_DIR", "AMADEUS_GATEWAY_URL", "AMADEUS_APNS_TEAM_ID",
	}
	for _, n := range plain {
		if IsSecretName(n) {
			t.Errorf("IsSecretName(%q) = true, want false", n)
		}
	}
}

var fakeEnv = []string{
	"PATH=/usr/bin", "HOME=/home/x", "OPENAI_API_KEY=fake-openai", "GITHUB_TOKEN=fake-gh",
	"AMADEUS_GATEWAY_TOKEN=fake-g", "AMADEUS_TASKS_TOKEN=fake-t", "AMADEUS_FOO_SECRET=fake-s",
	"AMADEUS_APNS_KEY_PATH=/fake/key.p8", "AMADEUS_APNS_TEAM_ID=TEAM", "AMADEUS_SECRETS_DIR=/fake/secrets",
	"AMADEUS_SESSION_ID=inherited",
	"GOPATH=/g", "GOFLAGS=-mod=mod", "NPM_CONFIG_REGISTRY=r", "npm_config_cache=c", "XDG_CACHE_HOME=/c",
	"LC_MESSAGES=C", "SSH_AUTH_SOCK=/s", "CI=1", "NO_COLOR=1", "EDITOR=vi", "RANDOM_APP_VAR=x", "TERM=xterm",
}

func TestScrubDropsOnlyGatewayOwnSecrets(t *testing.T) {
	got := names(Filter(Scrub, fakeEnv, nil))
	for _, gone := range []string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TASKS_TOKEN", "AMADEUS_FOO_SECRET", "AMADEUS_APNS_KEY_PATH"} {
		for _, n := range got {
			if n == gone {
				t.Errorf("scrub kept %s", gone)
			}
		}
	}
	for _, kept := range []string{"PATH", "HOME", "OPENAI_API_KEY", "GITHUB_TOKEN", "AMADEUS_SESSION_ID", "AMADEUS_APNS_TEAM_ID", "AMADEUS_SECRETS_DIR", "RANDOM_APP_VAR"} {
		found := false
		for _, n := range got {
			found = found || n == kept
		}
		if !found {
			t.Errorf("scrub dropped %s", kept)
		}
	}
}

func TestInheritIsTheInputUnchanged(t *testing.T) {
	if got := Filter(Inherit, fakeEnv, nil); !reflect.DeepEqual(got, fakeEnv) {
		t.Fatalf("inherit changed the environment: %v", got)
	}
}

func TestAllowlistKeepsOnlyListedNames(t *testing.T) {
	got := names(Filter(Allowlist, fakeEnv, []string{"RANDOM_APP_VAR"}))
	want := names([]string{
		"PATH=", "HOME=", "TERM=", "GOPATH=", "GOFLAGS=", "NPM_CONFIG_REGISTRY=", "npm_config_cache=", "XDG_CACHE_HOME=",
		"LC_MESSAGES=", "SSH_AUTH_SOCK=", "CI=", "NO_COLOR=", "EDITOR=", "RANDOM_APP_VAR=",
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("allowlist kept %v, want %v", got, want)
	}
}

func TestAllowlistNeverPassesSecretPatternEvenIfListedBypassingValidation(t *testing.T) {
	got := Filter(Allowlist, fakeEnv, []string{"AMADEUS_GATEWAY_TOKEN"})
	for _, n := range names(got) {
		if n == "AMADEUS_GATEWAY_TOKEN" {
			t.Fatal("allowlist passed a gateway secret")
		}
	}
}

func TestValidateExtra(t *testing.T) {
	if err := ValidateExtra([]string{"FOO", "BAR_BAZ", "OPENAI_API_KEY"}); err != nil {
		t.Fatalf("plain names rejected: %v", err)
	}
	for _, bad := range []string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_X_SECRET", "AMADEUS_APNS_KEY_PATH", "FOO*", "A=B", "", " ", "NPM_CONFIG_*"} {
		if err := ValidateExtra([]string{bad}); err == nil {
			t.Errorf("ValidateExtra(%q) accepted a bad name", bad)
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Scrub, "scrub": Scrub, "allowlist": Allowlist, "inherit": Inherit} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseMode("bogus"); err == nil {
		t.Fatal("ParseMode accepted an unknown mode")
	}
}

func TestProcessEnvironFollowsConfiguredPolicy(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "fake-token-value")
	t.Setenv("OPENAI_API_KEY", "fake-user-value")
	defer Configure(Scrub, nil)

	Configure(Scrub, nil)
	if has(Environ(), "AMADEUS_GATEWAY_TOKEN") || !has(Environ(), "OPENAI_API_KEY") {
		t.Fatal("scrub policy wrong")
	}
	Configure(Inherit, nil)
	if !has(Environ(), "AMADEUS_GATEWAY_TOKEN") {
		t.Fatal("inherit must keep everything")
	}
	// Helpers that are not the Bash tool still drop the gateway's secrets
	// unless the operator chose inherit; allowlist mode does not narrow them.
	Configure(Allowlist, nil)
	if has(HelperEnviron(), "AMADEUS_GATEWAY_TOKEN") || !has(HelperEnviron(), "OPENAI_API_KEY") {
		t.Fatal("helper environment must be scrubbed, not allowlisted")
	}
	Configure(Inherit, nil)
	if !has(HelperEnviron(), "AMADEUS_GATEWAY_TOKEN") {
		t.Fatal("helper environment must follow inherit")
	}
}

func has(env []string, name string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, name+"=") {
			return true
		}
	}
	return false
}
