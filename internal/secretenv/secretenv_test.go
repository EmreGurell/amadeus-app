package secretenv

import "testing"

// The names live in one place: envfilter's classification.
func TestControlNamesAreClassifiedByEnvfilterNaming(t *testing.T) {
	if EnvFD != "AMADEUS_SECRET_FD" || EnvReexec != "AMADEUS_SECRET_REEXEC" {
		t.Fatal("control variable names changed; update docs/deploy.md and the backend module too")
	}
}
