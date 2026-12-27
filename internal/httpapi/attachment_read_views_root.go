package httpapi

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// readViewsStore is one of the gateway's other stores the views root is
// checked against (readViewsRootConflict): the name the log gives it, and
// its directory.
type readViewsStore struct {
	name, dir string
}

// readViewsRootConflict reports the first store whose directory the views
// root would be, lie in or hold, both taken canonically (canonicalStorePath:
// links resolved as far as the path exists). A view's directory is named by
// an attachment id, so a views root that is, or overlaps, the attachment
// store would take an attachment's own directory for a broken view; another
// store sharing its directories could lose some of them to the views'
// upkeep. Overlap is decided by file system identity (storeIdentityOf),
// with the text comparison kept as a further refusal. A store without a
// directory is skipped; a path whose identity is not certain counts as a
// conflict.
func readViewsRootConflict(views string, stores []readViewsStore) (string, bool) {
	root, err := canonicalStorePath(views)
	if err != nil {
		return "kopya kökü", true
	}
	rootID, err := storeIdentityOf(views)
	if err != nil {
		return "kopya kökü", true
	}
	for _, store := range stores {
		if strings.TrimSpace(store.dir) == "" {
			continue
		}
		dir, err := canonicalStorePath(store.dir)
		if err != nil || storePathsOverlap(root, dir) {
			return store.name, true
		}
		dirID, err := storeIdentityOf(store.dir)
		if err != nil || storeIdentitiesOverlap(rootID, dirID) {
			return store.name, true
		}
	}
	return "", false
}

// storeIdentity is a store path as the file system knows it: its longest
// existing ancestor (links resolved) and that directory's own ancestors up to
// the root, by identity (chain[0] is the ancestor itself), and the names below
// it that do not exist yet (rest). The overlap of two stores is decided on
// these identities, not on how their paths are spelt: on macOS one directory
// answers to more than one spelling (letter case, NFC/NFD Unicode forms).
type storeIdentity struct {
	chain []os.FileInfo
	rest  []string
}

// storeIdentityOf: an error whenever the identity is not certain (a stat
// failing other than for a missing name, a dangling link, no existing
// ancestor), which the caller takes as a conflict.
func storeIdentityOf(path string) (storeIdentity, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return storeIdentity{}, err
	}
	var rest []string
	dir := abs
	for {
		_, err := os.Stat(dir)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return storeIdentity{}, err
		}
		if _, lerr := os.Lstat(dir); lerr == nil {
			return storeIdentity{}, errors.New("dangling link: " + dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return storeIdentity{}, errors.New("no existing ancestor: " + abs)
		}
		rest = append([]string{filepath.Base(dir)}, rest...)
		dir = parent
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return storeIdentity{}, err
	}
	var chain []os.FileInfo
	for p := real; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return storeIdentity{}, err
		}
		chain = append(chain, info)
		if filepath.Dir(p) == p {
			break
		}
	}
	return storeIdentity{chain: chain, rest: rest}, nil
}

// storeIdentitiesOverlap: a and b are the same directory or one lies in the
// other, by file system identity.
func storeIdentitiesOverlap(a, b storeIdentity) bool {
	return storeIdentityWithin(a, b) || storeIdentityWithin(b, a)
}

// storeIdentityWithin: inner is outer or lies in it. An existing outer is
// looked for among inner's existing ancestors; an outer not made yet can only
// be reached from the same existing ancestor through names that are, or may
// be, its own.
func storeIdentityWithin(inner, outer storeIdentity) bool {
	if len(outer.rest) == 0 {
		for _, info := range inner.chain {
			if os.SameFile(info, outer.chain[0]) {
				return true
			}
		}
		return false
	}
	if len(outer.rest) > len(inner.rest) || !os.SameFile(inner.chain[0], outer.chain[0]) {
		return false
	}
	for i, name := range outer.rest {
		if !storeNamesMayMatch(inner.rest[i], name) {
			return false
		}
	}
	return true
}

// storeNamesMayMatch: two names not made yet would be the same entry. Equal
// bytes are; letter case is folded where the file system usually does. With
// no Unicode normalisation at hand, differing names holding a non-ASCII
// character cannot be told apart from another form of one name, so they count
// as matching (the views are then not set up).
func storeNamesMayMatch(a, b string) bool {
	if a == b {
		return true
	}
	if (runtime.GOOS == "darwin" || runtime.GOOS == "windows") && strings.EqualFold(a, b) {
		return true
	}
	return !isASCIIName(a) || !isASCIIName(b)
}

func isASCIIName(name string) bool {
	for i := 0; i < len(name); i++ {
		if name[i] >= 0x80 {
			return false
		}
	}
	return true
}

// canonicalStorePath is path made absolute with the links of its longest
// existing ancestor resolved and the rest joined back as given: a directory
// not made yet compares where it would be.
func canonicalStorePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Clean(filepath.Join(real, rest)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(dir) == dir {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// storePathsOverlap: a and b (canonical) are the same directory or one lies
// in the other by their text. Names compare case-insensitively where the file
// system usually does (macOS, Windows), which can only refuse more. It is a
// further check beside the identity one (storeIdentitiesOverlap), never the
// only one: text misses other spellings of a directory.
func storePathsOverlap(a, b string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	within := func(root, path string) bool {
		rel, err := filepath.Rel(root, path)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
	}
	return within(a, b) || within(b, a)
}
