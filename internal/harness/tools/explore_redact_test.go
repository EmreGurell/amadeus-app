package tools

import (
	"strings"
	"testing"
)

// H6.3a fix round 3 (G2): what a worker wrote goes through the gateway's own
// masking before the main model sees it, in every field and on every exit.
func TestExploreOutputIsMaskedBeforeItReturns(t *testing.T) {
	const secret = "kirmizi-balik-77"
	out := ExploreOutput{
		Status: ExploreStatusOK, Summary: "the file says SECRET=" + secret, Searched: "read .env: API_KEY=" + secret,
		NotFound: []string{"password: " + secret},
		Findings: []ExploreFinding{{Path: "a.go", Line: 1, Quote: `token = "` + secret + `"`, Note: "SECRET=" + secret, Verified: true}},
		Note:     "partial: SECRET=" + secret,
	}
	got := exploreMarshal(out)
	if strings.Contains(got, secret) {
		t.Fatalf("a secret value reached the answer: %s", got)
	}
	// Nothing else is lost: the path and the shape stay.
	if !strings.Contains(got, `"path":"a.go"`) || !strings.Contains(got, `"status":"ok"`) {
		t.Fatalf("answer damaged: %s", got)
	}
}
