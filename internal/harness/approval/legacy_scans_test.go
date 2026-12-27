package approval

// H5.1b decision 10: the byte-level scans H5.1a kept so the blocklist and
// auto_risky would not loosen (compatSegments, unanalyzedBlockView,
// riskBackslashes) were looked at again once wrappers and `-c` scripts are
// opened. Each is still the only thing deciding at least one command below:
// removing it would let through something H5.1a blocked or asked about. So
// all three stay; these tests pin why.

import "testing"

// parsedOnlyBlocked is Blocked restricted to the parsed view (commands at any
// depth, their normalized and unwrapped forms, the scripts they run): the
// view without compatSegments and without the unanalyzed fallback.
func parsedOnlyBlocked(command string) bool {
	view := blockSegments(command)
	if view.relaxed != "" {
		return false // unanalyzable: the parsed view has nothing
	}
	for _, rule := range blocklist {
		if !rule.perSegment && rule.re.MatchString(command) {
			return true
		}
		for _, seg := range view.commands {
			if rule.perSegment && rule.re.MatchString(seg) {
				return true
			}
		}
		for _, seg := range view.normalized {
			if loc := rule.re.FindStringIndex(seg); loc != nil && loc[0] == 0 {
				return true
			}
		}
	}
	for _, script := range view.scripts {
		if _, blocked := Blocked(script); blocked {
			return true
		}
	}
	return false
}

func TestCompatSegmentsStillDecide(t *testing.T) {
	// The old splitter split inside a comment and after an escaped quote;
	// the parsed commands never hold reboot here.
	for _, command := range []string{"ls # c ; reboot", "echo \\\"; reboot; \\\""} {
		if _, blocked := Blocked(command); !blocked {
			t.Fatalf("%q is not blocked", command)
		}
		if command == "ls # c ; reboot" && parsedOnlyBlocked(command) {
			t.Fatalf("%q: the parsed view alone blocks it now; compatSegments may be removable", command)
		}
	}
}

func TestUnanalyzedBlockViewStillDecides(t *testing.T) {
	// The parser rejects both (a leading NAME[ and `$((cmd) )`), so only the
	// relaxed view sees the reboot bash would run.
	for _, command := range []string{"A[ \"$(reBoot)\"", "echo $((reboot) )"} {
		if blockSegments(command).relaxed == "" {
			t.Fatalf("%q parses now; revisit unanalyzedBlockView", command)
		}
		if _, blocked := Blocked(command); !blocked {
			t.Fatalf("%q is not blocked", command)
		}
		if parsedOnlyBlocked(command) {
			t.Fatalf("%q: blocked without the relaxed view", command)
		}
	}
}

func TestRiskBackslashesStillDecide(t *testing.T) {
	// A line continuation between words leaves no trace in the parsed words:
	// without riskBackslashes this would be judged as `ls -la` and run
	// unasked in auto_risky, where H5.1a asked.
	root := t.TempDir()
	if Risky("ls -la", root) {
		t.Fatal("setup: ls -la asks")
	}
	if !Risky("ls \\\n -la", root) {
		t.Fatal("a line continuation no longer asks; riskBackslashes was the only reason")
	}
	if _, ok := riskShellSegments("ls \\\n -la"); ok {
		t.Fatal("riskShellSegments accepts a line continuation")
	}
}
