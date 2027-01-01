package browser

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Files between the person's folder and a site (H9.1c-2). The browser never
// reaches that folder: a file to upload is copied into the browser's own run
// directory, and a download lands there and is handed to the caller. Both are
// steps a person approved; at every other moment downloads are refused.
//
// The browser can write in its run directory and a broken page may drive it,
// so every path in there is opened through an os.Root of that directory: a
// link put in the way leads nowhere outside.

const (
	// MaxDownload is the largest file taken from a site.
	MaxDownload     = 100 << 20
	downloadTimeout = 3 * time.Minute
	beginWait       = 10 * time.Second // for a download to begin
	chooserWait     = 3 * time.Second
	maxUploads      = 5
	downloadsDir    = "downloads"
)

// UploadsDir is where in the run directory files given to a site lie; the cage
// lets the browser read it only, so what was checked is what it gives on.
const UploadsDir = "uploads"

var (
	ErrNoChooser  = errors.New("öğeye basıldı ama dosya seçici açılmadı, dosya verilmedi; Browser action=read ile sayfaya bak")
	ErrNoDownload = errors.New("indirme başlamadı, dosya kaydedilmedi; sayfa değişmiş olabilir, Browser action=read ile bak")
	ErrCutShort   = errors.New("indirme yarıda kaldı, dosya kaydedilmedi")
	ErrTooLarge   = fmt.Errorf("dosya %d MB sınırını aşıyor, kaydedilmedi", MaxDownload>>20)
)

// UploadFile is one file to give to a site. Name is a plain file name.
type UploadFile struct {
	Name string
	Size int64
	Body io.Reader
}

// Downloaded is a file a site gave. Body is valid while save runs.
type Downloaded struct {
	Name string // the site's name for it, as it came
	URL  string
	Size int64
	HTML bool // the server called it a web page
	Body io.Reader
}

type chooser struct {
	session, frame string
	single         bool
	backend        int64
}

// Upload gives files to the step digest names, which a person approved: to a
// file field itself, or to the chooser the pressed element opens.
func (s *Service) Upload(ctx context.Context, chat string, a Act, digest string, files []UploadFile, max int) (Done, error) {
	if a.Kind != ActUpload || len(files) == 0 || len(files) != len(a.Files) {
		return Done{}, ErrNeedsAsk
	}
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return Done{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	step, targets, err := p.plan(ctx, a)
	if err != nil {
		return Done{}, s.stepError(ctx, chat, p, err)
	}
	if step.digest != digest {
		return Done{}, ErrStale
	}
	paths, dir, err := p.lay(files)
	given := false
	defer func() {
		if !given {
			p.unlay(dir)
		}
	}()
	if err != nil {
		return Done{}, err
	}
	keep := func() { // the browser reads them when the form is sent
		given = true
		p.mu.Lock()
		p.laid = append(p.laid, dir)
		p.mu.Unlock()
	}
	t := targets[0]
	began, before, doc := time.Now(), p.text, p.document()
	p.ready("")
	if !step.Press {
		if err := p.same(ctx, t); err != nil {
			return Done{}, s.stepError(ctx, chat, p, err)
		}
		keep()
		if err := p.br.c.call(ctx, t.el.session, "DOM.setFileInputFiles", map[string]any{"files": paths, "objectId": t.object}, nil); err != nil {
			return Done{}, s.stepError(ctx, chat, p, err)
		}
		return s.outcome(ctx, chat, p, doc, before, max, began)
	}
	opened := make(chan chooser, 1)
	p.mu.Lock()
	p.choose = opened
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.choose = nil
		p.mu.Unlock()
	}()
	sent := false
	if err := p.click(ctx, t, &sent); err != nil {
		if !sent || err == ErrCovered {
			return Done{}, s.stepError(ctx, chat, p, err)
		}
		return Done{}, s.unsure(chat, p, err)
	}
	var c chooser
	wait := time.NewTimer(chooserWait)
	defer wait.Stop()
	select {
	case c = <-opened:
	case <-wait.C:
		return Done{}, ErrNoChooser
	case <-ctx.Done():
		return Done{}, &UnsureError{Err: ctx.Err()}
	}
	switch {
	case c.frame != t.frame || c.backend == 0:
		return Done{}, ErrNoChooser
	case c.single && len(paths) > 1:
		return Done{}, refused("bu alan tek dosya alıyor; dosya verilmedi")
	}
	keep()
	if err := p.br.c.call(ctx, c.session, "DOM.setFileInputFiles", map[string]any{"files": paths, "backendNodeId": c.backend}, nil); err != nil {
		return Done{}, s.unsure(chat, p, err)
	}
	return s.outcome(ctx, chat, p, doc, before, max, began)
}

// lay copies files into a directory of the run directory, for unlay to remove.
func (p *page) lay(files []UploadFile) (paths []string, dir string, err error) {
	root, err := os.OpenRoot(p.br.p.run)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	dir = filepath.Join(UploadsDir, rand.Text())
	for i, f := range files {
		if f.Name == "" || f.Name == "." || f.Name == ".." || strings.ContainsAny(f.Name, "/\\\x00") {
			return nil, dir, refused("dosya adı geçersiz")
		}
		one := filepath.Join(dir, strconv.Itoa(i)) // two files may have one name
		if err := root.MkdirAll(one, 0o700); err != nil {
			return nil, dir, err
		}
		name := filepath.Join(one, f.Name)
		out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, dir, err
		}
		n, err := io.Copy(out, f.Body)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err == nil && n != f.Size {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return nil, dir, err
		}
		paths = append(paths, filepath.Join(p.br.p.run, name))
	}
	return paths, dir, nil
}

// unlay removes directories lay made.
func (p *page) unlay(dirs ...string) {
	if len(dirs) == 0 || p.br.p == nil {
		return
	}
	if root, err := os.OpenRoot(p.br.p.run); err == nil {
		for _, dir := range dirs {
			if dir != "" {
				_ = root.RemoveAll(dir)
			}
		}
		root.Close()
	}
}

// download is the one download let through at a time.
type download struct {
	br      *browserProc
	context string // the page's browser context
	session string

	mu     sync.Mutex
	closed bool   // the step is over: what begins now is cancelled
	guid   string // the one that is kept; "" none yet
	name   string
	url    string
	done   bool
	large  bool
	cut    time.Time // when one was cancelled
	status int       // an answer that is no file
	html   bool
}

func (d *download) state() (begun, done, large bool, cut time.Time, status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.guid != "", d.done, d.large, d.cut, d.status
}

// Download takes the step digest names, which a person approved, and hands the
// file it brings to save. A link is asked for by its address and whatever it
// answers with is the file; anything else is pressed.
func (s *Service) Download(ctx context.Context, chat string, a Act, digest string, save func(Downloaded) error) error {
	if a.Kind != ActDownload {
		return ErrNeedsAsk
	}
	select {
	case s.downloading <- struct{}{}:
		defer func() { <-s.downloading }()
	case <-ctx.Done():
		return ctx.Err()
	}
	p, release, err := s.acquire(ctx, chat, false)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	step, targets, err := p.plan(ctx, a)
	if err != nil {
		return s.stepError(ctx, chat, p, err)
	}
	if step.digest != digest {
		return ErrStale
	}
	root, err := os.OpenRoot(p.br.p.run)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join(downloadsDir, rand.Text())
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	defer func() { _ = root.RemoveAll(dir) }()

	d := &download{br: p.br, context: p.contextID, session: p.session}
	s.setDownload(d)
	defer func() {
		defer s.setDownload(nil) // last: until downloads are refused again, what begins is cancelled
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		d.mu.Lock()
		d.closed = true
		guid, done := d.guid, d.done
		d.mu.Unlock()
		if guid != "" && !done {
			_ = p.br.c.call(stop, "", "Browser.cancelDownload", map[string]any{"guid": guid, "browserContextId": p.contextID}, nil)
		}
		_ = p.br.c.call(stop, p.session, "Fetch.disable", nil, nil)
		if p.br.c.call(stop, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny", "browserContextId": p.contextID}, nil) != nil {
			s.forget(chat, p) // it must not stay open for more
		}
	}()
	if err := p.br.c.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "allowAndName", "browserContextId": p.contextID,
		"downloadPath": filepath.Join(p.br.p.run, dir), "eventsEnabled": true}, nil); err != nil {
		return s.stepError(ctx, chat, p, err)
	}
	p.ready("")
	pressed := step.open == ""
	if pressed {
		sent := false
		if err := p.click(ctx, targets[0], &sent); err != nil {
			if !sent || err == ErrCovered {
				return s.stepError(ctx, chat, p, err)
			}
			return s.unsure(chat, p, err)
		}
	} else if err := p.fetch(ctx, step.open); err != nil {
		return s.stepError(ctx, chat, p, err)
	}
	if err := s.await(ctx, p, d, pressed); err != nil {
		return s.stepError(ctx, chat, p, err)
	}

	d.mu.Lock()
	out := Downloaded{Name: d.name, URL: d.url, HTML: d.html}
	guid := d.guid
	d.mu.Unlock()
	if guid == "" || strings.ContainsAny(guid, "/\\\x00") {
		return ErrCutShort
	}
	name := filepath.Join(dir, guid)
	if at, err := root.Lstat(name); err != nil || !at.Mode().IsRegular() {
		return ErrCutShort
	}
	file, err := root.Open(name)
	if err != nil {
		return ErrCutShort
	}
	defer file.Close()
	info, err := file.Stat()
	switch {
	case err != nil || !info.Mode().IsRegular():
		return ErrCutShort
	case info.Size() > MaxDownload:
		return ErrTooLarge
	}
	out.Size, out.Body = info.Size(), io.LimitReader(file, info.Size())
	return save(out)
}

func (s *Service) setDownload(d *download) {
	s.dlMu.Lock()
	s.dl = d
	s.dlMu.Unlock()
}

func (s *Service) currentDownload() *download {
	s.dlMu.Lock()
	defer s.dlMu.Unlock()
	return s.dl
}

// fetch asks for target as a file: the answer is marked as one (asFile), so a
// document the browser would show is saved too, and the page stays.
func (p *page) fetch(ctx context.Context, target string) error {
	target, err := CheckURL(target)
	if err == nil {
		err = p.br.proxy.Refuses(hostOf(target))
	}
	if err != nil {
		return err
	}
	c, began := p.br.c, time.Now()
	if err := c.call(ctx, p.session, "Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": "*", "resourceType": "Document", "requestStage": "Response"}}}, nil); err != nil {
		return err
	}
	var nav struct {
		Err      string `json:"errorText"`
		Download bool   `json:"isDownload"`
	}
	if err := c.call(ctx, p.session, "Page.navigate", map[string]any{"url": target}, &nav); err != nil {
		return err
	}
	if nav.Err == "" || nav.Download || nav.Err == "net::ERR_ABORTED" {
		return nil // await says what came of it
	}
	if u, err := url.Parse(target); err == nil && p.br.proxy.WasBlocked(u.Host, began) {
		return ErrBlocked
	}
	return &LoadError{Reason: nav.Err}
}

// await waits for the download to begin and to end.
func (s *Service) await(ctx context.Context, p *page, d *download, pressed bool) error {
	began, followed := time.Now(), false
	for {
		begun, done, large, cut, status := d.state()
		p.mu.Lock()
		crashed, wanted, loading := p.crashed, p.wanted, p.loading
		p.mu.Unlock()
		switch {
		case crashed:
			return ErrGone
		case large:
			return ErrTooLarge
		case done:
			return nil
		case status != 0:
			return refused("sunucu dosyayı vermedi (HTTP " + strconv.Itoa(status) + "); dosya kaydedilmedi")
		case begun:
		case !cut.IsZero():
			if time.Since(cut) > time.Second {
				return ErrCutShort
			}
		case pressed && !followed && wanted != "":
			// The page opened a window for the file. It is closed; what it was
			// for is asked for here.
			followed, began = true, time.Now()
			p.mu.Lock()
			p.wanted = ""
			p.mu.Unlock()
			if err := p.fetch(ctx, wanted); err != nil {
				return err
			}
		case time.Since(began) > beginWait && (!loading || time.Since(began) > 3*beginWait):
			return ErrNoDownload
		}
		select {
		case <-p.br.c.done:
			return ErrGone
		default:
		}
		if err := sleep(ctx, 50*time.Millisecond); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return ErrCutShort
			}
			return err
		}
	}
}

// downloadEvent runs on the connection's read loop.
func (s *Service) downloadEvent(br *browserProc, m cdpMessage, fire func(session, method string, params any)) {
	d := s.currentDownload()
	var e struct {
		GUID     string  `json:"guid"`
		URL      string  `json:"url"`
		Name     string  `json:"suggestedFilename"`
		Total    float64 `json:"totalBytes"`
		Received float64 `json:"receivedBytes"`
		State    string  `json:"state"`
	}
	if d == nil || d.br != br || json.Unmarshal(m.Params, &e) != nil || e.GUID == "" {
		return // another browser refuses its own
	}
	cancel := func() {
		fire("", "Browser.cancelDownload", map[string]any{"guid": e.GUID, "browserContextId": d.context})
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if m.Method == "Browser.downloadWillBegin" {
		if d.closed || d.guid != "" { // one file a step
			cancel()
			return
		}
		d.guid, d.name, d.url = e.GUID, e.Name, e.URL
		return
	}
	if e.GUID != d.guid || d.done {
		return
	}
	switch {
	case e.Received > MaxDownload || e.Total > MaxDownload:
		if !d.large {
			d.large = true
			cancel()
		}
	case e.State == "completed":
		d.done = true
	case e.State == "canceled":
		d.guid, d.cut = "", time.Now()
	}
}

type header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// asFile answers for a document fetch asked for: an answer with a body is
// marked as a file, a refusal is not saved as if it were one.
func (s *Service) asFile(br *browserProc, m cdpMessage, fire func(session, method string, params any)) {
	var e struct {
		ID      string   `json:"requestId"`
		Frame   string   `json:"frameId"`
		Status  int      `json:"responseStatusCode"`
		Headers []header `json:"responseHeaders"`
	}
	if json.Unmarshal(m.Params, &e) != nil || e.ID == "" {
		return
	}
	d, p := s.currentDownload(), s.pageOf(br, m.SessionID)
	if d == nil || p == nil || d.br != br || d.session != m.SessionID || e.Frame != p.targetID || e.Status < 200 || (e.Status >= 300 && e.Status < 400) {
		fire(m.SessionID, "Fetch.continueRequest", map[string]any{"requestId": e.ID})
		return
	}
	if e.Status >= 400 || e.Status == 204 || e.Status == 205 {
		d.mu.Lock()
		d.status = e.Status
		d.mu.Unlock()
		fire(m.SessionID, "Fetch.failRequest", map[string]any{"requestId": e.ID, "errorReason": "Aborted"})
		return
	}
	headers, html := attached(e.Headers)
	d.mu.Lock()
	d.html = html
	d.mu.Unlock()
	fire(m.SessionID, "Fetch.continueResponse", map[string]any{"requestId": e.ID, "responseCode": e.Status, "responseHeaders": headers})
}

// attached is an answer's headers with the file marked to be saved, under the
// name the server gave it; html: the server calls it a web page.
func attached(in []header) (out []header, html bool) {
	value := "attachment"
	for _, h := range in {
		switch strings.ToLower(h.Name) {
		case "content-disposition":
			if _, params, ok := strings.Cut(h.Value, ";"); ok {
				value = "attachment;" + params
			}
			continue
		case "content-type":
			html = strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Value)), "text/html")
		}
		out = append(out, h)
	}
	return append(out, header{"Content-Disposition", value}), html
}
