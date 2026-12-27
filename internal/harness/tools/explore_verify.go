package tools

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Finding verification (H6.3a): after a search returns, the gateway checks each
// finding itself, with no model call. A finding that points outside the root or
// at a secret file is dropped altogether; one whose file is missing or whose
// quote is not on that line is kept but marked unverified; a line that is a few
// lines off is corrected.
const (
	// exploreLineSlack is how far from the stated line the quote is looked for.
	exploreLineSlack = 5
	// exploreMaxFileBytes: a larger file is not read, its findings stay unverified.
	exploreMaxFileBytes = 4 << 20
	// exploreMaxVerifyBytes bounds the file bytes read for one whole search.
	exploreMaxVerifyBytes = 16 << 20
	// exploreMaxLineBytes bounds one line the checker takes in.
	exploreMaxLineBytes = 1 << 20
	// exploreBinarySniff is how much of a file's start is looked at for a NUL byte.
	exploreBinarySniff = 8 << 10
)

// ExploreFinding is one finding after verification.
type ExploreFinding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Quote    string `json:"quote"`
	Note     string `json:"note"`
	Verified bool   `json:"verified"`
}

// exploreRawFinding is a finding as the worker returned it.
type exploreRawFinding struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
	Note  string `json:"note"`
}

// exploreVerifyStats counts what verification did.
type exploreVerifyStats struct {
	Verified, Unverified, Dropped int
}

// verifyExploreFindings checks raw against the files under wd. The paths in the
// result are relative to the root.
func verifyExploreFindings(wd *Workdir, raw []exploreRawFinding) ([]ExploreFinding, exploreVerifyStats) {
	var stats exploreVerifyStats
	out := make([]ExploreFinding, 0, len(raw))
	realRoot, rootErr := filepath.EvalSymlinks(wd.Root())
	budget := int64(exploreMaxVerifyBytes)
	for _, f := range raw {
		rel, real, state := exploreLocate(wd, realRoot, rootErr, f.Path)
		if state == exploreOutside {
			stats.Dropped++
			continue
		}
		finding := ExploreFinding{Path: rel, Line: f.Line, Quote: f.Quote, Note: f.Note}
		if state == exploreFound {
			if line, ok := exploreCheckQuote(realRoot, real, f.Line, f.Quote, &budget); ok {
				finding.Line, finding.Verified = line, true
			}
		}
		if finding.Verified {
			stats.Verified++
		} else {
			stats.Unverified++
		}
		out = append(out, finding)
	}
	return out, stats
}

type exploreLocation int

const (
	exploreFound exploreLocation = iota
	exploreMissing
	exploreOutside
)

// exploreLocate resolves a model-written path. Outside is anything that leaves
// the root (also through a symlink) or that the file tools would refuse as a
// secret; missing is a path inside the root that names no file.
func exploreLocate(wd *Workdir, realRoot string, rootErr error, path string) (rel, real string, state exploreLocation) {
	path = strings.TrimSpace(path)
	if path == "" || rootErr != nil || strings.ContainsRune(path, 0) {
		return "", "", exploreOutside
	}
	joined := path
	if !filepath.IsAbs(joined) {
		joined = filepath.Join(wd.Root(), filepath.Clean(joined))
	}
	joined = filepath.Clean(joined)
	// Lexical pre-filter: ../ and absolute paths elsewhere never reach the disk.
	if !pathWithinRoot(wd.Root(), joined) && !pathWithinRoot(realRoot, joined) {
		return "", "", exploreOutside
	}
	// The strict file-name policy (.env, keys, .ssh ...) applies to a quote the
	// main model is handed, whether or not the file lies in the root.
	if SecretPath(joined, true) {
		return "", "", exploreOutside
	}
	resolved, err := wd.Resolve(joined)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		// A missing leaf under a symlinked directory that leaves the root is
		// still outside; the parent decides.
		parent, perr := filepath.EvalSymlinks(filepath.Dir(joined))
		if perr != nil || !pathWithinRoot(realRoot, parent) {
			if perr != nil && errors.Is(perr, os.ErrNotExist) && pathWithinRoot(wd.Root(), joined) {
				return exploreRel(wd.Root(), joined), "", exploreMissing
			}
			return "", "", exploreOutside
		}
		return exploreRel(wd.Root(), joined), "", exploreMissing
	default:
		// Outside the workdir, a secret or protected path, or anything else the
		// file tools refuse.
		return "", "", exploreOutside
	}
	if !pathWithinRoot(realRoot, resolved) || SecretPath(resolved, true) {
		return "", "", exploreOutside
	}
	return exploreRel(realRoot, resolved), resolved, exploreFound
}

// exploreRel is p relative to root, slash separated; p itself when it cannot be.
func exploreRel(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return filepath.ToSlash(p)
}

// exploreCheckQuote reports the line (the stated one or the nearest within the
// slack) on which quote appears, comparing with whitespace collapsed. An empty
// quote never verifies. budget is the bytes left for the whole search.
//
// The file is opened once, through the root (os.Root refuses a path that leaves
// it, a symlink swapped in after the lookup included), without blocking on a
// FIFO; everything after is read from that handle. Its identity is then compared
// with the resolved path inside the root, and a file that is not a regular one,
// or whose start holds a NUL byte (a binary), is not verified.
func exploreCheckQuote(realRoot, real string, line int, quote string, budget *int64) (int, bool) {
	want := strings.Join(strings.Fields(quote), " ")
	if want == "" || line < 1 || realRoot == "" {
		return 0, false
	}
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || !filepath.IsLocal(rel) {
		return 0, false
	}
	root, err := os.OpenRoot(realRoot)
	if err != nil {
		return 0, false
	}
	defer root.Close()
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > exploreMaxFileBytes || info.Size() > *budget {
		return 0, false
	}
	// The handle must still be the file the resolved path in the root names.
	if now, err := filepath.EvalSymlinks(real); err != nil || !pathWithinRoot(realRoot, now) || SecretPath(now, true) {
		return 0, false
	} else if st, err := os.Stat(now); err != nil || !os.SameFile(info, st) {
		return 0, false
	}
	*budget -= info.Size()
	head := make([]byte, exploreBinarySniff)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return 0, false
	}
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return 0, false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, false
	}
	lo, hi := max(1, line-exploreLineSlack), line+exploreLineSlack
	found := map[int]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), exploreMaxLineBytes)
	for n := 1; sc.Scan(); n++ {
		if n < lo {
			continue
		}
		if n > hi {
			break
		}
		if strings.Contains(strings.Join(strings.Fields(sc.Text()), " "), want) {
			found[n] = true
		}
	}
	if sc.Err() != nil {
		return 0, false
	}
	// The stated line first, then the nearest one on either side.
	for d := 0; d <= exploreLineSlack; d++ {
		if found[line-d] && line-d >= 1 {
			return line - d, true
		}
		if d > 0 && found[line+d] {
			return line + d, true
		}
	}
	return 0, false
}
