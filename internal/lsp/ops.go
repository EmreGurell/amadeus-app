package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Location is a place in a file; Line and Col are 1-based (Col in UTF-16 units).
type Location struct {
	Path string
	Line int
	Col  int
}

// Diagnostic is one published problem; Severity is LSP's (1 error ... 4 hint).
type Diagnostic struct {
	Path     string
	Line     int
	Col      int
	Severity int
	Code     string
	Source   string
	Message  string
	// Syntax: the server's syntactic pass found it (set for TypeScript only).
	Syntax bool
}

// Report is the diagnostics of one file and where the server looked at it.
type Report struct {
	Diagnostics []Diagnostic
	// Inferred: tsserver holds the file in an inferred project, so no tsconfig
	// covers it and its module and type errors may be wrong. Set only when the
	// call had WantScope.
	Inferred bool
}

type rawDiagnostic struct {
	Range struct {
		Start Position `json:"start"`
	} `json:"range"`
	Severity int             `json:"severity"`
	Code     json.RawMessage `json:"code"`
	Source   string          `json:"source"`
	Message  string          `json:"message"`
}

func (d rawDiagnostic) convert(path string) Diagnostic {
	sev := d.Severity
	if sev == 0 {
		sev = 1
	}
	return Diagnostic{
		Path: path, Line: d.Range.Start.Line + 1, Col: d.Range.Start.Character + 1, Severity: sev,
		Code: strings.Trim(string(d.Code), `"`), Source: d.Source, Message: d.Message,
	}
}

// Definition returns where the symbol is defined.
func (p *Pool) Definition(ctx context.Context, in Input) ([]Location, error) {
	var out []Location
	err := p.run(ctx, in, true, func(ctx context.Context, s *server, path string, pos Position) error {
		raw, err := s.cl.Call(ctx, "textDocument/definition", positionParams(path, pos, false))
		if err != nil {
			return err
		}
		out = sortedLocations(parseLocations(raw))
		return nil
	})
	return out, err
}

// References returns every use of the symbol, the declaration included.
func (p *Pool) References(ctx context.Context, in Input) ([]Location, error) {
	rep, err := p.ReferencesReport(ctx, in)
	return rep.Locations, err
}

// ReferencesReport is References and, for Go, whether the server had loaded
// the whole project when it answered.
func (p *Pool) ReferencesReport(ctx context.Context, in Input) (RefReport, error) {
	var out RefReport
	err := p.run(ctx, in, true, func(ctx context.Context, s *server, path string, pos Position) error {
		raw, err := s.cl.Call(ctx, "textDocument/references", positionParams(path, pos, true))
		if err != nil {
			return err
		}
		out.Locations = sortedLocations(parseLocations(raw))
		if s.k.lang == LangGo {
			missing, ok := s.missingPackages(ctx, s.k.root)
			out.Missing, out.Unchecked = missing, !ok
		}
		return nil
	})
	return out, err
}

// Diagnostics returns the problems of the file as the server reports them for
// this call's open. The answer is asked for, not waited for: published
// diagnostics can be stale (a close publishes an empty list) or partial
// (measured: gopls publishes the compiler's errors first and the analyzers'
// ones about 400 ms later). gopls is asked with a pull request, which it
// answers whole; TypeScript with tsserver's own syntactic and semantic
// requests. A request that fails is ErrNoDiag, never "no errors".
func (p *Pool) Diagnostics(ctx context.Context, in Input) ([]Diagnostic, error) {
	rep, err := p.DiagnosticsReport(ctx, in)
	return rep.Diagnostics, err
}

// DiagnosticsReport is Diagnostics with the project scope (Input.WantScope).
func (p *Pool) DiagnosticsReport(ctx context.Context, in Input) (Report, error) {
	return p.report(ctx, in, runOpts{})
}

func (p *Pool) report(ctx context.Context, in Input, o runOpts) (Report, error) {
	var out Report
	err := p.runWith(ctx, in, false, o, func(ctx context.Context, s *server, path string, _ Position) error {
		lang, _, _ := LangFor(path)
		var err error
		if lang == LangTS {
			out.Diagnostics, err = s.tsDiagnostics(ctx, path)
			if err == nil && in.WantScope {
				out.Inferred, err = s.tsInferred(ctx, path)
				if errors.Is(err, ErrNoDiag) && !o.hotOnly {
					err = nil // the tool's answer stands without the note
				}
			}
		} else {
			out.Diagnostics, err = s.goDiagnostics(ctx, path)
		}
		return err
	})
	return out, err
}

// EditDiagnostics is the file's diagnostics right after an edit (H8.4b). It
// never slows the edit down: a server that is warm and idle for the file's
// project is asked and waited for at most wait; anything else (cold, busy,
// slow, crashed, no cage, not installed, cancelled) answers false at once or
// at the limit, and a cold project's server is warmed in the background.
func (p *Pool) EditDiagnostics(ctx context.Context, in Input, wait time.Duration) (Report, bool) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	type answer struct {
		rep Report
		err error
	}
	// The call runs beside the edit: a slow disk scan or the closing of the
	// document must not hold the edit past the limit.
	done := make(chan answer, 1)
	if !p.track(func() {
		rep, err := p.report(ctx, in, runOpts{timeout: wait, hotOnly: true})
		done <- answer{rep, err}
	}) {
		return Report{}, false
	}
	select {
	case a := <-done:
		switch {
		case a.err == nil:
			return a.rep, true
		case errors.Is(a.err, errCold):
			p.warmUp(in)
		}
	case <-ctx.Done():
	}
	return Report{}, false
}

// track runs f on a goroutine Close waits for; false once the pool is closed.
func (p *Pool) track(f func()) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		f()
	}()
	return true
}

// warmUp opens the server of the file's project and ends with that file's
// diagnostics, whose answer is dropped. It runs on the pool's own context with
// its own time limit (opening plus one call), so a turn does not bound it and
// Close ends it. At most one per server, and none where no place is free.
func (p *Pool) warmUp(in Input) {
	p.track(func() {
		limit := p.cfg.InitTimeout + p.cfg.CallTimeout
		ctx, cancel := context.WithTimeout(p.base, limit)
		defer cancel()
		in.WantScope = false
		_, _ = p.report(ctx, in, runOpts{timeout: limit, warm: true})
	})
}

func positionParams(path string, pos Position, refs bool) map[string]any {
	m := map[string]any{"textDocument": map[string]string{"uri": fileURI(path)}, "position": pos}
	if refs {
		m["context"] = map[string]bool{"includeDeclaration": true}
	}
	return m
}

// parseLocations reads Location, Location[] and LocationLink[] (or null).
func parseLocations(raw json.RawMessage) []Location {
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '{' {
		raw = append(append([]byte{'['}, raw...), ']')
	}
	var items []struct {
		URI                  string                    `json:"uri"`
		Range                *struct{ Start Position } `json:"range"`
		TargetURI            string                    `json:"targetUri"`
		TargetSelectionRange *struct{ Start Position } `json:"targetSelectionRange"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []Location
	for _, it := range items {
		uri, at := it.URI, it.Range
		if uri == "" {
			uri, at = it.TargetURI, it.TargetSelectionRange
		}
		path, ok := pathOfURI(uri)
		if !ok || at == nil {
			continue
		}
		out = append(out, Location{Path: path, Line: at.Start.Line + 1, Col: at.Start.Character + 1})
	}
	return out
}

func sortedLocations(in []Location) []Location {
	seen := map[Location]bool{}
	out := in[:0:0]
	for _, l := range in {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
	return out
}

// syncWatched tells gopls what changed on disk since the last call: the Go
// files, go.mod, go.sum and go.work of the project, found by modification
// time and size. TypeScript sees disk changes itself (measured: an outside
// edit shows in the next answer with no message), so nothing is sent there.
func (s *server) syncWatched(ctx context.Context, k key) {
	if k.lang != LangGo {
		return
	}
	now, truncated := scanGo(k.root) // past maxWatchFiles the rest is not watched
	s.mu.Lock()
	old := s.scan
	s.scan, s.scanTruncated = now, truncated
	s.mu.Unlock()
	if old == nil {
		return // the first scan is the baseline: the server read the disk itself
	}
	changes := diffScan(old, now)
	if len(changes) == 0 {
		return
	}
	s.mu.Lock()
	s.whole = false
	s.mu.Unlock()
	_ = s.cl.Notify(ctx, "workspace/didChangeWatchedFiles", map[string]any{"changes": changes})
}

// open sends the file as it is on disk now.
func (s *server) open(ctx context.Context, path, langID, text string) error {
	s.mu.Lock()
	s.version++
	v := s.version
	s.mu.Unlock()
	return s.cl.Notify(ctx, "textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path), "languageId": langID, "version": v, "text": text},
	})
}

// closeDoc closes the document whatever happened to the call's context.
func (s *server) closeDoc(path string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.cl.Notify(ctx, "textDocument/didClose", map[string]any{"textDocument": map[string]string{"uri": fileURI(path)}})
}

// goDiagnostics is gopls's pull report (textDocument/diagnostic): it answers
// once the compiler and the analyzers are done with the file.
func (s *server) goDiagnostics(ctx context.Context, path string) ([]Diagnostic, error) {
	raw, err := s.cl.Call(ctx, "textDocument/diagnostic", map[string]any{"textDocument": map[string]string{"uri": fileURI(path)}})
	if err != nil {
		return nil, asNoDiag(ctx, err)
	}
	// gopls leaves "kind" empty (measured), also on a report with errors in it;
	// what counts is a report that has an items list. A null result or an
	// "unchanged" report (never asked for) says nothing about the file.
	var rep struct {
		Kind  string           `json:"kind"`
		Items *[]rawDiagnostic `json:"items"`
	}
	if json.Unmarshal(raw, &rep) != nil || rep.Items == nil || rep.Kind == "unchanged" {
		return nil, ErrNoDiag
	}
	out := make([]Diagnostic, 0, len(*rep.Items))
	for _, d := range *rep.Items {
		out = append(out, d.convert(path))
	}
	return out, nil
}

// tsDiagnostics asks tsserver (through the language server's
// typescript.tsserverRequest command) for the syntactic and the semantic
// diagnostics of the open file. Positions are 1-based line and offset (UTF-16).
func (s *server) tsDiagnostics(ctx context.Context, path string) ([]Diagnostic, error) {
	var out []Diagnostic
	for _, command := range []string{"syntacticDiagnosticsSync", "semanticDiagnosticsSync"} {
		raw, err := s.cl.Call(ctx, "workspace/executeCommand", map[string]any{
			"command":   "typescript.tsserverRequest",
			"arguments": []any{command, map[string]string{"file": path}, map[string]any{"isAsync": false, "expectsResult": true}},
		})
		if err != nil {
			return nil, asNoDiag(ctx, err)
		}
		var rep struct {
			Success bool `json:"success"`
			Body    []struct {
				Start struct {
					Line   int `json:"line"`
					Offset int `json:"offset"`
				} `json:"start"`
				Text     string          `json:"text"`
				Code     json.RawMessage `json:"code"`
				Category string          `json:"category"`
			} `json:"body"`
		}
		if json.Unmarshal(raw, &rep) != nil || !rep.Success {
			return nil, ErrNoDiag
		}
		for _, d := range rep.Body {
			sev := 1
			switch d.Category {
			case "warning":
				sev = 2
			case "suggestion":
				sev = 4
			}
			out = append(out, Diagnostic{Path: path, Line: max(d.Start.Line, 1), Col: max(d.Start.Offset, 1), Severity: sev,
				Code: strings.Trim(string(d.Code), `"`), Source: "ts", Message: d.Text, Syntax: command == "syntacticDiagnosticsSync"})
		}
	}
	return out, nil
}

// tsInferred asks tsserver (projectInfo, the file open) which project holds
// the file: a tsconfig or jsconfig, or an inferred project ("/dev/null/
// inferredProject1*"), which means no config covers the file. A question that
// cannot be answered is ErrNoDiag, never a guess.
func (s *server) tsInferred(ctx context.Context, path string) (bool, error) {
	raw, err := s.cl.Call(ctx, "workspace/executeCommand", map[string]any{
		"command":   "typescript.tsserverRequest",
		"arguments": []any{"projectInfo", map[string]any{"file": path, "needFileNameList": false}, map[string]any{"isAsync": false, "expectsResult": true}},
	})
	if err != nil {
		return false, asNoDiag(ctx, err)
	}
	var rep struct {
		Success bool `json:"success"`
		Body    struct {
			ConfigFileName string `json:"configFileName"`
		} `json:"body"`
	}
	if json.Unmarshal(raw, &rep) != nil || !rep.Success || rep.Body.ConfigFileName == "" {
		return false, ErrNoDiag
	}
	return !strings.HasSuffix(strings.ToLower(rep.Body.ConfigFileName), ".json"), nil
}

// asNoDiag keeps a cancelled or dead call what it is and turns every other
// failure (an error answer from the server) into ErrNoDiag.
func asNoDiag(ctx context.Context, err error) error {
	var rpc *RPCError
	if errors.As(err, &rpc) && ctx.Err() == nil {
		return ErrNoDiag
	}
	return err
}

func (l Location) String() string { return fmt.Sprintf("%s:%d:%d", l.Path, l.Line, l.Col) }
