package diagnose

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	logTail     = 4 << 20
	logDays     = 14
	undatedTail = 200
	maxLogRows  = 120
	maxRowRunes = 240
)

// privateLines are the lines whose own subject is what the person wrote or
// looked for: only counted.
var privateLines = []string{"vault search", "vault read", "prompt", "istem:"}

// crashRe are the undated lines that are taken: what Node, Go and git print
// when they fail. Any other undated line is the rest of a message above it,
// which may be anything, a key or a chat among them: only counted.
var crashRe = regexp.MustCompile(`^(?:(?:Uncaught )?\w*(?:Error|Exception)\b|\[cause\]:|(?:fatal|error|panic|fatal error|signal|runtime error):|Node\.js v|Require stack:|at \S+.*[:)]|goroutine \d+ |(?:code|errno|syscall|port|address): ?)`)

// cliOutputRe is where the router's line turns into what the account's CLI
// printed, which may quote the chat.
var cliOutputRe = regexp.MustCompile(`^(router: account .*?exit code \d+)\b.+$`)

// openEnded: the line's quoted text goes on in the next line.
func openEnded(line string) bool {
	return strings.Count(line, `"`)%2 == 1 || strings.Count(line, "`")%2 == 1 ||
		strings.Count(line, "“") > strings.Count(line, "”") || strings.Count(line, "«") > strings.Count(line, "»")
}

var (
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	goTimeRe  = regexp.MustCompile(`^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d)(?:\.\d+)?\s+`)
	nestRe    = regexp.MustCompile(`^\[Nest\]\s+\d+\s+-\s+(\d\d/\d\d/\d{4}, \d{1,2}:\d\d:\d\d [AP]M)\s+`)
	digitsRe  = regexp.MustCompile(`\d+`)
	foreignRe = regexp.MustCompile(`node_modules|node:|<anonymous>`)
)

// logRow is one kind of line: how often it came and when last.
type logRow struct {
	text  string
	count int
	last  time.Time
}

// readLog is the kinds of lines of the file's tail in the last logDays days,
// the latest last. private is how many lines were only counted.
func readLog(path string, now time.Time, m masker) (rows []logRow, private int, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("not a file") // a pipe would never open
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	cut := info.Size() > logTail
	if cut {
		if _, err := f.Seek(-logTail, io.SeekEnd); err != nil {
			return nil, 0, err
		}
	}
	byShape := map[string]*logRow{}
	in := bufio.NewReader(io.LimitReader(f, logTail))
	if cut {
		// The first line is a part of one: a mask may miss its cut end.
		_, _ = in.ReadString('\n')
	}
	type entry struct {
		at   time.Time
		own  bool // the time stood on the line itself
		text string
	}
	var lines []entry
	var at time.Time
	for {
		line, rerr := in.ReadString('\n')
		line = strings.TrimSpace(ansiRe.ReplaceAllString(line, ""))
		when, rest, own := lineTime(line, now.Location())
		if own {
			at, line = when, rest
		}
		if line != "" {
			lines = append(lines, entry{at, own, line})
		}
		if rerr != nil {
			break
		}
	}
	hidden := cut // the undated lines that follow belong to a private one
	for i, e := range lines {
		if e.own {
			hidden = false
		}
		low := strings.ToLower(e.text)
		personal := slices.ContainsFunc(privateLines, func(p string) bool { return strings.Contains(low, p) })
		skip := hidden || personal || !e.own && !crashRe.MatchString(e.text)
		hidden = hidden || personal || openEnded(e.text)
		if e.at.IsZero() || now.Sub(e.at) > logDays*24*time.Hour {
			// A crash of Node prints no time at all: the end of the file is
			// taken whatever the last time in it was.
			if i < len(lines)-undatedTail {
				continue
			}
			if !e.own {
				e.at = time.Time{}
			}
		}
		if !worth(e.text) {
			continue
		}
		if skip {
			private++
			continue
		}
		// Masked whole, then cut: a cut value could escape its rule.
		text := strings.Join(strings.Fields(m.line(cliOutputRe.ReplaceAllString(e.text, "$1 [CLI çıktısı]"))), " ")
		if r := []rune(text); len(r) > maxRowRunes {
			text = string(r[:maxRowRunes]) + "…"
		}
		shape := digitsRe.ReplaceAllString(text, "#")
		row := byShape[shape]
		if row == nil {
			row = &logRow{}
			byShape[shape] = row
		}
		row.text, row.last = text, e.at
		row.count++
	}
	for _, r := range byShape {
		rows = append(rows, *r)
	}
	slices.SortFunc(rows, func(a, b logRow) int {
		if c := a.last.Compare(b.last); c != 0 {
			return c
		}
		return strings.Compare(a.text, b.text)
	})
	return rows[max(0, len(rows)-maxLogRows):], private, nil
}

// lineTime takes the time off a line of the gateway or the backend.
func lineTime(line string, loc *time.Location) (time.Time, string, bool) {
	if m := goTimeRe.FindStringSubmatch(line); m != nil {
		if t, err := time.ParseInLocation("2006/01/02 15:04:05", m[1], loc); err == nil {
			return t, line[len(m[0]):], true
		}
	}
	if m := nestRe.FindStringSubmatch(line); m != nil {
		if t, err := time.ParseInLocation("01/02/2006, 3:04:05 PM", m[1], loc); err == nil {
			return t, line[len(m[0]):], true
		}
	}
	return time.Time{}, line, false
}

// worth: a line that says something, not a brace or a frame of a library.
func worth(line string) bool {
	if foreignRe.MatchString(line) {
		return false
	}
	letters := 0
	for _, r := range line {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return letters >= 4
}

func writeLog(w io.Writer, title, path string, now time.Time, m masker) {
	fmt.Fprintf(w, "\n== Günlük: %s ==\n", title)
	rows, private, err := readLog(path, now, m)
	if err != nil {
		fmt.Fprintf(w, "okunamadı (%s)\n", errKind(err))
		return
	}
	if len(rows) == 0 {
		fmt.Fprintf(w, "son %d günde kayıt yok\n", logDays)
	}
	for _, r := range rows {
		when := "tarih yok       "
		if !r.last.IsZero() {
			when = r.last.Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%s  x%-5d %s\n", when, r.count, r.text)
	}
	if private > 0 {
		fmt.Fprintf(w, "(%d satır kişisel metin içerebileceği için alınmadı)\n", private)
	}
}
