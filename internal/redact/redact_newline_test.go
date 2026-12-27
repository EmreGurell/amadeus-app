package redact

import "testing"

// A credential-ish name that ends its line has no value on it; the next line
// is not its value.
func TestTextDoesNotReachOverALineBreakForAValue(t *testing.T) {
	for _, in := range []string{
		"   182\t\tcase PathSecret:\n   183\t\t\tif row.grantedOnly {",
		"token:\nnext line stays",
		"password =\n\tvalue-on-the-next-line",
	} {
		if got := Text(in); got != in {
			t.Errorf("değişti:\n%q\n%q", in, got)
		}
	}
	// On one line it is still masked, with tabs as well as spaces.
	for in, want := range map[string]string{
		"token:\tabc123":     "token:\t" + Mark,
		"password = hunter2": "password = " + Mark,
	} {
		if got := Text(in); got != want {
			t.Errorf("%q: %q, beklenen %q", in, got, want)
		}
	}
}
