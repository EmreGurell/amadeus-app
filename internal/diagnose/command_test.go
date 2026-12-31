package diagnose

import "testing"

func TestDiagnoseAsksThisMachineOnly(t *testing.T) {
	for in, want := range map[string]bool{
		"http://127.0.0.1:8080": true, "http://localhost:3100": true, "http://[::1]:1": true,
		"https://example.invalid": false, "http://127.0.0.1@example.invalid": false, "http://192.168.1.2": false, "": false, "::": false,
	} {
		if got := onThisMachine(in); got != want {
			t.Errorf("%q: got %v", in, got)
		}
	}
}
