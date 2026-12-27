package envfilter

import (
	"reflect"
	"testing"
)

func TestFilterKeepsLastValueOfDuplicateKey(t *testing.T) {
	env := []string{"A=1", "PATH=/a", "A=2", "PATH=/b"}
	for _, mode := range []Mode{Scrub, Allowlist} {
		got := Filter(mode, env, []string{"A"})
		want := []string{"A=2", "PATH=/b"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%v: got %v, want %v", mode, got, want)
		}
	}
}

func TestFilterDropsMalformedEntries(t *testing.T) {
	env := []string{"=orphan", "NOEQUALS", "", "OK=1"}
	for _, mode := range []Mode{Scrub, Allowlist} {
		got := Filter(mode, env, []string{"OK", "NOEQUALS"})
		if !reflect.DeepEqual(got, []string{"OK=1"}) {
			t.Errorf("%v: got %v", mode, got)
		}
	}
}

func TestWindowsNamesAreCaseInsensitive(t *testing.T) {
	old := caseInsensitive
	caseInsensitive = true
	defer func() { caseInsensitive = old }()

	if !IsSecretName("amadeus_gateway_token") || !IsSecretName("Amadeus_Tasks_Token") {
		t.Fatal("lower-case spelling of a gateway secret must be a secret on Windows")
	}
	got := Filter(Scrub, []string{"amadeus_gateway_token=x", "Path=C:\\"}, nil)
	if !reflect.DeepEqual(got, []string{"Path=C:\\"}) {
		t.Fatalf("scrub kept a secret: %v", got)
	}
	// Duplicates differing only by case are one variable there.
	got = Filter(Allowlist, []string{"Path=1", "PATH=2"}, nil)
	if !reflect.DeepEqual(got, []string{"PATH=2"}) {
		t.Fatalf("got %v", got)
	}
	// And the allowlist matches names without regard to case.
	if got = Filter(Allowlist, []string{"gopath=/g"}, nil); len(got) != 1 {
		t.Fatalf("gopath dropped: %v", got)
	}
}

func TestCaseStaysSignificantElsewhere(t *testing.T) {
	old := caseInsensitive
	caseInsensitive = false
	defer func() { caseInsensitive = old }()
	if IsSecretName("amadeus_gateway_token") {
		t.Fatal("names are case sensitive off Windows")
	}
}

func TestAllowlistDropsNpmAuthAndProxyCredentials(t *testing.T) {
	env := []string{
		"NPM_CONFIG_REGISTRY=https://r.example", "NPM_CONFIG__AUTHTOKEN=fake", "npm_config__authToken=fake",
		"NPM_CONFIG_//registry.example/:_authToken=fake", "npm_config_password=fake", "NPM_CONFIG_USERCONFIG=/x", "NPM_CONFIG_TOKEN=fake",
		"GOPROXY=https://goproxy.io,direct",
		"GOPRIVATE=example.com",
	}
	got := names(Filter(Allowlist, env, nil))
	want := names([]string{"NPM_CONFIG_REGISTRY=", "NPM_CONFIG_USERCONFIG=", "GOPROXY=", "GOPRIVATE="})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, bad := range []string{
		"GOPROXY=https://user:pass@proxy.example",
		"GOPROXY=direct,https://u:p@proxy.example|off",
		"GOPROXY=https://token@proxy.example",
	} {
		if got := Filter(Allowlist, []string{bad}, nil); len(got) != 0 {
			t.Errorf("allowlist passed a proxy with credentials (%d entries)", len(got))
		}
	}
}

func TestScrubKeepsUserCredentialsOnPurpose(t *testing.T) {
	env := []string{"NPM_CONFIG__AUTHTOKEN=fake", "GOPROXY=https://u:p@proxy.example", "OPENAI_API_KEY=fake", "GITHUB_TOKEN=fake"}
	if got := Filter(Scrub, env, nil); !reflect.DeepEqual(got, env) {
		t.Fatalf("scrub changed the user's own variables: %v", got)
	}
}

func TestValidateExtraNameSyntax(t *testing.T) {
	for _, ok := range []string{"FOO", "_x", "a1_B2"} {
		if err := ValidateExtra([]string{ok}); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"1FOO", "FOO-BAR", "FOO BAR", "FOO.BAR", "FÖÖ", "FOO\n", "A/B", "(x86)"} {
		if err := ValidateExtra([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
