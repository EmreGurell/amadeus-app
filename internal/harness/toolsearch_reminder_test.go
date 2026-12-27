package harness

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// H2.9d fix 1, item 4: the reminder line after a summary names at most 20
// tools and stays within 600 characters; the rest are a count.
func TestSearchedToolsReminderLineIsBounded(t *testing.T) {
	if got := searchedToolsReminderLine(nil); got != "" {
		t.Fatalf("no names: %q", got)
	}
	few := searchedToolsReminderLine([]string{"ext_a", "ext_b"})
	if !strings.Contains(few, "ext_a, ext_b;") || strings.Contains(few, "tane daha") {
		t.Fatalf("a short list changed: %q", few)
	}

	// More than 20 short names: 20 named, the rest counted.
	var many []string
	for i := 0; i < 45; i++ {
		many = append(many, fmt.Sprintf("ext_%02d", i))
	}
	line := searchedToolsReminderLine(many)
	if n := strings.Count(line, "ext_"); n != 20 || !strings.Contains(line, "ve 25 tane daha") {
		t.Fatalf("45 short names: %d named, %q", n, line)
	}

	// Fewer than 20 long names: the character budget cuts first.
	var long []string
	for i := 0; i < 18; i++ {
		long = append(long, fmt.Sprintf("ext_%02d_", i)+strings.Repeat("u", 60))
	}
	line = searchedToolsReminderLine(long)
	if n := utf8.RuneCountInString(strings.TrimSuffix(line, "\n")); n > 600 {
		t.Fatalf("%d runes: %q", n, line)
	}
	named := strings.Count(line, "ext_")
	if named == 0 || named >= 18 || !strings.Contains(line, fmt.Sprintf("ve %d tane daha", 18-named)) {
		t.Fatalf("%d named of 18: %q", named, line)
	}
	if !strings.HasSuffix(line, "\n") || !strings.Contains(line, "ToolSearch ile yeniden ara") {
		t.Fatalf("the line lost its ending: %q", line)
	}

	// One absurdly long name still gives a bounded line naming it cut.
	line = searchedToolsReminderLine([]string{strings.Repeat("q", 5000), "ext_b"})
	if n := utf8.RuneCountInString(line); n > 650 || !strings.Contains(line, "ve 1 tane daha") && !strings.Contains(line, "ext_b") {
		t.Fatalf("%d runes", n)
	}
}
