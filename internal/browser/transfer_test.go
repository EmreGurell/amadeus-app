package browser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAnAnswerIsMarkedAsAFile(t *testing.T) {
	for _, c := range []struct {
		in   []header
		want string
		html bool
	}{
		{nil, "attachment", false},
		{[]header{{"content-disposition", `inline; filename="a.pdf"`}, {"Content-Type", "application/pdf"}}, `attachment; filename="a.pdf"`, false},
		{[]header{{"Content-Disposition", "inline"}, {"Content-Type", " Text/HTML; charset=utf-8"}}, "attachment", true},
	} {
		out, html := attached(c.in)
		var got []string
		for _, h := range out {
			if strings.EqualFold(h.Name, "content-disposition") {
				got = append(got, h.Value)
			}
		}
		if html != c.html || !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%v: %v %v", c.in, out, html)
		}
	}
}

// Only the first download of a step is kept; the others and one too large are
// cancelled, and none is known outside a step.
func TestDownloadEvents(t *testing.T) {
	s := New(Config{Dir: t.TempDir()})
	var cancelled []string
	br := &browserProc{}
	from := br
	send := func(method string, params map[string]any) {
		raw, _ := json.Marshal(params)
		s.downloadEvent(from, cdpMessage{Method: method, Params: raw}, func(_, method string, p any) {
			cancelled = append(cancelled, method+" "+p.(map[string]any)["guid"].(string))
		})
	}
	begin, progress := "Browser.downloadWillBegin", "Browser.downloadProgress"
	send(begin, map[string]any{"guid": "a"}) // nobody waits for one
	d := &download{br: br}
	s.setDownload(d)
	send(begin, map[string]any{"guid": "a", "suggestedFilename": "a.pdf", "url": "https://a.com/a"})
	send(begin, map[string]any{"guid": "b", "suggestedFilename": "b.pdf"})
	send(progress, map[string]any{"guid": "b", "state": "completed"})
	if begun, done, _, _, _ := d.state(); !begun || done || d.name != "a.pdf" || !reflect.DeepEqual(cancelled, []string{"Browser.cancelDownload b"}) {
		t.Fatal(d.name, done, cancelled)
	}
	send(progress, map[string]any{"guid": "a", "state": "inProgress", "receivedBytes": MaxDownload + 1})
	send(progress, map[string]any{"guid": "a", "state": "canceled"})
	if _, done, large, cut, _ := d.state(); done || !large || cut.IsZero() || len(cancelled) != 2 {
		t.Fatal(done, large, cut, cancelled)
	}
	// One that was cut leaves room for the page's second try.
	send(begin, map[string]any{"guid": "c"})
	send(progress, map[string]any{"guid": "c", "state": "completed"})
	if _, done, _, _, _ := d.state(); !done || d.guid != "c" {
		t.Fatal("the second try was not taken")
	}
	// Another chat's page, and one that begins as the step ends.
	d = &download{session: "x", br: br}
	s.setDownload(d)
	from = &browserProc{}
	send(begin, map[string]any{"guid": "e"})
	if d.guid != "" {
		t.Fatal("another chat's download was taken")
	}
	from, d.closed = br, true
	send(begin, map[string]any{"guid": "f"})
	if d.guid != "" || cancelled[len(cancelled)-1] != "Browser.cancelDownload f" {
		t.Fatal(d.guid, cancelled)
	}
}

// The browser may write in its run directory: a link there leads nowhere out.
func TestGivenFilesStayInTheRunDirectory(t *testing.T) {
	run, out := t.TempDir(), t.TempDir()
	p := &page{br: &browserProc{p: &process{run: run}}}
	var dirs []string
	give := func(name string) ([]string, error) {
		paths, dir, err := p.lay([]UploadFile{{Name: name, Size: 1, Body: strings.NewReader("x")}, {Name: name, Size: 1, Body: strings.NewReader("y")}})
		dirs = append(dirs, dir)
		return paths, err
	}
	paths, err := give("a.txt")
	if err != nil || len(paths) != 2 || filepath.Base(paths[1]) != "a.txt" {
		t.Fatal(paths, err)
	}
	if b, err := os.ReadFile(paths[1]); err != nil || string(b) != "y" {
		t.Fatal(string(b), err)
	}
	for _, name := range []string{"", "..", "../a", `a\b`} {
		if _, err := give(name); err == nil {
			t.Errorf("%q was taken", name)
		}
	}
	p.unlay(dirs...)
	if left, _ := os.ReadDir(filepath.Join(run, UploadsDir)); len(left) != 0 {
		t.Fatal(left)
	}
	if err := os.RemoveAll(filepath.Join(run, UploadsDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(run, UploadsDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := give("a.txt"); err == nil {
		t.Fatal("written through a link")
	}
	if left, _ := os.ReadDir(out); len(left) != 0 {
		t.Fatal(left)
	}
}
